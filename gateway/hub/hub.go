// Package hub serves the agents' WebSocket on this gateway instance: hello/auth,
// request/response correlation, event acks and presence.
package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"freewhatsapp/gateway/router"
	"freewhatsapp/gateway/store"
	"freewhatsapp/protocol"
)

// ErrNotConnected wraps router.ErrOffline so the router maps it to connection_offline.
var ErrNotConnected = fmt.Errorf("agent not connected: %w", router.ErrOffline)

const (
	helloTimeout = 10 * time.Second
	pingInterval = 25 * time.Second
	callCeiling  = 30 * time.Second
	writeTimeout = 10 * time.Second
	readLimit    = 1 << 20 // events carry full message protojson (long texts, quotes, history)

	statusReplaced     websocket.StatusCode = 4000
	statusUnauthorized websocket.StatusCode = 4001
	statusUnsupported  websocket.StatusCode = 4002
)

type Auth interface {
	DeviceByCredential(ctx context.Context, credential string) (store.Device, error)
	TouchDevice(ctx context.Context, deviceID, version, os, arch string) error
	DeviceConnections(ctx context.Context, deviceID string) ([]store.Connection, error)
}

type Backend interface {
	HandleEvent(ctx context.Context, deviceID string, env protocol.Envelope) error
	HandleAgentRequest(ctx context.Context, deviceID string, env protocol.Envelope) protocol.Envelope
	DeviceConnected(ctx context.Context, deviceID string)
	DeviceDisconnected(ctx context.Context, deviceID string)
}

type Presence interface {
	Online(ctx context.Context, deviceID string) error
	Refresh(ctx context.Context, deviceID string) (bool, error)
	Offline(ctx context.Context, deviceID string) error
}

var _ router.Local = (*Hub)(nil)

// session is one agent socket. coder/websocket allows concurrent Write calls (one frame each),
// so writers need no extra lock; only the read loop reads.
type session struct {
	conn    *websocket.Conn
	done    chan struct{} // closed when the socket is gone; pending Calls fail on it
	mu      sync.Mutex
	pending map[string]chan protocol.Envelope
}

type Hub struct {
	auth Auth
	be   Backend
	pr   Presence

	mu       sync.Mutex
	sessions map[string]*session
}

func New(auth Auth, be Backend, pr Presence) *Hub {
	return &Hub{auth: auth, be: be, pr: pr, sessions: map[string]*session{}}
}

func (h *Hub) get(deviceID string) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[deviceID]
}

func (h *Hub) Has(deviceID string) bool { return h.get(deviceID) != nil }

// Call sends req to the agent and waits for the response with the same ID.
func (h *Hub) Call(ctx context.Context, deviceID string, req protocol.Envelope) (protocol.Envelope, error) {
	s := h.get(deviceID)
	if s == nil {
		return protocol.Envelope{}, ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, callCeiling) // keeps an earlier caller deadline
	defer cancel()
	ch := make(chan protocol.Envelope, 1)
	s.mu.Lock()
	s.pending[req.ID] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, req.ID)
		s.mu.Unlock()
	}()
	if err := wsjson.Write(ctx, s.conn, req); err != nil {
		if ctx.Err() != nil {
			return protocol.Envelope{}, ctx.Err()
		}
		return protocol.Envelope{}, ErrNotConnected
	}
	err := ErrNotConnected
	select {
	case resp := <-ch:
		return resp, nil
	case <-s.done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	// select picks randomly among ready cases: a response that arrived together with done/ctx still wins.
	select {
	case resp := <-ch:
		return resp, nil
	default:
		return protocol.Envelope{}, err
	}
}

func (h *Hub) Send(deviceID string, env protocol.Envelope) error {
	s := h.get(deviceID)
	if s == nil {
		return ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	if err := wsjson.Write(ctx, s.conn, env); err != nil {
		return fmt.Errorf("%w: %v", ErrNotConnected, err)
	}
	return nil
}

// Kick closes the local socket of deviceID (it reconnected on another instance).
func (h *Hub) Kick(deviceID string) {
	if s := h.get(deviceID); s != nil {
		s.conn.Close(statusReplaced, "replaced")
	}
}

// ServeHTTP handles GET /agent/ws.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(readLimit)
	ctx := r.Context()

	deviceID, ok := h.hello(ctx, c)
	if !ok {
		return
	}
	s := &session{conn: c, done: make(chan struct{}), pending: map[string]chan protocol.Envelope{}}
	h.mu.Lock()
	old := h.sessions[deviceID]
	h.sessions[deviceID] = s
	h.mu.Unlock()
	if old != nil {
		go old.conn.Close(statusReplaced, "replaced")
	}
	defer h.disconnect(ctx, deviceID, s)

	if err := h.pr.Online(ctx, deviceID); err != nil {
		log.Printf("hub: presence online %s: %v", deviceID, err)
		c.Close(websocket.StatusInternalError, "internal")
		return
	}
	h.be.DeviceConnected(ctx, deviceID)
	go h.keepalive(ctx, deviceID, s)
	h.readLoop(ctx, deviceID, s)
}

