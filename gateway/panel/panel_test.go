package panel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"freewhatsapp/gateway/conns"
	"freewhatsapp/gateway/store"
	"freewhatsapp/internal/testenv"
	"freewhatsapp/protocol"
)

var ctx = context.Background()

type nop struct{}

func (nop) Send(context.Context, string, protocol.Envelope) error            { return nil }
func (nop) ConnectionStatus(context.Context, store.Connection, string) error { return nil }

const pub = "https://gw.example"

func setup(t *testing.T) (http.Handler, *store.Store, store.Account) {
	st, err := store.Open(ctx, testenv.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	svc := &conns.Service{Store: st, Router: nop{}, Notify: nop{}, PublicURL: pub}
	acc, _, _ := st.CreateAccount(ctx, "A", "")
	return New(st, svc, []byte("0123456789abcdef0123456789abcdef"), pub), st, acc
}

func do(h http.Handler, method, path string, form url.Values, cookie *http.Cookie, origin bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin {
		r.Header.Set("Origin", pub)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func login(t *testing.T, h http.Handler, email, pw string) *http.Cookie {
	w := do(h, "POST", "/login", url.Values{"email": {email}, "password": {pw}}, nil, true)
	if w.Code != 303 || len(w.Result().Cookies()) == 0 {
		t.Fatal(w.Code, w.Body)
	}
	return w.Result().Cookies()[0]
}

func TestSessionTamper(t *testing.T) {
	sessionKey = []byte("k")
	v := signSession("u1", time.Now().Add(time.Hour))
	if id, ok := verifySession(v); !ok || id != "u1" {
		t.Fatal(id, ok)
	}
	b := []byte(v)
	b[len(b)-3] ^= 1
	if _, ok := verifySession(string(b)); ok {
		t.Fatal("tampered accepted")
	}
	if _, ok := verifySession(signSession("u1", time.Now().Add(-time.Second))); ok {
		t.Fatal("expired accepted")
	}
}

func TestLoginFlow(t *testing.T) {
	h, st, acc := setup(t)
	st.CreateUser(ctx, acc.ID, "a@x.com", "pw12345", false)
	st.CreateConnection(ctx, acc.ID, "Loja Centro")
	c := login(t, h, "a@x.com", "pw12345")
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || !c.Secure {
		t.Fatal(c)
	}
	w := do(h, "GET", "/connections", nil, c, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Loja Centro") {
		t.Fatal(w.Code, w.Body)
	}
	if w := do(h, "GET", "/connections", nil, nil, false); w.Code != 303 {
		t.Fatal(w.Code)
	}
}

func TestCSRF(t *testing.T) {
	h, st, acc := setup(t)
	st.CreateUser(ctx, acc.ID, "a@x.com", "pw12345", false)
	c := login(t, h, "a@x.com", "pw12345")
	if w := do(h, "POST", "/connections", url.Values{"name": {"x"}}, c, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := do(h, "POST", "/login", url.Values{}, nil, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestAdminOnlySuperadmin(t *testing.T) {
	h, st, acc := setup(t)
	st.CreateUser(ctx, acc.ID, "a@x.com", "pw12345", false)
	st.CreateUser(ctx, acc.ID, "s@x.com", "pw12345", true)
	if w := do(h, "GET", "/admin/accounts", nil, login(t, h, "a@x.com", "pw12345"), false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	su := login(t, h, "s@x.com", "pw12345")
	if w := do(h, "GET", "/admin/accounts", nil, su, false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	w := do(h, "POST", "/admin/accounts", url.Values{"name": {"Nova"}, "email": {"n@x.com"}, "password": {"pw1"}}, su, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Nova") {
		t.Fatal(w.Code, w.Body)
	}
	login(t, h, "n@x.com", "pw1")
}

func TestCreateRedirectsAndShowsInstallerOnce(t *testing.T) {
	h, st, acc := setup(t)
	st.CreateUser(ctx, acc.ID, "a@x.com", "pw12345", false)
	c := login(t, h, "a@x.com", "pw12345")
	w := do(h, "POST", "/connections", url.Values{"name": {"Loja"}}, c, true)
	loc := w.Header().Get("Location")
	if w.Code != 303 || !strings.HasPrefix(loc, "/connections/") {
		t.Fatal(w.Code, loc)
	}
	flash := w.Result().Cookies()[0]
	r := httptest.NewRequest("GET", loc, nil)
	r.AddCookie(c)
	r.AddCookie(flash)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), pub+"/i/") || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("link not shown once", w.Body)
	}
	// Reload: no link, but the page says how to get one.
	body := do(h, "GET", loc, nil, c, false).Body.String()
	if strings.Contains(body, "/i/") || !strings.Contains(body, "Gerar link do instalador") {
		t.Fatal(body)
	}
}

func TestReissueRedirectsAndConfirmsWhenInstalled(t *testing.T) {
	h, st, acc := setup(t)
	st.CreateUser(ctx, acc.ID, "a@x.com", "pw12345", false)
	conn, _, _ := st.CreateConnection(ctx, acc.ID, "Loja")
	c := login(t, h, "a@x.com", "pw12345")
	w := do(h, "POST", "/connections/"+conn.ID+"/installer", nil, c, true)
	if w.Code != 303 || w.Header().Get("Location") != "/connections/"+conn.ID {
		t.Fatal(w.Code, w.Header())
	}
	if err := st.SetConnectionStatus(ctx, conn.ID, protocol.StatusConnected); err != nil {
		t.Fatal(err)
	}
	if body := do(h, "GET", "/connections/"+conn.ID, nil, c, false).Body.String(); !strings.Contains(body, "confirm(") {
		t.Fatal(body)
	}
}

func TestRotateShownOnce(t *testing.T) {
	h, st, acc := setup(t)
	st.CreateUser(ctx, acc.ID, "a@x.com", "pw12345", false)
	c := login(t, h, "a@x.com", "pw12345")
	w := do(h, "POST", "/account", url.Values{"action": {"rotate_key"}}, c, true)
	if !strings.Contains(w.Body.String(), "fw_") {
		t.Fatal(w.Body)
	}
	if strings.Contains(do(h, "GET", "/account", nil, c, false).Body.String(), "fw_") {
		t.Fatal("key shown again")
	}
}

func TestShortSecretPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	New(nil, nil, []byte("short"), pub)
}

func TestCrossAccountIsolation(t *testing.T) {
	h, st, acc := setup(t)
	st.CreateUser(ctx, acc.ID, "a@x.com", "pw12345", false)
	b, _, _ := st.CreateAccount(ctx, "B", "")
	bc, tok, err := st.CreateConnection(ctx, b.ID, "Segredo B")
	if err != nil {
		t.Fatal(err)
	}
	c := login(t, h, "a@x.com", "pw12345")
	for _, r := range [][2]string{{"GET", "/connections/" + bc.ID}, {"POST", "/connections/" + bc.ID + "/installer"}, {"POST", "/connections/" + bc.ID + "/revoke"}} {
		if w := do(h, r[0], r[1], nil, c, true); w.Code != 404 {
			t.Fatal(r, w.Code)
		}
	}
	got, err := st.ConnectionByToken(ctx, tok)
	if err != nil || got.ID != bc.ID || got.Status != protocol.StatusPendingInstall {
		t.Fatal(got, err)
	}
}

func TestReissueRevokedIs404(t *testing.T) {
	h, st, acc := setup(t)
	st.CreateUser(ctx, acc.ID, "a@x.com", "pw12345", false)
	conn, _, err := st.CreateConnection(ctx, acc.ID, "Loja")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RevokeConnection(ctx, acc.ID, conn.ID); err != nil {
		t.Fatal(err)
	}
	c := login(t, h, "a@x.com", "pw12345")
	if w := do(h, "POST", "/connections/"+conn.ID+"/installer", nil, c, true); w.Code != 404 {
		t.Fatal(w.Code, w.Body)
	}
}
