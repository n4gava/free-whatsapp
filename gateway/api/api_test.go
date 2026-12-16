package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"freewhatsapp/gateway/conns"
	"freewhatsapp/gateway/store"
	"freewhatsapp/internal/testenv"
	"freewhatsapp/protocol"
)

var ctx = context.Background()

type fakeCaller struct {
	calls  []protocol.Envelope
	device string
	resp   protocol.Envelope
	err    error
	block  bool
}

func (f *fakeCaller) Call(c context.Context, deviceID string, req protocol.Envelope) (protocol.Envelope, error) {
	f.calls = append(f.calls, req)
	f.device = deviceID
	if f.block {
		<-c.Done()
		return protocol.Envelope{}, c.Err()
	}
	return f.resp, f.err
}

type nopSender struct{}

func (nopSender) Send(context.Context, string, protocol.Envelope) error { return nil }

type nopNotifier struct{}

func (nopNotifier) ConnectionStatus(context.Context, store.Connection, string) error { return nil }

type env struct {
	st  *store.Store
	h   *handler
	fc  *fakeCaller
	acc store.Account
	key string
}

func setup(t *testing.T) env {
	t.Helper()
	st, err := store.Open(ctx, testenv.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	fc := &fakeCaller{}
	svc := &conns.Service{Store: st, Router: nopSender{}, Notify: nopNotifier{}, PublicURL: "https://gw.example"}
	acc, key, err := st.CreateAccount(ctx, "A", "")
	if err != nil {
		t.Fatal(err)
	}
	return env{st, New(st, svc, fc).(*handler), fc, acc, key}
}

func (e env) do(key, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func errCode(w *httptest.ResponseRecorder) string {
	var b struct{ Error struct{ Code string } }
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	return b.Error.Code
}

// connected creates a connection bound to a device and marks it connected.
func (e env) connected(t *testing.T) string {
	t.Helper()
	_, url, err := e.h.svc.Create(ctx, e.acc.ID, "Loja")
	if err != nil {
		t.Fatal(err)
	}
	_, _, c, err := e.st.EnrollNewDevice(ctx, strings.TrimPrefix(url, "https://gw.example/i/"), "linux", "amd64", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetConnectionStatus(ctx, c.ID, protocol.StatusConnected); err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func TestAuthRequired(t *testing.T) {
	e := setup(t)
	if w := e.do("", "GET", "/v1/connections", ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := e.do("wrong", "GET", "/v1/connections", ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestCreateAndList(t *testing.T) {
	e := setup(t)
	w := e.do(e.key, "POST", "/v1/connections", `{"name":"Loja"}`)
	var c struct{ ID, Status, InstallerURL string }
	_ = json.Unmarshal([]byte(strings.NewReplacer("installer_url", "InstallerURL").Replace(w.Body.String())), &c)
	if w.Code != 201 || !strings.Contains(c.InstallerURL, "/i/") || c.Status != protocol.StatusPendingInstall {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := e.do(e.key, "GET", "/v1/connections", ""); w.Code != 200 || !strings.Contains(w.Body.String(), c.ID) {
		t.Fatal(w.Body.String())
	}
	_, key2, _ := e.st.CreateAccount(ctx, "B", "")
	if w := e.do(key2, "GET", "/v1/connections/"+c.ID, ""); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := e.do(e.key, "POST", "/v1/connections/"+c.ID+"/installer", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "/i/") {
		t.Fatal(w.Body.String())
	}
	if w := e.do(key2, "DELETE", "/v1/connections/"+c.ID, ""); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := e.do(e.key, "DELETE", "/v1/connections/"+c.ID, ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
}

func TestSendOffline(t *testing.T) {
	e := setup(t)
	c, _, _ := e.h.svc.Create(ctx, e.acc.ID, "Loja")
	w := e.do(e.key, "POST", "/v1/connections/"+c.ID+"/messages", `{"to":"5511","type":"text","text":"hi"}`)
	if w.Code != 409 || errCode(w) != "connection_offline" || len(e.fc.calls) != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestSendText(t *testing.T) {
	e := setup(t)
	id := e.connected(t)
	e.fc.resp, _ = protocol.NewRequest(protocol.TypeResponse, id, protocol.SendResult{MessageID: "m1"})
	w := e.do(e.key, "POST", "/v1/connections/"+id+"/messages", `{"to":"5511","type":"text","text":"hi"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"message_id":"m1"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	req := e.fc.calls[0]
	var p protocol.SendText
	_ = req.Decode(&p)
	if req.Type != protocol.TypeSendText || req.ConnectionID != id || p.To != "5511" || p.Text != "hi" || e.fc.device == "" {
		t.Fatal(req, e.fc.device)
	}
}

func TestSendMediaAndCheckNumber(t *testing.T) {
	e := setup(t)
	id := e.connected(t)
	e.fc.resp, _ = protocol.NewRequest(protocol.TypeResponse, id, protocol.SendResult{MessageID: "m2"})
	w := e.do(e.key, "POST", "/v1/connections/"+id+"/messages", `{"to":"5511","type":"image","url":"http://x/a.png","caption":"c"}`)
	var p protocol.SendMedia
	_ = e.fc.calls[0].Decode(&p)
	if w.Code != 200 || e.fc.calls[0].Type != protocol.TypeSendMedia || p.Kind != "image" || p.URL != "http://x/a.png" {
		t.Fatal(w.Code, w.Body.String(), p)
	}
	e.fc.resp, _ = protocol.NewRequest(protocol.TypeResponse, id, protocol.CheckNumberResult{Exists: true, JID: "j"})
	w = e.do(e.key, "POST", "/v1/connections/"+id+"/check-number", `{"phone":"5511"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"exists":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestAgentErrors(t *testing.T) {
	e := setup(t)
	id := e.connected(t)
	for code, want := range map[string]int{
		protocol.ErrCodeNotOnWhatsApp: 422, protocol.ErrCodeBadRequest: 400,
		protocol.ErrCodeOffline: 409, protocol.ErrCodeUnknownConnection: 409, protocol.ErrCodeInternal: 502,
	} {
		e.fc.resp = protocol.Envelope{Error: &protocol.Error{Code: code, Message: "x"}}
		w := e.do(e.key, "POST", "/v1/connections/"+id+"/check-number", `{"phone":"5511"}`)
		if w.Code != want {
			t.Fatal(code, w.Code)
		}
	}
}

func TestSendAgentTimeout(t *testing.T) {
	e := setup(t)
	id := e.connected(t)
	e.h.timeout = 50 * time.Millisecond
	e.fc.block = true
	w := e.do(e.key, "POST", "/v1/connections/"+id+"/messages", `{"to":"5511","type":"text","text":"hi"}`)
	if w.Code != http.StatusGatewayTimeout || errCode(w) != "agent_timeout" {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestValidation(t *testing.T) {
	e := setup(t)
	id := e.connected(t)
	for _, body := range []string{
		`{"to":"5511","type":"sticker"}`,
		`{"to":"5511","type":"text","text":""}`,
		`{"type":"text","text":"x"}`,
		`{"to":"5511","type":"image"}`,
	} {
		if w := e.do(e.key, "POST", "/v1/connections/"+id+"/messages", body); w.Code != 400 {
			t.Fatal(body, w.Code)
		}
	}
	if len(e.fc.calls) != 0 {
		t.Fatal("caller invoked")
	}
}
