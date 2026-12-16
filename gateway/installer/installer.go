// Package installer serves the gateway installer page, install.sh, the Windows
// download and the static /updates/* files used by agent auto-update.
package installer

import (
	"context"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	text "text/template"

	"freewhatsapp/gateway/store"
)

type TokenLookup interface {
	ConnectionByToken(ctx context.Context, token string) (store.Connection, error)
}

var (
	tokenRe = regexp.MustCompile(`^[a-z2-7]{32}$`)
	// must not start with "." so ".." and dotfiles never resolve
	nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	archRe = regexp.MustCompile(`^windows-(amd64|arm64)$`)
)

type handler struct {
	st          TokenLookup
	dir, pubURL string
}

func New(st TokenLookup, releasesDir, publicURL string) http.Handler {
	h := &handler{st, releasesDir, strings.TrimRight(publicURL, "/")}
	m := http.NewServeMux()
	m.HandleFunc("GET /i/{token}", h.page)
	m.HandleFunc("GET /i/{token}/install.sh", h.script)
	m.HandleFunc("GET /i/{token}/download/{target}", h.windows)
	m.HandleFunc("GET /updates/manifest.json", func(w http.ResponseWriter, r *http.Request) { h.serve(w, r, "manifest.json") })
	m.HandleFunc("GET /updates/files/{name}", func(w http.ResponseWriter, r *http.Request) { h.serve(w, r, r.PathValue("name")) })
	return m
}

// valid reports whether the path token is well-formed and still redeemable.
func (h *handler) valid(r *http.Request) (string, bool) {
	tok := r.PathValue("token")
	if !tokenRe.MatchString(tok) {
		return "", false
	}
	if _, err := h.st.ConnectionByToken(r.Context(), tok); err != nil {
		return "", false // ErrTokenInvalid and lookup failures both fail closed
	}
	return tok, true
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request, name string) {
	p := filepath.Join(h.dir, name)
	if fi, err := os.Stat(p); !nameRe.MatchString(name) || err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, p)
}

func (h *handler) windows(w http.ResponseWriter, r *http.Request) {
	tok, ok := h.valid(r)
	if !ok {
		h.gone(w)
		return
	}
	t := r.PathValue("target")
	if !archRe.MatchString(t) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="FreeWhatsapp-Setup-`+tok+`.exe"`)
	h.serve(w, r, "freewhatsapp-agent-"+t+".exe")
}

func (h *handler) gone(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusGone)
	w.Write([]byte(`<!doctype html><meta charset="utf-8"><title>Link expirado</title><p>Link expirado ou já usado — peça um novo ao seu fornecedor.</p>`))
}

const scriptTmpl = `#!/bin/sh
set -eu
BASE='{{.URL}}'
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) echo "Sistema operacional nao suportado: $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "Arquitetura nao suportada: $(uname -m)" >&2; exit 1 ;;
esac
bin="$(mktemp)"
trap 'rm -f "$bin"' EXIT
curl -fsSL "$BASE/updates/files/freewhatsapp-agent-$os-$arch" -o "$bin"
chmod +x "$bin"
"$bin" install '{{.Token}}'
`

// text/template: shell, not HTML; values are regex-validated / operator-set.
var script = text.Must(text.New("s").Parse(scriptTmpl))

func (h *handler) script(w http.ResponseWriter, r *http.Request) {
	tok, ok := h.valid(r)
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	if !ok {
		w.WriteHeader(http.StatusGone)
		w.Write([]byte("#!/bin/sh\necho 'Link expirado ou já usado — peça um novo ao seu fornecedor' >&2\nexit 1\n"))
		return
	}
	script.Execute(w, map[string]string{"URL": h.pubURL, "Token": tok})
}

var page = template.Must(template.New("p").Parse(`<!doctype html><html lang="pt-BR"><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>Instalar FreeWhatsapp</title>
<style>body{font:16px system-ui;max-width:42rem;margin:2rem auto;padding:0 1rem}section{border:1px solid #ccc;border-radius:8px;padding:1rem;margin:1rem 0}.me{border-color:#25d366;border-width:2px}code{display:block;background:#f4f4f4;padding:.5rem;overflow-x:auto;user-select:all}</style>
<h1>Instalar FreeWhatsapp</h1>
<section{{if eq .Me "windows"}} class="me"{{end}}><h2>Windows</h2>
<p><a href="{{.Base}}/download/windows-amd64">Baixar para Windows (64 bits)</a> · <a href="{{.Base}}/download/windows-arm64">ARM64</a></p></section>
<section{{if eq .Me "mac"}} class="me"{{end}}><h2>macOS</h2><p>Cole no Terminal:</p><code>{{.Cmd}}</code><button type="button" onclick="navigator.clipboard.writeText(this.previousElementSibling.textContent)">Copiar</button></section>
<section{{if eq .Me "linux"}} class="me"{{end}}><h2>Linux</h2><p>Cole no terminal:</p><code>{{.Cmd}}</code><button type="button" onclick="navigator.clipboard.writeText(this.previousElementSibling.textContent)">Copiar</button></section>
</html>`))

func (h *handler) page(w http.ResponseWriter, r *http.Request) {
	tok, ok := h.valid(r)
	if !ok {
		h.gone(w)
		return
	}
	ua := r.UserAgent()
	me := ""
	switch {
	case strings.Contains(ua, "Windows"):
		me = "windows"
	case strings.Contains(ua, "Mac OS X"), strings.Contains(ua, "Macintosh"):
		me = "mac"
	case strings.Contains(ua, "Linux"):
		me = "linux"
	}
	base := h.pubURL + "/i/" + tok
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page.Execute(w, map[string]string{"Me": me, "Base": base, "Cmd": "curl -fsSL " + base + "/install.sh | sh"})
}
