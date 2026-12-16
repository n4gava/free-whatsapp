// Package router tracks which gateway instance holds each agent's WebSocket (in Redis)
// and forwards calls, sends and kicks to that instance over Redis pub/sub.
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"freewhatsapp/protocol"

	"github.com/redis/go-redis/v9"
)

var ErrOffline = errors.New("device offline")

// Local is this instance's set of connected agents. Call must return an error wrapping
// ErrOffline when the device is not (or no longer) connected here.
type Local interface {
	Has(deviceID string) bool
	Call(ctx context.Context, deviceID string, req protocol.Envelope) (protocol.Envelope, error)
	Send(deviceID string, env protocol.Envelope) error
	Kick(deviceID string)
}

const ownerTTL = 60 * time.Second

var (
	refreshScript = redis.NewScript(`if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("EXPIRE", KEYS[1], ARGV[2]) end return 0`)
	offlineScript = redis.NewScript(`if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end return 0`)
)

const (
	kindCall = "call"
	kindSend = "send"
	kindKick = "kick"
)

// message is what one instance publishes to another's instance channel.
type message struct {
	Kind     string            `json:"kind"`
	DeviceID string            `json:"device_id"`
	Envelope protocol.Envelope `json:"envelope"`
}

type Router struct {
	rdb   *redis.Client
	id    string
	ns    string // pub/sub is server-wide, not per DB: namespace channels by DB
	local Local
}

func New(rdb *redis.Client, instanceID string) *Router {
	return &Router{rdb: rdb, id: instanceID, ns: fmt.Sprintf("fw:%d:", rdb.Options().DB)}
}

// SetLocal must be called before Run and before any Call/Send.
func (r *Router) SetLocal(l Local) { r.local = l }

func (r *Router) instanceChan(id string) string { return r.ns + "instance:" + id }
func (r *Router) replyChan(reqID string) string { return r.ns + "reply:" + reqID }
func key(deviceID string) string                { return "agent:" + deviceID }

// Online claims deviceID for this instance; a previous owner elsewhere is told to kick its socket.
func (r *Router) Online(ctx context.Context, deviceID string) error {
	prev, err := r.rdb.SetArgs(ctx, key(deviceID), r.id, redis.SetArgs{TTL: ownerTTL, Get: true}).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		return err
	}
	if prev != r.id {
		_, err = r.publish(ctx, prev, message{Kind: kindKick, DeviceID: deviceID})
	}
	return err
}

// Refresh renews the claim TTL; false means another instance took ownership (or it expired).
func (r *Router) Refresh(ctx context.Context, deviceID string) (bool, error) {
	n, err := refreshScript.Run(ctx, r.rdb, []string{key(deviceID)}, r.id, int(ownerTTL.Seconds())).Int()
	return n == 1, err
}

// Offline drops the claim only if this instance still owns it.
func (r *Router) Offline(ctx context.Context, deviceID string) error {
	return offlineScript.Run(ctx, r.rdb, []string{key(deviceID)}, r.id).Err()
}

func (r *Router) IsOnline(ctx context.Context, deviceID string) (bool, error) {
	n, err := r.rdb.Exists(ctx, key(deviceID)).Result()
	return n == 1, err
}

// owner returns the instance holding deviceID, or ErrOffline when there is none.
func (r *Router) owner(ctx context.Context, deviceID string) (string, error) {
	o, err := r.rdb.Get(ctx, key(deviceID)).Result()
	if errors.Is(err, redis.Nil) || (err == nil && o == r.id) { // our own claim without a local socket is stale
		return "", ErrOffline
	}
	return o, err
}

// publish sends m to an instance; no subscriber means that instance is gone.
func (r *Router) publish(ctx context.Context, instance string, m message) (int64, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return 0, err
	}
	return r.rdb.Publish(ctx, r.instanceChan(instance), b).Result()
}

// Call runs req on the agent wherever it is connected and waits for the response until ctx ends.
func (r *Router) Call(ctx context.Context, deviceID string, req protocol.Envelope) (protocol.Envelope, error) {
	if r.local.Has(deviceID) {
		return r.local.Call(ctx, deviceID, req)
	}
	o, err := r.owner(ctx, deviceID)
	if err != nil {
		return protocol.Envelope{}, err
	}
	// Subscribe (and wait for the confirmation) before publishing so the reply cannot be missed.
	sub := r.rdb.Subscribe(ctx, r.replyChan(req.ID))
	defer sub.Close()
	if _, err := sub.Receive(ctx); err != nil {
		return protocol.Envelope{}, err
	}
	n, err := r.publish(ctx, o, message{Kind: kindCall, DeviceID: deviceID, Envelope: req})
	if err != nil {
		return protocol.Envelope{}, err
	}
	if n == 0 {
		return protocol.Envelope{}, ErrOffline
	}
	select {
	case <-ctx.Done():
		return protocol.Envelope{}, ctx.Err()
	case m, ok := <-sub.Channel():
		if !ok {
			return protocol.Envelope{}, errors.New("router: reply subscription closed")
		}
		var resp protocol.Envelope
		if err := json.Unmarshal([]byte(m.Payload), &resp); err != nil {
			return protocol.Envelope{}, err
		}
		if resp.Error != nil && resp.Error.Code == protocol.ErrCodeOffline {
			return protocol.Envelope{}, ErrOffline
		}
		return resp, nil
	}
}

// Send delivers env to the agent wherever it is connected, without waiting for a response.
func (r *Router) Send(ctx context.Context, deviceID string, env protocol.Envelope) error {
	if r.local.Has(deviceID) {
		return r.local.Send(deviceID, env)
	}
	o, err := r.owner(ctx, deviceID)
	if err != nil {
		return err
	}
	n, err := r.publish(ctx, o, message{Kind: kindSend, DeviceID: deviceID, Envelope: env})
	if err == nil && n == 0 {
		err = ErrOffline
	}
	return err
}

// Run serves calls, sends and kicks forwarded to this instance until ctx is cancelled.
func (r *Router) Run(ctx context.Context) error {
	sub := r.rdb.Subscribe(ctx, r.instanceChan(r.id))
	defer sub.Close()
	if _, err := sub.Receive(ctx); err != nil {
		return err
	}
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case m, ok := <-ch:
			if !ok {
				return errors.New("router: instance subscription closed")
			}
			var msg message
			if json.Unmarshal([]byte(m.Payload), &msg) != nil {
				continue
			}
			go r.handle(ctx, msg)
		}
	}
}

func (r *Router) handle(ctx context.Context, m message) {
	switch m.Kind {
	case kindKick:
		r.local.Kick(m.DeviceID)
	case kindSend:
		_ = r.local.Send(m.DeviceID, m.Envelope) // fire-and-forget, like the caller's Send
	case kindCall:
		// shortcut: the caller's deadline is not forwarded, so a hung Local.Call lives until Local times it out; forward it if Local ever lacks a timeout.
		resp, err := r.local.Call(ctx, m.DeviceID, m.Envelope)
		if err != nil {
			code := protocol.ErrCodeInternal
			if errors.Is(err, ErrOffline) {
				code = protocol.ErrCodeOffline
			}
			resp = protocol.NewResponse(m.Envelope, nil, &protocol.Error{Code: code, Message: err.Error()})
		}
		b, err := json.Marshal(resp)
		if err == nil {
			r.rdb.Publish(ctx, r.replyChan(m.Envelope.ID), b)
		}
	}
}
