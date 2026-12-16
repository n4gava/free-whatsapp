package link

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"freewhatsapp/agent/outbox"
	"freewhatsapp/gateway/hub"
	"freewhatsapp/gateway/store"
	"freewhatsapp/protocol"
)

const goodCred = "good-cred"

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

type fakeAuth struct{ conns []store.Connection }

func (f *fakeAuth) DeviceByCredential(_ context.Context, c string) (store.Device, error) {
	if c != goodCred {
		return store.Device{}, store.ErrNotFound
	}
	return store.Device{ID: "dev1"}, nil
}
func (f *fakeAuth) TouchDevice(context.Context, string, string, string, string) error { return nil }
func (f *fakeAuth) DeviceConnections(context.Context, string) ([]store.Connection, error) {
	return f.conns, nil
}

// fakeBackend records event IDs; with failFirst it rejects the first event and signals failed.
type fakeBackend struct {
	failFirst bool
	failed    chan struct{}
	mu        sync.Mutex
	events    []string
}

func (b *fakeBackend) HandleEvent(_ context.Context, _ string, env protocol.Envelope) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, env.ID)
	if b.failFirst && len(b.events) == 1 {
		close(b.failed)
		return errors.New("db down")
	}
	return nil
}
func (b *fakeBackend) got() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.events)
}
func (b *fakeBackend) HandleAgentRequest(_ context.Context, _ string, env protocol.Envelope) protocol.Envelope {
	return protocol.NewResponse(env, protocol.UploadURLResult{URL: "http://up"}, nil)
}
func (b *fakeBackend) DeviceConnected(context.Context, string)    {}
func (b *fakeBackend) DeviceDisconnected(context.Context, string) {}

type fakePresence struct{}

func (fakePresence) Online(context.Context, string) error          { return nil }
func (fakePresence) Refresh(context.Context, string) (bool, error) { return true, nil }
func (fakePresence) Offline(context.Context, string) error         { return nil }

type fakeHandler struct {
	revoked chan []string
	updates chan struct{}
}

func newHandler() *fakeHandler {
	return &fakeHandler{revoked: make(chan []string, 4), updates: make(chan struct{}, 4)}
}
func (h *fakeHandler) HandleRequest(_ context.Context, env protocol.Envelope) protocol.Envelope {
	return protocol.NewResponse(env, protocol.SendResult{MessageID: "m1"}, nil)
}
func (h *fakeHandler) HandleRevoked(ids []string) { h.revoked <- ids }
func (h *fakeHandler) HandleUpdateCheck()         { h.updates <- struct{}{} }
func (h *fakeHandler) OnConnected()               {}

type env struct {
	hub *hub.Hub
	be  *fakeBackend
	ob  *outbox.Outbox
	h   *fakeHandler
	url string
}

func setup(t *testing.T, auth *fakeAuth, be *fakeBackend) *env {
	t.Helper()
	h := hub.New(auth, be, fakePresence{})
	mux := http.NewServeMux()
	mux.Handle("GET /agent/ws", h)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ob, err := outbox.Open(filepath.Join(t.TempDir(), "outbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ob.Close() })
	return &env{hub: h, be: be, ob: ob, h: newHandler(), url: srv.URL}
}

// run starts a Link with the given credential and hello connections; Run's error lands on the returned channel.
func (e *env) run(t *testing.T, cred string, conns ...string) (*Link, chan error) {
	t.Helper()
	l := New(e.url, func() protocol.Hello { return protocol.Hello{Credential: cred, Connections: conns} }, e.ob, e.h)
	l.baseDelay, l.maxDelay = 10*time.Millisecond, 50*time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return l, done
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for", what)
		}
	}
}

func (e *env) pending(t *testing.T) int {
	t.Helper()
	p, err := e.ob.Pending(100)
	if err != nil {
		t.Fatal(err)
	}
	return len(p)
}

func TestOutboxFlushedAndAcked(t *testing.T) {
	e := setup(t, &fakeAuth{}, &fakeBackend{})
	e1, _ := e.ob.Append("c1", protocol.KindMessageSent, map[string]string{"a": "1"})
	e2, _ := e.ob.Append("c1", protocol.KindMessageSent, map[string]string{"a": "2"})
	l, _ := e.run(t, goodCred)
	eventually(t, "outbox drained", func() bool { return e.pending(t) == 0 })
	if got := e.be.got(); !slices.Equal(got, []string{e1.ID, e2.ID}) {
		t.Fatal(got)
	}
	// Notify wakes the flusher for events appended mid-session.
	e3, _ := e.ob.Append("c1", protocol.KindMessageSent, map[string]string{"a": "3"})
	l.Notify()
	eventually(t, "notified event acked", func() bool { return e.pending(t) == 0 })
	if got := e.be.got(); !slices.Equal(got, []string{e1.ID, e2.ID, e3.ID}) {
		t.Fatal(got)
	}
}

