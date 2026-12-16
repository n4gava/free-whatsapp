package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"freewhatsapp/gateway/router"
	"freewhatsapp/gateway/store"
	"freewhatsapp/protocol"
)

const goodCred = "good-cred"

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

// fakeBackend fails the first HandleEvent and accepts the rest.
type fakeBackend struct {
	mu     sync.Mutex
	events int
}

func (b *fakeBackend) HandleEvent(context.Context, string, protocol.Envelope) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events++
	if b.events == 1 {
		return errors.New("db down")
	}
	return nil
}
func (b *fakeBackend) HandleAgentRequest(_ context.Context, _ string, env protocol.Envelope) protocol.Envelope {
	return protocol.NewResponse(env, nil, nil)
}
func (b *fakeBackend) DeviceConnected(context.Context, string)    {}
func (b *fakeBackend) DeviceDisconnected(context.Context, string) {}

type fakePresence struct{}

func (fakePresence) Online(context.Context, string) error          { return nil }
func (fakePresence) Refresh(context.Context, string) (bool, error) { return true, nil }
func (fakePresence) Offline(context.Context, string) error         { return nil }

func newServer(t *testing.T, auth *fakeAuth) (*Hub, string) {
	t.Helper()
	h := New(auth, &fakeBackend{}, fakePresence{})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return h, "ws" + strings.TrimPrefix(srv.URL, "http")
}

// dial connects and sends a hello; it does not read the reply.
func dial(t *testing.T, url string, hello protocol.Hello) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.Dial(t.Context(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	env, _ := protocol.NewRequest(protocol.TypeHello, "", hello)
	if err := wsjson.Write(t.Context(), c, env); err != nil {
		t.Fatal(err)
	}
	return c
}

func read(t *testing.T, c *websocket.Conn) (protocol.Envelope, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var env protocol.Envelope
	err := wsjson.Read(ctx, c, &env)
	return env, err
}

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

// connect dials with the good credential, waits until h holds the device and returns the decoded hello_ok.
func connect(t *testing.T, h *Hub, url string, conns ...string) (*websocket.Conn, protocol.HelloOK) {
	t.Helper()
	c := dial(t, url, protocol.Hello{Credential: goodCred, ProtocolVersion: protocol.Version, Connections: conns})
	env, err := read(t, c)
	if err != nil || env.Type != protocol.TypeHelloOK {
		t.Fatal(env, err)
	}
	var ok protocol.HelloOK
	if err := env.Decode(&ok); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !h.Has(ok.DeviceID); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("device never registered")
		}
	}
	return c, ok
}

func TestHelloRejectsBadCredential(t *testing.T) {
	_, url := newServer(t, &fakeAuth{})
	c := dial(t, url, protocol.Hello{Credential: "wrong", ProtocolVersion: protocol.Version})
	if _, err := read(t, c); websocket.CloseStatus(err) != 4001 {
		t.Fatal(err)
	}
}

func TestProtocolVersionWindow(t *testing.T) {
	_, url := newServer(t, &fakeAuth{})
	c := dial(t, url, protocol.Hello{Credential: goodCred, ProtocolVersion: protocol.Version - 1})
	if env, err := read(t, c); err != nil || env.Type != protocol.TypeHelloOK {
		t.Fatal(env, err)
	}
	c = dial(t, url, protocol.Hello{Credential: goodCred, ProtocolVersion: protocol.Version + 1})
	if _, err := read(t, c); websocket.CloseStatus(err) != 4002 {
		t.Fatal(err)
	}
}

func TestHelloReportsRevokedConnections(t *testing.T) {
	h, url := newServer(t, &fakeAuth{conns: []store.Connection{{ID: "c1"}}})
	_, ok := connect(t, h, url, "c1", "c2")
	if ok.DeviceID != "dev1" || !slices.Equal(ok.RevokedConnections, []string{"c2"}) {
		t.Fatal(ok)
	}
}

func TestEventAckedOnlyOnSuccess(t *testing.T) {
	h, url := newServer(t, &fakeAuth{})
	c, _ := connect(t, h, url)
	ev, _ := protocol.NewRequest(protocol.TypeEvent, "c1", protocol.Event{Seq: 1, Kind: protocol.KindMessageSent})
	_ = wsjson.Write(t.Context(), c, ev)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	var got protocol.Envelope
	err := wsjson.Read(ctx, c, &got)
	cancel()
	if err == nil {
		t.Fatal("unexpected frame after failed event:", got)
	}
	// A read cancelled by ctx closes the socket in coder/websocket: redial for the resend.
	c, _ = connect(t, h, url)
	_ = wsjson.Write(t.Context(), c, ev)
	if got, err := read(t, c); err != nil || got.Type != protocol.TypeAck || got.ID != ev.ID {
		t.Fatal(got, err)
	}
}