// hello authenticates the first frame and answers hello_ok; false means the socket was closed.
func (h *Hub) hello(ctx context.Context, c *websocket.Conn) (string, bool) {
	hctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	var env protocol.Envelope
	var hello protocol.Hello
	if err := wsjson.Read(hctx, c, &env); err != nil {
		return "", false
	}
	if env.Type != protocol.TypeHello || env.Decode(&hello) != nil {
		c.Close(websocket.StatusPolicyViolation, "hello expected")
		return "", false
	}
	dev, err := h.auth.DeviceByCredential(hctx, hello.Credential)
	if errors.Is(err, store.ErrNotFound) {
		c.Close(statusUnauthorized, "unauthorized")
		return "", false
	}
	if err == nil && hello.ProtocolVersion != protocol.Version && hello.ProtocolVersion != protocol.Version-1 {
		c.Close(statusUnsupported, "unsupported protocol")
		return "", false
	}
	var conns []store.Connection
	if err == nil {
		err = h.auth.TouchDevice(hctx, dev.ID, hello.AgentVersion, hello.OS, hello.Arch)
	}
	if err == nil {
		conns, err = h.auth.DeviceConnections(hctx, dev.ID)
	}
	if err != nil {
		log.Printf("hub: hello: %v", err)
		c.Close(websocket.StatusInternalError, "internal")
		return "", false
	}
	revoked := slices.DeleteFunc(hello.Connections, func(id string) bool {
		return slices.ContainsFunc(conns, func(c store.Connection) bool { return c.ID == id })
	})
	resp := protocol.NewResponse(env, protocol.HelloOK{DeviceID: dev.ID, RevokedConnections: revoked}, nil)
	resp.Type = protocol.TypeHelloOK
	if err := wsjson.Write(hctx, c, resp); err != nil {
		return "", false
	}
	return dev.ID, true
}

func (h *Hub) readLoop(ctx context.Context, deviceID string, s *session) {
	for {
		var env protocol.Envelope
		if err := wsjson.Read(ctx, s.conn, &env); err != nil {
			return
		}
		switch env.Type {
		case protocol.TypeResponse:
			s.mu.Lock()
			ch := s.pending[env.ID]
			delete(s.pending, env.ID)
			s.mu.Unlock()
			if ch != nil {
				ch <- env
			}
		case protocol.TypeEvent:
			// Inline on purpose: backpressure on the agent; on error no ack, so the agent resends.
			if err := h.be.HandleEvent(ctx, deviceID, env); err != nil {
				log.Printf("hub: event %s from %s: %v", env.ID, deviceID, err)
				continue
			}
			go h.write(ctx, s, protocol.Envelope{ID: env.ID, Type: protocol.TypeAck})
		case protocol.TypeEnroll, protocol.TypeUploadURL, protocol.TypePairCheck:
			go func() { h.write(ctx, s, h.be.HandleAgentRequest(ctx, deviceID, env)) }()
		default:
			if env.ID != "" {
				go h.write(ctx, s, protocol.NewResponse(env, nil, &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: "unknown type " + env.Type}))
			}
		}
	}
}

func (h *Hub) write(ctx context.Context, s *session, env protocol.Envelope) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	_ = wsjson.Write(ctx, s.conn, env) // a failed write closes the socket; the read loop ends
}

// keepalive pings every pingInterval and renews the presence claim; losing the claim closes the socket.
func (h *Hub) keepalive(ctx context.Context, deviceID string, s *session) {
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, writeTimeout)
		err := s.conn.Ping(pctx)
		cancel()
		if err != nil {
			s.conn.CloseNow()
			return
		}
		owned, err := h.pr.Refresh(ctx, deviceID)
		if err != nil {
			log.Printf("hub: presence refresh %s: %v", deviceID, err) // transient: keep the socket
			continue
		}
		if !owned {
			s.conn.Close(statusReplaced, "replaced")
			return
		}
	}
}

// disconnect fails pending Calls at once; presence and backend are told only if this
// session was not replaced locally (the new session owns the claim).
func (h *Hub) disconnect(ctx context.Context, deviceID string, s *session) {
	close(s.done)
	h.mu.Lock()
	current := h.sessions[deviceID] == s
	if current {
		delete(h.sessions, deviceID)
	}
	h.mu.Unlock()
	if !current {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := h.pr.Offline(ctx, deviceID); err != nil {
		log.Printf("hub: presence offline %s: %v", deviceID, err)
	}
	h.be.DeviceDisconnected(ctx, deviceID)
}
