package manager

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"freewhatsapp/agent/outbox"
	"freewhatsapp/agent/paths"
	"freewhatsapp/protocol"
)

type fakeWA struct {
	mu        sync.Mutex
	status    string
	texts     []protocol.SendText
	loggedOut bool
	closed    bool
}

func (f *fakeWA) Start(context.Context) error { return nil }
func (f *fakeWA) Status() string              { return f.status }
func (f *fakeWA) SendText(_ context.Context, p protocol.SendText) (protocol.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.texts = append(f.texts, p)
	return protocol.SendResult{}, nil
}
func (f *fakeWA) SendMedia(context.Context, protocol.SendMedia) (protocol.SendResult, error) {
	return protocol.SendResult{}, nil
}
func (f *fakeWA) CheckNumber(context.Context, protocol.CheckNumber) (protocol.CheckNumberResult, error) {
	return protocol.CheckNumberResult{}, nil
}
func (f *fakeWA) Logout(context.Context) error {
	f.mu.Lock()
	f.loggedOut = true
	f.mu.Unlock()
	return nil
}
func (f *fakeWA) Close()    { f.mu.Lock(); f.closed = true; f.mu.Unlock() }
func (f *fakeWA) sent() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.texts) }
func (f *fakeWA) out() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.loggedOut && f.closed }

type fakeGW struct {
	mu     sync.Mutex
	tokens []string
}

func (g *fakeGW) Call(_ context.Context, req protocol.Envelope) (protocol.Envelope, error) {
	var e protocol.Enroll
	_ = req.Decode(&e)
	g.mu.Lock()
	g.tokens = append(g.tokens, e.Token)
	g.mu.Unlock()
	return protocol.NewResponse(req, protocol.EnrollResult{ConnectionID: "c9"}, nil), nil
}
func (g *fakeGW) got() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.tokens...)
}

type rig struct {
	m     *Manager
	p     paths.Paths
	ob    *outbox.Outbox
	gw    *fakeGW
	was   map[string]*fakeWA
	empty chan struct{}
}

func newRig(t *testing.T) *rig {
	p := paths.ForRoot(t.TempDir(), "linux")
	for _, d := range []string{p.ConnectionsDir, p.Inbox} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ob, err := outbox.Open(p.Outbox)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ob.Close() })
	r := &rig{p: p, ob: ob, gw: &fakeGW{}, was: map[string]*fakeWA{}, empty: make(chan struct{}, 1)}
	var mu sync.Mutex
	open := func(_ context.Context, _, id string) (WA, error) {
		if id == "bad" {
			return nil, os.ErrInvalid
		}
		mu.Lock()
		defer mu.Unlock()
		f := &fakeWA{}
		r.was[id] = f
		return f, nil
	}
	r.m = New(p, ob, r.gw, open, func() {}, func() { r.empty <- struct{}{} })
	return r
}

func (r *rig) wa(id string) *fakeWA { return r.was[id] }

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timeout waiting for %s", what)
}

