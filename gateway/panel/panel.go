// Package panel is the server-rendered admin panel.
package panel

import (
	"embed"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"freewhatsapp/gateway/conns"
	"freewhatsapp/gateway/store"
)

//go:embed templates/*.html
var tplFS embed.FS

const sessionTTL = 12 * time.Hour

type panel struct {
	st     *store.Store
	svc    *conns.Service
	host   string
	secure bool
	tpl    map[string]*template.Template
}

type connRow struct {
	store.Connection
	OS, Version string
	LastSeen    string
}

func New(st *store.Store, svc *conns.Service, sessionSecret []byte, publicURL string) http.Handler {
	if len(sessionSecret) < 32 {
		panic("panel: session secret must be at least 32 bytes")
	}
	sessionKey = sessionSecret
	u, _ := url.Parse(publicURL)
	p := &panel{st: st, svc: svc, host: u.Host, secure: u.Scheme == "https", tpl: map[string]*template.Template{}}
	for _, n := range []string{"login", "connections", "connection", "account", "admin"} {
		p.tpl[n] = template.Must(template.ParseFS(tplFS, "templates/layout.html", "templates/"+n+".html"))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", p.loginPage)
	mux.HandleFunc("POST /login", p.login)
	mux.HandleFunc("POST /logout", p.auth(p.logout))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/connections", 303) })
	mux.HandleFunc("GET /connections", p.auth(p.list))
	mux.HandleFunc("POST /connections", p.auth(p.create))
	mux.HandleFunc("GET /connections/{id}", p.auth(p.detail))
	mux.HandleFunc("POST /connections/{id}/installer", p.auth(p.installer))
	mux.HandleFunc("POST /connections/{id}/revoke", p.auth(p.revoke))
	mux.HandleFunc("GET /account", p.auth(p.account))
	mux.HandleFunc("POST /account", p.auth(p.accountPost))
	mux.HandleFunc("GET /admin/accounts", p.auth(p.admin))
	mux.HandleFunc("POST /admin/accounts", p.auth(p.adminPost))
	return p.csrf(mux)
}

// csrf requires Origin (or Referer) to match the public host on every POST.
func (p *panel) csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			src := r.Header.Get("Origin")
			if src == "" {
				src = r.Header.Get("Referer")
			}
			u, err := url.Parse(src)
			if src == "" || err != nil || u.Host != p.host {
				http.Error(w, "forbidden", 403)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type userHandler func(w http.ResponseWriter, r *http.Request, u store.User)

func (p *panel) auth(h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("fw_session")
		if err == nil {
			if id, ok := verifySession(c.Value); ok {
				if u, err := p.st.GetUser(r.Context(), id); err == nil {
					h(w, r, u)
					return
				}
			}
		}
		http.Redirect(w, r, "/login", 303)
	}
}

func (p *panel) render(w http.ResponseWriter, name string, u *store.User, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["User"] = u
	var sb strings.Builder
	if err := p.tpl[name].ExecuteTemplate(&sb, "layout", data); err != nil {
		log.Printf("panel: render %s: %v", name, err)
		http.Error(w, "internal error", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(sb.String()))
}

func (p *panel) setCookie(w http.ResponseWriter, v string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{Name: "fw_session", Value: v, Path: "/", Expires: exp,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: p.secure})
}

func (p *panel) loginPage(w http.ResponseWriter, r *http.Request) { p.render(w, "login", nil, nil) }

func (p *panel) login(w http.ResponseWriter, r *http.Request) {
	u, err := p.st.Authenticate(r.Context(), r.FormValue("email"), r.FormValue("password"))
	if err != nil {
		w.WriteHeader(401)
		p.render(w, "login", nil, map[string]any{"Error": "E-mail ou senha incorretos."})
		return
	}
	exp := time.Now().Add(sessionTTL)
	p.setCookie(w, signSession(u.ID, exp), exp)
	http.Redirect(w, r, "/connections", 303)
}

func (p *panel) logout(w http.ResponseWriter, r *http.Request, _ store.User) {
	p.setCookie(w, "", time.Unix(0, 0))
	http.Redirect(w, r, "/login", 303)
}

func (p *panel) rows(r *http.Request, cs []store.Connection) []connRow {
	out := make([]connRow, 0, len(cs))
	for _, c := range cs {
		row := connRow{Connection: c}
		if c.DeviceID != "" {
			if d, err := p.st.GetDevice(r.Context(), c.DeviceID); err == nil {
				row.OS, row.Version = d.OS, d.AgentVersion
				if !d.LastSeen.IsZero() {
					row.LastSeen = d.LastSeen.Local().Format("02/01/2006 15:04")
				}
			}
		}
		out = append(out, row)
	}
	return out
}

func (p *panel) showList(w http.ResponseWriter, r *http.Request, u store.User, extra map[string]any) {
	cs, err := p.st.ListConnections(r.Context(), u.AccountID)
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	extra["Conns"] = p.rows(r, cs)
	p.render(w, "connections", &u, extra)
}

func (p *panel) list(w http.ResponseWriter, r *http.Request, u store.User) {
	p.showList(w, r, u, map[string]any{})
}

func (p *panel) create(w http.ResponseWriter, r *http.Request, u store.User) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		w.WriteHeader(400)
		p.showList(w, r, u, map[string]any{"Error": "Informe um nome."})
		return
	}
	c, link, err := p.svc.Create(r.Context(), u.AccountID, name)
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	p.redirectWithInstaller(w, r, c.ID, link)
}

