// Package site serves the public pages: the landing at / and the developer docs at /docs.
package site

import (
	"bytes"
	"embed"
	"html/template"
	"log"
	"net/http"
)

//go:embed templates/*.html
var tplFS embed.FS

// The signature snippets are shown on /docs and executed by docs_test.go.
//
//go:embed snippets/verify.py
var verifyPy string

//go:embed snippets/verify.js
var verifyJS string

// Mount registers the public pages; mount it before the panel, which takes "/".
func Mount(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", page("landing", nil))
	mux.HandleFunc("GET /docs", page("docs", map[string]string{"VerifyPy": verifyPy, "VerifyJS": verifyJS}))
}

// page renders a template once per request into a buffer, so a template error never sends half a page.
func page(name string, data any) http.HandlerFunc {
	t := template.Must(template.ParseFS(tplFS, "templates/layout.html", "templates/"+name+".html"))
	return func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		if err := t.ExecuteTemplate(&b, "layout", data); err != nil {
			log.Printf("site: render %s: %v", name, err)
			http.Error(w, "internal error", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(b.Bytes())
	}
}