// agent answers every request it reads with SendResult{MessageID: "m1"}.
func agent(c *websocket.Conn) {
	go func() {
		for {
			var req protocol.Envelope
			if wsjson.Read(context.Background(), c, &req) != nil {
				return
			}
			_ = wsjson.Write(context.Background(), c, protocol.NewResponse(req, protocol.SendResult{MessageID: "m1"}, nil))
		}
	}()
}

func call(t *testing.T, h *Hub) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, _ := protocol.NewRequest(protocol.TypeSendText, "c1", protocol.SendText{To: "x", Text: "oi"})
	resp, err := h.Call(ctx, "dev1", req)
	if err != nil {
		return "", err
	}
	if resp.ID != req.ID {
		t.Fatal("response id", resp.ID, req.ID)
	}
	var r protocol.SendResult
	err = resp.Decode(&r)
	return r.MessageID, err
}

func TestCallRoundTrip(t *testing.T) {
	h, url := newServer(t, &fakeAuth{})
	c, _ := connect(t, h, url)
	agent(c)
	if id, err := call(t, h); err != nil || id != "m1" {
		t.Fatal(id, err)
	}
}

func TestCallFailsFastOnDisconnect(t *testing.T) {
	h, url := newServer(t, &fakeAuth{})
	c, _ := connect(t, h, url)
	go func() {
		var req protocol.Envelope
		_ = wsjson.Read(context.Background(), c, &req)
		c.CloseNow()
	}()
	start := time.Now()
	_, err := call(t, h)
	if !errors.Is(err, ErrNotConnected) || !errors.Is(err, router.ErrOffline) || time.Since(start) > time.Second {
		t.Fatal(err, time.Since(start))
	}
}

func TestSecondConnectionReplacesFirst(t *testing.T) {
	h, url := newServer(t, &fakeAuth{})
	c1, _ := connect(t, h, url)
	c2, _ := connect(t, h, url)
	if _, err := read(t, c1); websocket.CloseStatus(err) != 4000 {
		t.Fatal(err)
	}
	agent(c2)
	if id, err := call(t, h); err != nil || id != "m1" {
		t.Fatal(id, err)
	}
}

type fakeEnroller struct{ err error }

func (f fakeEnroller) EnrollNewDevice(_ context.Context, token, os, arch, version string) (string, string, store.Connection, error) {
	if f.err != nil {
		return "", "", store.Connection{}, f.err
	}
	if token != "tok" || os != "linux" || arch != "amd64" || version != "1.0.0" {
		return "", "", store.Connection{}, errors.New("bad args")
	}
	return "dev1", "cred1", store.Connection{ID: "c1"}, nil
}

func TestEnrollHandler(t *testing.T) {
	body := `{"token":"tok","os":"linux","arch":"amd64","agent_version":"1.0.0"}`
	post := func(e Enroller) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		EnrollHandler(e).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/agent/enroll", bytes.NewBufferString(body)))
		return w
	}
	w := post(fakeEnroller{})
	var got struct{ DeviceID, Credential, ConnectionID string }
	raw := w.Body.String()
	if w.Code != 200 || json.Unmarshal([]byte(raw), &got) != nil || got.Credential != "cred1" ||
		!strings.Contains(raw, `"device_id":"dev1"`) || !strings.Contains(raw, `"connection_id":"c1"`) {
		t.Fatal(w.Code, raw)
	}
	w = post(fakeEnroller{err: store.ErrTokenInvalid})
	if w.Code != http.StatusGone || strings.TrimSpace(w.Body.String()) != `{"error":{"code":"token_invalid"}}` {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestLargeEventAcked(t *testing.T) {
	h, url := newServer(t, &fakeAuth{})
	c, _ := connect(t, h, url)
	data, _ := json.Marshal(map[string]string{"text": strings.Repeat("a", 64<<10)})
	ev, _ := protocol.NewRequest(protocol.TypeEvent, "c1", protocol.Event{Seq: 1, Kind: protocol.KindMessageReceived, Data: data})
	// fakeBackend rejects the first event, so the second send is the one acked.
	_ = wsjson.Write(t.Context(), c, ev)
	_ = wsjson.Write(t.Context(), c, ev)
	if got, err := read(t, c); err != nil || got.Type != protocol.TypeAck || got.ID != ev.ID {
		t.Fatal(got, err)
	}
}