func pending(t *testing.T, ob *outbox.Outbox) []protocol.Envelope {
	t.Helper()
	ev, err := ob.Pending(100)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

const tok = "abcdefghijklmnopqrstuvwxyz234567"

func TestAddViaInbox(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// ignored files must stay untouched; an invalid token is marked failed without calling the gateway
	_ = os.WriteFile(filepath.Join(r.p.Inbox, ".hidden"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(r.p.Inbox, "bad"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(r.p.Inbox, tok), nil, 0o600)
	go r.m.WatchInbox(ctx)
	eventually(t, "enroll", func() bool { return len(r.gw.got()) == 1 })
	if r.gw.got()[0] != tok {
		t.Fatalf("token = %v", r.gw.got())
	}
	eventually(t, "inbox cleanup", func() bool {
		_, err := os.Stat(filepath.Join(r.p.Inbox, tok))
		_, err2 := os.Stat(filepath.Join(r.p.Inbox, "bad.failed"))
		return os.IsNotExist(err) && err2 == nil
	})
	if _, err := os.Stat(r.p.Connection("c9")); err != nil {
		t.Fatal(err)
	}
	if ids := r.m.IDs(); len(ids) != 1 || ids[0] != "c9" {
		t.Fatalf("ids = %v", ids)
	}
}

func TestRequestRouting(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"c1", "c2"} {
		_ = os.MkdirAll(r.p.Connection(id), 0o755)
	}
	if err := r.m.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	req, _ := protocol.NewRequest(protocol.TypeSendText, "c2", protocol.SendText{To: "5511999999999", Text: "hi"})
	if resp := r.m.HandleRequest(context.Background(), req); resp.Error != nil {
		t.Fatal(resp.Error)
	}
	if r.wa("c2").sent() != 1 || r.wa("c1").sent() != 0 {
		t.Fatal("routed to wrong session")
	}
	req.ConnectionID = "c404"
	if resp := r.m.HandleRequest(context.Background(), req); resp.Error == nil || resp.Error.Code != protocol.ErrCodeUnknownConnection {
		t.Fatalf("resp = %+v", resp)
	}
}

func TestRevokeWipes(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"c1", "c2"} {
		_ = os.MkdirAll(r.p.Connection(id), 0o755)
	}
	if err := r.m.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.m.Emit("c1", protocol.KindConnectionStatus, protocol.ConnectionStatusData{Status: "connected"})
	r.m.HandleRevoked([]string{"c1"})
	if len(r.m.IDs()) != 1 {
		t.Fatal("session not removed synchronously")
	}
	eventually(t, "wipe", func() bool {
		_, err := os.Stat(r.p.Connection("c1"))
		return os.IsNotExist(err) && r.wa("c1").out() && len(pending(t, r.ob)) == 0
	})
	select {
	case <-r.empty:
		t.Fatal("onEmpty called too early")
	default:
	}
	r.m.HandleRevoked([]string{"c2"})
	select {
	case <-r.empty:
	case <-time.After(3 * time.Second):
		t.Fatal("onEmpty not called")
	}
}

func TestOnConnectedReemitsStatus(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"c1", "c2"} {
		_ = os.MkdirAll(r.p.Connection(id), 0o755)
	}
	if err := r.m.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.wa("c1").status = "connected"
	r.m.OnConnected()
	ev := pending(t, r.ob)
	if len(ev) != 1 || ev[0].ConnectionID != "c1" {
		t.Fatalf("events = %+v", ev)
	}
	var e protocol.Event
	_ = ev[0].Decode(&e)
	if e.Kind != protocol.KindConnectionStatus {
		t.Fatalf("kind = %s", e.Kind)
	}
}

func TestRevokeWipesUnopenedConnection(t *testing.T) {
	r := newRig(t)
	_ = os.MkdirAll(r.p.Connection("bad"), 0o755)
	if err := r.m.LoadAll(context.Background()); err == nil {
		t.Fatal("expected LoadAll error")
	}
	r.m.Emit("bad", protocol.KindConnectionStatus, protocol.ConnectionStatusData{Status: "connected"})
	r.m.HandleRevoked([]string{"bad", "../x"})
	eventually(t, "wipe", func() bool {
		_, err := os.Stat(r.p.Connection("bad"))
		return os.IsNotExist(err) && len(pending(t, r.ob)) == 0
	})
	select {
	case <-r.empty:
	case <-time.After(3 * time.Second):
		t.Fatal("onEmpty not called")
	}
}

func TestCloseAllKeepsData(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"c1", "c2"} {
		_ = os.MkdirAll(r.p.Connection(id), 0o755)
	}
	if err := r.m.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.m.CloseAll()
	r.m.CloseAll() // second call is a no-op
	for _, id := range []string{"c1", "c2"} {
		if f := r.wa(id); !f.closed || f.loggedOut {
			t.Fatalf("%s closed=%v loggedOut=%v", id, f.closed, f.loggedOut)
		}
		if _, err := os.Stat(r.p.Connection(id)); err != nil {
			t.Fatalf("%s folder wiped: %v", id, err)
		}
	}
	if len(r.m.IDs()) != 0 {
		t.Fatalf("ids = %v", r.m.IDs())
	}
}

func TestRevokeLastIgnoresStrayFiles(t *testing.T) {
	r := newRig(t)
	_ = os.MkdirAll(r.p.Connection("c1"), 0o755)
	_ = os.WriteFile(r.p.Connection(".DS_Store"), nil, 0o600)
	if err := r.m.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.m.HandleRevoked([]string{"c1"})
	select {
	case <-r.empty:
	case <-time.After(3 * time.Second):
		t.Fatal("onEmpty not called with a stray file left in connections/")
	}
}