func (p *panel) conn(w http.ResponseWriter, r *http.Request, u store.User) (store.Connection, bool) {
	c, err := p.st.GetConnection(r.Context(), u.AccountID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return c, false
	}
	if err != nil {
		http.Error(w, "internal error", 500)
		return c, false
	}
	return c, true
}

func (p *panel) showConn(w http.ResponseWriter, r *http.Request, u store.User, c store.Connection, extra map[string]any) {
	extra["C"] = p.rows(r, []store.Connection{c})[0]
	p.render(w, "connection", &u, extra)
}

func (p *panel) detail(w http.ResponseWriter, r *http.Request, u store.User) {
	c, ok := p.conn(w, r, u)
	if !ok {
		return
	}
	extra := map[string]any{}
	if f, err := r.Cookie("fw_installer"); err == nil {
		extra["Installer"] = f.Value
		p.installerCookie(w, c.ID, "", -1)
	}
	p.showConn(w, r, u, c, extra)
}

func (p *panel) installer(w http.ResponseWriter, r *http.Request, u store.User) {
	c, ok := p.conn(w, r, u)
	if !ok {
		return
	}
	link, err := p.svc.Reissue(r.Context(), u.AccountID, c.ID)
	if errors.Is(err, store.ErrNotFound) { // revoked
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	p.redirectWithInstaller(w, r, c.ID, link)
}

// redirectWithInstaller sends the browser to the connection page (so a reload never
// re-posts and reissues) and hands the one-time link over in a cookie the page clears.
func (p *panel) redirectWithInstaller(w http.ResponseWriter, r *http.Request, connID, link string) {
	p.installerCookie(w, connID, link, 60)
	http.Redirect(w, r, "/connections/"+connID, 303)
}

func (p *panel) installerCookie(w http.ResponseWriter, connID, link string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: "fw_installer", Value: link, Path: "/connections/" + connID, MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: p.secure})
}

func (p *panel) revoke(w http.ResponseWriter, r *http.Request, u store.User) {
	c, ok := p.conn(w, r, u)
	if !ok {
		return
	}
	if err := p.svc.Revoke(r.Context(), u.AccountID, c.ID); err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	http.Redirect(w, r, "/connections/"+c.ID, 303)
}

func (p *panel) showAccount(w http.ResponseWriter, r *http.Request, u store.User, extra map[string]any) {
	a, err := p.st.GetAccount(r.Context(), u.AccountID)
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	extra["Account"] = a
	p.render(w, "account", &u, extra)
}

func (p *panel) account(w http.ResponseWriter, r *http.Request, u store.User) {
	p.showAccount(w, r, u, map[string]any{})
}

func (p *panel) accountPost(w http.ResponseWriter, r *http.Request, u store.User) {
	extra := map[string]any{}
	var err error
	switch r.FormValue("action") {
	case "webhook":
		wu := strings.TrimSpace(r.FormValue("webhook_url"))
		if pu, perr := url.Parse(wu); wu != "" && (perr != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "") {
			w.WriteHeader(400)
			extra["Error"] = "URL inválida."
		} else if err = p.st.UpdateWebhookURL(r.Context(), u.AccountID, wu); err == nil {
			extra["Notice"] = "URL salva."
		}
	case "rotate_key":
		var v string
		if v, err = p.st.RotateAPIKey(r.Context(), u.AccountID); err == nil {
			extra["NewKey"] = v
		}
	case "rotate_secret":
		var v string
		if v, err = p.st.RotateWebhookSecret(r.Context(), u.AccountID); err == nil {
			extra["NewSecret"] = v
		}
	default:
		http.Error(w, "bad request", 400)
		return
	}
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	p.showAccount(w, r, u, extra)
}

func (p *panel) showAdmin(w http.ResponseWriter, r *http.Request, u store.User, extra map[string]any) {
	if !u.Superadmin {
		http.Error(w, "forbidden", 403)
		return
	}
	as, err := p.st.ListAccounts(r.Context())
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	extra["Accounts"] = as
	p.render(w, "admin", &u, extra)
}

func (p *panel) admin(w http.ResponseWriter, r *http.Request, u store.User) {
	p.showAdmin(w, r, u, map[string]any{})
}

func (p *panel) adminPost(w http.ResponseWriter, r *http.Request, u store.User) {
	if !u.Superadmin {
		http.Error(w, "forbidden", 403)
		return
	}
	name, email, pw := strings.TrimSpace(r.FormValue("name")), strings.TrimSpace(r.FormValue("email")), r.FormValue("password")
	if name == "" || email == "" || pw == "" {
		w.WriteHeader(400)
		p.showAdmin(w, r, u, map[string]any{"Error": "Preencha nome, e-mail e senha."})
		return
	}
	a, _, err := p.st.CreateAccount(r.Context(), name, "")
	if err == nil {
		_, err = p.st.CreateUser(r.Context(), a.ID, email, pw, false)
	}
	if errors.Is(err, store.ErrEmailTaken) {
		w.WriteHeader(409)
		p.showAdmin(w, r, u, map[string]any{"Error": "E-mail já cadastrado."})
		return
	}
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	p.showAdmin(w, r, u, map[string]any{"Notice": "Conta criada."})
}