func TestResendAfterReconnect(t *testing.T) {
	e := setup(t, &fakeAuth{}, &fakeBackend{failFirst: true, failed: make(chan struct{})})
	ev, _ := e.ob.Append("c1", protocol.KindMessageSent, map[string]string{"a": "1"})
	e.run(t, goodCred)
	select {
	case <-e.be.failed:
	case <-time.After(5 * time.Second):
		t.Fatal("event never reached the backend")
	}
	e.hub.Kick("dev1")
	eventually(t, "resent event acked", func() bool { return e.pending(t) == 0 })
	if got := e.be.got(); !slices.Equal(got, []string{ev.ID, ev.ID}) {
		t.Fatal(got)
	}
}

func TestUnackedEventForcesReconnect(t *testing.T) {
	e := setup(t, &fakeAuth{}, &fakeBackend{failFirst: true, failed: make(chan struct{})})
	ev, _ := e.ob.Append("c1", protocol.KindMessageSent, map[string]string{"a": "1"})
	l := New(e.url, func() protocol.Hello { return protocol.Hello{Credential: goodCred} }, e.ob, e.h)
	l.baseDelay, l.maxDelay, l.ackTimeout = 10*time.Millisecond, 50*time.Millisecond, 300*time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	// No server-side drop: only the link's ack timeout can trigger the resend.
	eventually(t, "resent event acked", func() bool { return e.pending(t) == 0 })
	if got := e.be.got(); !slices.Equal(got, []string{ev.ID, ev.ID}) {
		t.Fatal(got)
	}
}

func TestRevokedOnHello(t *testing.T) {
	e := setup(t, &fakeAuth{}, &fakeBackend{})
	e.run(t, goodCred, "c1")
	select {
	case ids := <-e.h.revoked:
		if !slices.Equal(ids, []string{"c1"}) {
			t.Fatal(ids)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HandleRevoked not called")
	}
}

func TestRevokeAndUpdateCheckDispatched(t *testing.T) {
	e := setup(t, &fakeAuth{}, &fakeBackend{})
	e.run(t, goodCred)
	eventually(t, "device online", func() bool { return e.hub.Has("dev1") })
	if err := e.hub.Send("dev1", protocol.Envelope{Type: protocol.TypeRevoke, ConnectionID: "c9"}); err != nil {
		t.Fatal(err)
	}
	if err := e.hub.Send("dev1", protocol.Envelope{Type: protocol.TypeUpdateCheck}); err != nil {
		t.Fatal(err)
	}
	select {
	case ids := <-e.h.revoked:
		if !slices.Equal(ids, []string{"c9"}) {
			t.Fatal(ids)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HandleRevoked not called")
	}
	select {
	case <-e.h.updates:
	case <-time.After(5 * time.Second):
		t.Fatal("HandleUpdateCheck not called")
	}
}

func TestGatewayRequestDispatched(t *testing.T) {
	e := setup(t, &fakeAuth{}, &fakeBackend{})
	e.run(t, goodCred)
	eventually(t, "device online", func() bool { return e.hub.Has("dev1") })
	req, _ := protocol.NewRequest(protocol.TypeSendText, "c1", protocol.SendText{To: "x", Text: "oi"})
	resp, err := e.hub.Call(t.Context(), "dev1", req)
	var r protocol.SendResult
	if err != nil || resp.ID != req.ID || resp.Decode(&r) != nil || r.MessageID != "m1" {
		t.Fatal(resp, err)
	}
}

func TestCallToGateway(t *testing.T) {
	e := setup(t, &fakeAuth{}, &fakeBackend{})
	l := New(e.url, func() protocol.Hello { return protocol.Hello{Credential: goodCred} }, e.ob, e.h)
	req, _ := protocol.NewRequest(protocol.TypeUploadURL, "c1", protocol.UploadURL{ContentType: "image/png", Size: 1})
	if _, err := l.Call(t.Context(), req); !errors.Is(err, ErrNotConnected) {
		t.Fatal(err)
	}
	l, _ = e.run(t, goodCred)
	eventually(t, "link connected", l.Connected)
	resp, err := l.Call(t.Context(), req)
	var r protocol.UploadURLResult
	if err != nil || resp.ID != req.ID || resp.Decode(&r) != nil || r.URL != "http://up" {
		t.Fatal(resp, err)
	}
}

func TestUnauthorizedStops(t *testing.T) {
	e := setup(t, &fakeAuth{}, &fakeBackend{})
	_, done := e.run(t, "wrong")
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "unauthorized") {
			t.Fatal(err)
		}
		done <- err // let the cleanup drain it
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop on 4001")
	}
}

func TestUnsupportedProtocolStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_, _, _ = c.Read(r.Context()) // the hello
		c.Close(4002, "unsupported protocol")
	}))
	t.Cleanup(srv.Close)
	l := New(srv.URL, func() protocol.Hello { return protocol.Hello{} }, nil, newHandler())
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := l.Run(ctx); err == nil || !strings.Contains(err.Error(), "unsupported protocol") {
		t.Fatal(err)
	}
}
