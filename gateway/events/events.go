// Package events turns agent events into webhooks, answers agent requests and
// marks connections offline after a delayed presence check.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/hibiken/asynq"

	"freewhatsapp/gateway/hub"
	"freewhatsapp/gateway/media"
	"freewhatsapp/gateway/store"
	"freewhatsapp/gateway/webhook"
	"freewhatsapp/protocol"
)

const (
	TaskOfflineCheck = "device:offline_check"
	offlineDelay     = 2 * time.Minute
)

var _ hub.Backend = (*Processor)(nil)

var errUnknownConnection = errors.New(protocol.ErrCodeUnknownConnection)

// statuses an agent may report about its own connection.
var agentStatuses = map[string]bool{
	protocol.StatusWaitingQR: true, protocol.StatusConnected: true,
	protocol.StatusLoggedOut: true, protocol.StatusNumberMismatch: true,
}

type Processor struct {
	st     *store.Store
	enq    *webhook.Enqueuer
	signer *media.Signer
	online func(ctx context.Context, deviceID string) (bool, error)
	asq    *asynq.Client
}

func New(st *store.Store, enq *webhook.Enqueuer, signer *media.Signer, online func(ctx context.Context, deviceID string) (bool, error), asq *asynq.Client) *Processor {
	return &Processor{st: st, enq: enq, signer: signer, online: online, asq: asq}
}

// owned returns the connection if it is attached to deviceID, errUnknownConnection otherwise.
func (p *Processor) owned(ctx context.Context, deviceID, connID string) (store.Connection, error) {
	c, err := p.st.ConnectionByID(ctx, connID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && c.DeviceID != deviceID) {
		return store.Connection{}, errUnknownConnection
	}
	return c, err
}

// HandleEvent returns nil (ack) for processed, duplicate or malformed events; an error means "resend".
func (p *Processor) HandleEvent(ctx context.Context, deviceID string, env protocol.Envelope) error {
	var ev protocol.Event
	if err := env.Decode(&ev); err != nil || env.ID == "" {
		log.Printf("events: dropping malformed event %q from %s: %v", env.ID, deviceID, err)
		return nil
	}
	conn, err := p.owned(ctx, deviceID, env.ConnectionID)
	if errors.Is(err, errUnknownConnection) {
		log.Printf("events: dropping event %s from %s for connection %q not attached to it", env.ID, deviceID, env.ConnectionID)
		return nil // acked: a resend would be dropped again
	}
	if err != nil {
		return err
	}
	var status protocol.ConnectionStatusData
	if ev.Kind == protocol.KindConnectionStatus {
		if json.Unmarshal(ev.Data, &status) != nil || !agentStatuses[status.Status] {
			log.Printf("events: dropping connection.status %s with bad data %s", env.ID, ev.Data)
			return nil
		}
	}
	// Marked only after the enqueue: a crash in between means a resend, deduped by the task ID.
	done, err := p.st.EventProcessed(ctx, env.ID)
	if err != nil || done {
		return err
	}
	if err := p.process(ctx, conn, env.ID, ev, status.Status); err != nil {
		return err
	}
	_, err = p.st.MarkEventProcessed(ctx, env.ID)
	return err
}

func (p *Processor) process(ctx context.Context, conn store.Connection, id string, ev protocol.Event, status string) error {
	switch ev.Kind {
	case protocol.KindConnectionStatus:
		if err := p.st.SetConnectionStatus(ctx, conn.ID, status); err != nil {
			return err
		}
	case protocol.KindMessageReceived, protocol.KindMessageSent, protocol.KindMessageHistory:
		var d protocol.MessageData
		// only objects under this connection's prefix: never sign another tenant's media
		if json.Unmarshal(ev.Data, &d) == nil && d.Media != nil && strings.HasPrefix(d.Media.ObjectKey, conn.ID+"/") {
			u, err := p.signer.PresignGet(ctx, d.Media.ObjectKey)
			if err != nil {
				return err
			}
			d.Media.URL = u
			if ev.Data, err = json.Marshal(d); err != nil {
				return err
			}
		}
	}
	return p.enqueue(ctx, conn.AccountID, webhook.Body{
		ID: id, Event: ev.Kind, ConnectionID: conn.ID, Seq: ev.Seq, Timestamp: ev.Timestamp, Data: ev.Data,
	})
}

// enqueue sends b to the account's webhook; accounts without a URL get nothing.
func (p *Processor) enqueue(ctx context.Context, accountID string, b webhook.Body) error {
	acc, err := p.st.GetAccount(ctx, accountID)
	if err != nil || acc.WebhookURL == "" {
		return err
	}
	return p.enq.Enqueue(ctx, accountID, b)
}

// ConnectionStatus emits a gateway-generated connection.status webhook.
func (p *Processor) ConnectionStatus(ctx context.Context, conn store.Connection, status string) error {
	data, err := json.Marshal(protocol.ConnectionStatusData{Status: status})
	if err != nil {
		return err
	}
	return p.enqueue(ctx, conn.AccountID, webhook.Body{
		ID: protocol.NewID(), Event: protocol.KindConnectionStatus, ConnectionID: conn.ID, Timestamp: time.Now().UTC(), Data: data,
	})
}

