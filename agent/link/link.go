// Package link is the agent's WebSocket link to the gateway: hello, outbox flush with acks,
// request/response in both directions and reconnect with backoff.
package link

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"freewhatsapp/agent/outbox"
	"freewhatsapp/protocol"
)

var ErrNotConnected = errors.New("not connected to gateway")

const (
	helloTimeout = 10 * time.Second // dial + hello + hello_ok
	writeTimeout = 10 * time.Second
	pingInterval = 25 * time.Second
	stableAfter  = 30 * time.Second // a session up this long resets the backoff
	batchSize    = 100
	readLimit    = 1 << 20

	statusUnauthorized websocket.StatusCode = 4001
	statusUnsupported  websocket.StatusCode = 4002
)

// Handler is called from the read loop (HandleRevoked, HandleUpdateCheck, OnConnected) or from
// a goroutine per request (HandleRequest). Handlers must not wait on Call: responses are read
// by the same loop that runs them.
type Handler interface {
	HandleRequest(ctx context.Context, env protocol.Envelope) protocol.Envelope
	HandleRevoked(connectionIDs []string)
	HandleUpdateCheck()
	OnConnected()
}

// session is one gateway socket; coder/websocket allows concurrent writes, only the read loop reads.
type session struct {
	conn    *websocket.Conn
	done    chan struct{} // closed when the socket is gone; pending Calls fail on it
	mu      sync.Mutex
	pending map[string]chan protocol.Envelope
}

type Link struct {
	url    string
	hello  func() protocol.Hello
	ob     *outbox.Outbox
	h      Handler
	notify chan struct{}

	baseDelay, maxDelay time.Duration // reconnect backoff; tests shrink them
	ackTimeout          time.Duration // a sent event unacked this long closes the session

	mu  sync.Mutex
	cur *session
}

func New(gatewayURL string, hello func() protocol.Hello, ob *outbox.Outbox, h Handler) *Link {
	u := strings.TrimSuffix(gatewayURL, "/")
	if rest, ok := strings.CutPrefix(u, "https://"); ok {
		u = "wss://" + rest
	} else if rest, ok := strings.CutPrefix(u, "http://"); ok {
		u = "ws://" + rest
	}
	return &Link{
		url: u + "/agent/ws", hello: hello, ob: ob, h: h,
		notify:    make(chan struct{}, 1),
		baseDelay: time.Second, maxDelay: time.Minute, ackTimeout: time.Minute,
	}
}

// Run keeps the link up until ctx ends or the gateway rejects the credential (4001) or the
// protocol version (4002). Backoff doubles per failed attempt and resets after a session
// that stayed up at least stableAfter.
func (l *Link) Run(ctx context.Context) error {
	delay := l.baseDelay
	for {
		up, err := l.session(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch websocket.CloseStatus(err) {
		case statusUnauthorized:
			return fmt.Errorf("gateway: unauthorized: %w", err)
		case statusUnsupported:
			return fmt.Errorf("gateway: unsupported protocol: %w", err)
		}
		if up >= stableAfter {
			delay = l.baseDelay
		}
		log.Printf("link: disconnected: %v; retrying in ~%s", err, delay)
		t := time.NewTimer(time.Duration(float64(delay) * (0.8 + 0.4*rand.Float64())))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
		delay = min(delay*2, l.maxDelay)
	}
}

// session runs one connection; up is how long it stayed connected after hello_ok (0 if never).
func (l *Link) session(ctx context.Context) (up time.Duration, err error) {
	hctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	c, _, err := websocket.Dial(hctx, l.url, nil)
	if err != nil {
		return 0, err
	}
	defer c.CloseNow()
	c.SetReadLimit(readLimit)

	hello := l.hello()
	hello.ProtocolVersion = protocol.Version
	req, err := protocol.NewRequest(protocol.TypeHello, "", hello)
	if err != nil {
		return 0, err
	}
	if err := wsjson.Write(hctx, c, req); err != nil {
		return 0, err
	}
	var resp protocol.Envelope
	if err := wsjson.Read(hctx, c, &resp); err != nil {
		return 0, err
	}
	var ok protocol.HelloOK
	if resp.Type != protocol.TypeHelloOK || resp.Decode(&ok) != nil {
		return 0, fmt.Errorf("unexpected hello reply %q", resp.Type)
	}

	connected := time.Now()
	sctx, stop := context.WithCancel(ctx)
	defer stop()
	s := &session{conn: c, done: make(chan struct{}), pending: map[string]chan protocol.Envelope{}}
	l.mu.Lock()
	l.cur = s
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.cur = nil
		l.mu.Unlock()
		close(s.done)
	}()

	if len(ok.RevokedConnections) > 0 {
		l.h.HandleRevoked(ok.RevokedConnections)
	}
	l.h.OnConnected()
	go l.flush(sctx, s)
	go l.keepalive(sctx, s)
	err = l.readLoop(sctx, s)
	return time.Since(connected), err
}

