package site

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(h http.Handler, p string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
	return w
}

func TestLandingAndPanelCoexist(t *testing.T) {
	mux := http.NewServeMux()
	Mount(mux)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(299) })) // painel
	w := get(mux, "/")
	body := w.Body.String()
	for _, s := range []string{"MeuZap", `href="/docs"`, `href="/login"`, "não oficial"} {
		if w.Code != 200 || !strings.Contains(body, s) {
			t.Fatal(w.Code, s, body)
		}
	}
	if get(mux, "/connections").Code != 299 || get(mux, "/login").Code != 299 {
		t.Fatal("panel routes captured by site")
	}
}