func (p *Processor) HandleAgentRequest(ctx context.Context, deviceID string, env protocol.Envelope) protocol.Envelope {
	payload, err := p.agentRequest(ctx, deviceID, env)
	if err == nil {
		return protocol.NewResponse(env, payload, nil)
	}
	var pe *protocol.Error
	switch {
	case errors.As(err, &pe):
	case errors.Is(err, errUnknownConnection):
		pe = &protocol.Error{Code: protocol.ErrCodeUnknownConnection, Message: "connection not attached to this device"}
	default:
		log.Printf("events: %s request %s from %s: %v", env.Type, env.ID, deviceID, err)
		pe = &protocol.Error{Code: protocol.ErrCodeInternal, Message: "internal error"}
	}
	return protocol.NewResponse(env, nil, pe)
}

func badRequest(msg string) error {
	return &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: msg}
}

func (p *Processor) agentRequest(ctx context.Context, deviceID string, env protocol.Envelope) (any, error) {
	switch env.Type {
	case protocol.TypeEnroll:
		var req protocol.Enroll
		if env.Decode(&req) != nil {
			return nil, badRequest("bad payload")
		}
		c, err := p.st.EnrollExistingDevice(ctx, deviceID, req.Token)
		if errors.Is(err, store.ErrTokenInvalid) {
			return nil, badRequest("token invalid, used or expired")
		}
		if err != nil {
			return nil, err
		}
		return protocol.EnrollResult{ConnectionID: c.ID}, nil
	case protocol.TypeUploadURL:
		var req protocol.UploadURL
		if env.Decode(&req) != nil {
			return nil, badRequest("bad payload")
		}
		conn, err := p.owned(ctx, deviceID, env.ConnectionID)
		if err != nil {
			return nil, err
		}
		if req.ContentType == "" {
			req.ContentType = "application/octet-stream"
		}
		u, key, err := p.signer.PresignPut(ctx, conn.ID, req.ContentType)
		if err != nil {
			return nil, err
		}
		return protocol.UploadURLResult{URL: u, ObjectKey: key}, nil
	case protocol.TypePairCheck:
		var req protocol.PairCheck
		if env.Decode(&req) != nil || req.JID == "" {
			return nil, badRequest("bad payload")
		}
		conn, err := p.owned(ctx, deviceID, env.ConnectionID)
		if err != nil {
			return nil, err
		}
		ok, err := p.st.LockJID(ctx, conn.ID, req.JID)
		if err != nil {
			return nil, err
		}
		if !ok {
			if err := p.st.SetConnectionStatus(ctx, conn.ID, protocol.StatusNumberMismatch); err != nil {
				return nil, err
			}
		}
		return protocol.PairCheckResult{OK: ok}, nil
	}
	return nil, badRequest("unknown type " + env.Type)
}

func (p *Processor) DeviceConnected(context.Context, string) {}

type offlineCheck struct {
	DeviceID string `json:"device_id"`
}

func (p *Processor) DeviceDisconnected(ctx context.Context, deviceID string) {
	payload, _ := json.Marshal(offlineCheck{DeviceID: deviceID})
	if _, err := p.asq.EnqueueContext(ctx, asynq.NewTask(TaskOfflineCheck, payload), asynq.ProcessIn(offlineDelay)); err != nil {
		log.Printf("events: schedule offline check %s: %v", deviceID, err)
	}
}

// OfflineCheckHandler marks a device's live connections offline if it is still not connected.
func (p *Processor) OfflineCheckHandler() asynq.Handler {
	return asynq.HandlerFunc(func(ctx context.Context, t *asynq.Task) error {
		var oc offlineCheck
		if err := json.Unmarshal(t.Payload(), &oc); err != nil || oc.DeviceID == "" {
			return fmt.Errorf("bad payload: %v: %w", err, asynq.SkipRetry)
		}
		on, err := p.online(ctx, oc.DeviceID)
		if err != nil || on {
			return err
		}
		conns, err := p.st.DeviceConnections(ctx, oc.DeviceID)
		if err != nil {
			return err
		}
		// shortcut: a reconnect between the presence check and the update can leave a live connection
		// marked offline until the agent reports its status again; guard the UPDATE on presence if that shows up.
		for _, c := range conns {
			if c.Status != protocol.StatusConnected && c.Status != protocol.StatusWaitingQR {
				continue
			}
			// webhook first: a retry may duplicate it (at-least-once) but never lose it
			if err := p.ConnectionStatus(ctx, c, protocol.StatusOffline); err != nil {
				return err
			}
			if err := p.st.SetConnectionStatus(ctx, c.ID, protocol.StatusOffline); err != nil {
				return err
			}
		}
		return nil
	})
}