func (l *Link) readLoop(ctx context.Context, s *session) error {
	for {
		var env protocol.Envelope
		if err := wsjson.Read(ctx, s.conn, &env); err != nil {
			return err
		}
		switch env.Type {
		case protocol.TypeAck:
			if err := l.ob.Ack(env.ID); err != nil {
				log.Printf("link: ack %s: %v", env.ID, err) // stays pending; resent next session
			}
			l.Notify() // frees a slot in the flush window
		case protocol.TypeRevoke:
			l.h.HandleRevoked([]string{env.ConnectionID})
		case protocol.TypeUpdateCheck:
			l.h.HandleUpdateCheck()
		case protocol.TypeResponse:
			s.mu.Lock()
			ch := s.pending[env.ID]
			delete(s.pending, env.ID)
			s.mu.Unlock()
			if ch != nil {
				ch <- env
			}
		default:
			go func() { write(ctx, s, l.h.HandleRequest(ctx, env)) }()
		}
	}
}

// flush sends pending outbox events, each at most once per session. Events are taken in
// batches of batchSize in insertion order; a sent-but-unacked event stays in the oldest
// batchSize until acked, so pruning sent to the current batch keeps it bounded.
// The gateway does not ack a rejected event, so an event unacked for ackTimeout closes the
// session and the reconnect resends it (otherwise rejects would sit, or fill the window, forever).
func (l *Link) flush(ctx context.Context, s *session) {
	sent := map[string]time.Time{}
	tick := time.NewTicker(l.ackTimeout / 4)
	defer tick.Stop()
	for {
		for fresh := true; fresh; {
			evs, err := l.ob.Pending(batchSize)
			if err != nil {
				log.Printf("link: outbox pending: %v", err)
				break
			}
			fresh = false
			next := make(map[string]time.Time, len(evs))
			for _, ev := range evs {
				at, ok := sent[ev.ID]
				if !ok {
					if !write(ctx, s, ev) {
						return
					}
					at, fresh = time.Now(), true
				}
				next[ev.ID] = at
			}
			sent = next
		}
		for id, at := range sent {
			if time.Since(at) > l.ackTimeout {
				log.Printf("link: event %s unacked for %s; reconnecting", id, l.ackTimeout)
				s.conn.CloseNow()
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-l.notify:
		case <-tick.C:
		}
	}
}

func (l *Link) keepalive(ctx context.Context, s *session) {
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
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
	}
}

// write reports success; a failed write closes the socket, so the read loop ends and Run reconnects.
func write(ctx context.Context, s *session, env protocol.Envelope) bool {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return wsjson.Write(ctx, s.conn, env) == nil
}

// Call sends req to the gateway and waits for the response with the same ID.
func (l *Link) Call(ctx context.Context, req protocol.Envelope) (protocol.Envelope, error) {
	l.mu.Lock()
	s := l.cur
	l.mu.Unlock()
	if s == nil {
		return protocol.Envelope{}, ErrNotConnected
	}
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
	select {
	case resp := <-ch:
		return resp, nil
	case <-s.done:
		return protocol.Envelope{}, ErrNotConnected
	case <-ctx.Done():
		return protocol.Envelope{}, ctx.Err()
	}
}

// Notify wakes the outbox flusher; safe to call any time, it never blocks.
func (l *Link) Notify() {
	select {
	case l.notify <- struct{}{}:
	default:
	}
}

func (l *Link) Connected() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cur != nil
}
