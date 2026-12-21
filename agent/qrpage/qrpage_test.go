package qrpage

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func get(t *testing.T, u string) (*http.Response, string) {
	t.Helper()
	r, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r, string(b)
}

func start(t *testing.T, n *int32) *Page {
	t.Helper()
	p, err := Start(func(string) error { atomic.AddInt32(n, 1); return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestSecretPrefixRequired(t *testing.T) {
	var n int32
	p := start(t, &n)
	host := strings.SplitN(strings.TrimPrefix(p.URL(), "http://"), "/", 2)[0]
	for _, path := range []string{"/state.json", "/deadbeef/state.json"} {
		if r, _ := get(t, "http://"+host+path); r.StatusCode != 404 {
			t.Fatalf("%s: got %d", path, r.StatusCode)
		}
	}
}

func TestQRServedAndOpenedOnce(t *testing.T) {
	var n int32
	p := start(t, &n)
	p.ShowQR("c1", "code1")
	p.ShowQR("c1", "code1")
	if n != 1 {
		t.Fatalf("open called %d times", n)
	}
	r, _ := get(t, p.URL()+"qr/c1.png")
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "image/png" || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("qr: %d %v", r.StatusCode, r.Header)
	}
	r, body := get(t, p.URL()+"state.json")
	if r.Header.Get("Cache-Control") != "no-store" || strings.Contains(body, "code1") || !strings.Contains(body, `"connection_id":"c1"`) {
		t.Fatalf("state: %v %s", r.Header, body)
	}
	// reopens only after leaving waiting_qr
	p.SetStatus("c1", "connected")
	p.ShowQR("c1", "code2")
	if n != 2 {
		t.Fatalf("open called %d times, want 2", n)
	}
}

func TestConnectedHidesQR(t *testing.T) {
	var n int32
	p := start(t, &n)
	p.ShowQR("c1", "code1")
	p.SetStatus("c1", "connected")
	if r, _ := get(t, p.URL()+"qr/c1.png"); r.StatusCode != 404 {
		t.Fatalf("got %d", r.StatusCode)
	}
}
