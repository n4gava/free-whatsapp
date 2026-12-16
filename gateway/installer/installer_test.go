package installer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freewhatsapp/gateway/store"
)

const tok = "abcdefghijklmnopqrstuvwxyz234567"

type lookup struct{ err error }

func (l lookup) ConnectionByToken(context.Context, string) (store.Connection, error) {
	return store.Connection{}, l.err
}

func do(t *testing.T, h http.Handler, path, ua string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("User-Agent", ua)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestInvalidTokenGone(t *testing.T) {
	dir := t.TempDir()
	// malformed token and a well-formed token rejected by the store
	for _, tk := range []string{"x", tok} {
		h := New(lookup{store.ErrTokenInvalid}, dir, "https://x")
		for _, p := range []string{"", "/install.sh", "/download/windows-amd64"} {
			if w := do(t, h, "/i/"+tk+p, ""); w.Code != 410 {
				t.Fatalf("%s%s: %d", tk, p, w.Code)
			}
		}
	}
}

func TestWindowsFilenameCarriesToken(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "freewhatsapp-agent-windows-amd64.exe"), []byte("MZ"), 0o644)
	h := New(lookup{}, dir, "https://x")
	w := do(t, h, "/i/"+tok+"/download/windows-amd64", "")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Disposition"), "FreeWhatsapp-Setup-"+tok+".exe") {
		t.Fatalf("%d %q", w.Code, w.Header())
	}
	if w := do(t, h, "/i/"+tok+"/download/windows-arm64", ""); w.Code != 404 {
		t.Fatalf("missing release: %d", w.Code)
	}
	if w := do(t, h, "/i/"+tok+"/download/windows-386", ""); w.Code != 404 {
		t.Fatalf("bad arch: %d", w.Code)
	}
}

func TestInstallScript(t *testing.T) {
	h := New(lookup{}, t.TempDir(), "https://gw.example")
	b := do(t, h, "/i/"+tok+"/install.sh", "").Body.String()
	for _, s := range []string{"#!/bin/sh", "uname -m", "BASE='https://gw.example'", "/updates/files/freewhatsapp-agent-", "install '" + tok + "'"} {
		if !strings.Contains(b, s) {
			t.Fatalf("missing %q in:\n%s", s, b)
		}
	}
	g := do(t, New(lookup{store.ErrTokenInvalid}, t.TempDir(), "https://x"), "/i/"+tok+"/install.sh", "").Body.String()
	if !strings.Contains(g, "exit 1") || strings.Contains(g, "curl") {
		t.Fatal(g)
	}
}

func TestPage(t *testing.T) {
	h := New(lookup{}, t.TempDir(), "https://gw.example")
	b := do(t, h, "/i/"+tok, "Mozilla/5.0 (Macintosh; Intel Mac OS X)").Body.String()
	if !strings.Contains(b, "curl -fsSL https://gw.example/i/"+tok+"/install.sh | sh") || !strings.Contains(b, "download/windows-amd64") {
		t.Fatal(b)
	}
}

func TestUpdates(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(dir, "secret"), []byte("s"), 0o644)
	h := New(lookup{}, filepath.Join(dir, "rel"), "https://x")
	os.MkdirAll(filepath.Join(dir, "rel"), 0o755)
	os.WriteFile(filepath.Join(dir, "rel", "manifest.json"), []byte("{}"), 0o644)
	if w := do(t, h, "/updates/manifest.json", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	for _, p := range []string{"/updates/files/..%2Fsecret", "/updates/files/.hidden", "/updates/files/nope"} {
		if w := do(t, h, p, ""); w.Code != 404 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
}
