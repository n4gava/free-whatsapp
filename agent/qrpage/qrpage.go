// Package qrpage serves pairing QR codes on a loopback-only page behind a secret path prefix.
package qrpage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"

	qrcode "github.com/skip2/go-qrcode"

	"freewhatsapp/agent/wa"
	"freewhatsapp/protocol"
)

var _ wa.QRSink = (*Page)(nil)

type conn struct{ status, code string }

type Page struct {
	open   func(string) error
	srv    *http.Server
	prefix string
	url    string

	mu    sync.Mutex
	conns map[string]*conn
}

func Start(open func(url string) error) (*Page, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		ln.Close()
		return nil, err
	}
	p := &Page{open: open, conns: map[string]*conn{}, prefix: "/" + hex.EncodeToString(b) + "/"}
	p.url = "http://" + ln.Addr().String() + p.prefix
	mux := http.NewServeMux()
	mux.HandleFunc(p.prefix+"{$}", p.index)
	mux.HandleFunc(p.prefix+"state.json", p.state)
	mux.HandleFunc(p.prefix+"qr/{name}", p.qr)
	p.srv = &http.Server{Handler: mux}
	go p.srv.Serve(ln)
	return p, nil
}

func (p *Page) URL() string { return p.url }

func (p *Page) Close() { p.srv.Shutdown(context.Background()) }

// ShowQR opens the browser once per pending-QR episode.
func (p *Page) ShowQR(connectionID, code string) {
	p.mu.Lock()
	c := p.conns[connectionID]
	if c == nil {
		c = &conn{}
		p.conns[connectionID] = c
	}
	first := c.status != protocol.StatusWaitingQR
	c.status, c.code = protocol.StatusWaitingQR, code
	p.mu.Unlock()
	if first && p.open != nil {
		p.open(p.url)
	}
}

func (p *Page) SetStatus(connectionID, status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.conns[connectionID]
	if c == nil {
		c = &conn{}
		p.conns[connectionID] = c
	}
	c.status = status
	if status != protocol.StatusWaitingQR {
		c.code = ""
	}
}

func (p *Page) state(w http.ResponseWriter, _ *http.Request) {
	type row struct {
		ConnectionID string `json:"connection_id"`
		Status       string `json:"status"`
	}
	p.mu.Lock()
	rows := make([]row, 0, len(p.conns))
	for id, c := range p.conns {
		rows = append(rows, row{id, c.status})
	}
	p.mu.Unlock()
	sort.Slice(rows, func(i, j int) bool { return rows[i].ConnectionID < rows[j].ConnectionID })
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(rows)
}

func (p *Page) qr(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutSuffix(r.PathValue("name"), ".png")
	p.mu.Lock()
	c := p.conns[id]
	code := ""
	if c != nil && c.status == protocol.StatusWaitingQR {
		code = c.code
	}
	p.mu.Unlock()
	if !ok || code == "" {
		http.NotFound(w, r)
		return
	}
	png, err := qrcode.Encode(code, qrcode.Medium, 320)
	if err != nil {
		http.Error(w, "qr", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(png)
}

func (p *Page) index(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(pageHTML))
}

const pageHTML = `<!doctype html><html lang="pt-BR"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>FreeWhatsapp - Conectar</title>
<style>body{font-family:system-ui,sans-serif;max-width:480px;margin:2em auto;text-align:center}img{width:300px;height:300px}</style></head>
<body><h1>Conectar WhatsApp</h1><p>No celular: WhatsApp &gt; Aparelhos conectados &gt; Conectar um aparelho.</p><div id="c"></div>
<script>
var L={waiting_qr:"Aguardando leitura do QR",connected:"Conectado",offline:"Sem conexão",logged_out:"Sessão encerrada",number_mismatch:"Número diferente do esperado",revoked:"Revogado",pending_install:"Aguardando instalação"};
function tick(){fetch("state.json",{cache:"no-store"}).then(function(r){return r.json()}).then(function(s){
var d=document.getElementById("c");d.textContent="";
if(s.length&&s.every(function(x){return x.status==="connected"})){d.textContent="Conectado! Pode fechar esta página.";return}
s.forEach(function(x){var e=document.createElement("div");var t=document.createElement("p");
t.textContent=x.connection_id+": "+(L[x.status]||x.status);e.appendChild(t);
if(x.status==="waiting_qr"){var i=document.createElement("img");i.alt="QR code";i.src="qr/"+encodeURIComponent(x.connection_id)+".png?t="+Date.now();e.appendChild(i)}
d.appendChild(e)})}).catch(function(){})}
tick();setInterval(tick,2000);
</script></body></html>`

func OpenBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}
