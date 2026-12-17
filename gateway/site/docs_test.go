package site

import (
	"html"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"meuzap/gateway/webhook"
)

func docsBody(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	Mount(mux)
	w := get(mux, "/docs")
	if w.Code != 200 {
		t.Fatal("/docs:", w.Code)
	}
	return w.Body.String()
}

// Toda rota registrada na API aparece na doc como "MÉTODO /caminho".
func TestDocsCoverEveryAPIRoute(t *testing.T) {
	src, err := os.ReadFile("../api/api.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`HandleFunc\("([A-Z]+ /v1/[^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(routes) < 7 {
		t.Fatal("route scan broke:", routes)
	}
	body := docsBody(t)
	for _, m := range routes {
		if !strings.Contains(body, m[1]) {
			t.Error("missing in /docs:", m[1])
		}
	}
	for _, s := range []string{webhook.SignatureHeader, "message.received", "message.sent", "message.history", "message.status",
		"connection.status", "pending_install", "waiting_qr", "connected", "offline", "logged_out", "number_mismatch", "revoked"} {
		if !strings.Contains(body, s) {
			t.Error("missing in /docs:", s)
		}
	}
}

// A página mostra os trechos exatamente como estão nos arquivos testados abaixo.
func TestDocsShowSnippets(t *testing.T) {
	body := docsBody(t)
	for _, f := range []string{"snippets/verify.py", "snippets/verify.js"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(html.UnescapeString(body), string(b)) { // what the browser shows
			t.Error("snippet not shown verbatim:", f)
		}
	}
}

// Os trechos publicados verificam de verdade contra o que o gateway assina.
func TestVerifySnippets(t *testing.T) {
	body := `{"id":"e1","event":"message.received"}`
	good := webhook.Sign("segredo", []byte(body))
	cases := []struct {
		secret, body, header string
		want                 bool
	}{
		{"segredo", body, good, true},
		{"segredo", body + " ", good, false},
		{"outro", body, good, false},
		{"segredo", body, "", false},
		{"segredo", body, "sha256=00", false},
		{"segredo", body, strings.TrimPrefix(good, "sha256="), false},
	}
	dir, _ := filepath.Abs("snippets")
	drivers := map[string][]string{
		"python3": {"-I", "-c", `import os, sys; sys.path.insert(0, sys.argv[1]); from verify import verify
print("true" if verify(os.environ["S"], os.environ["B"].encode(), os.environ.get("H") or None) else "false")`, dir},
		"node": {"-e", `const v = require(process.argv[1]); console.log(v(process.env.S, Buffer.from(process.env.B), process.env.H || undefined) ? "true" : "false")`, filepath.Join(dir, "verify.js")},
	}
	for bin, args := range drivers {
		t.Run(bin, func(t *testing.T) {
			if _, err := exec.LookPath(bin); err != nil {
				t.Skip(bin, "not installed")
			}
			for i, c := range cases {
				cmd := exec.Command(bin, args...)
				cmd.Env = append(os.Environ(), "S="+c.secret, "B="+c.body, "H="+c.header, "PYTHONDONTWRITEBYTECODE=1")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s case %d: %v\n%s", bin, i, err, out)
				}
				if got := strings.TrimSpace(string(out)) == "true"; got != c.want {
					t.Errorf("%s case %d: got %v want %v (%s)", bin, i, got, c.want, out)
				}
			}
		})
	}
}

// Afirmações que a revisão final achou erradas ou faltando na doc (cada uma confere com o código citado).
func TestDocsMatchCode(t *testing.T) {
	body := html.UnescapeString(docsBody(t))
	for _, s := range []string{
		`{"exists":false}`,                 // check-number devolve 200 exists:false, não 422 (agent/wa/session.go CheckNumber)
		"422 só acontece no envio",         // idem
		"sem media",                        // histórico não sobe mídia (session.go emitMessage)
		"Reinicie o computador do cliente", // number_mismatch não mostra QR novo até reiniciar (watchQR)
		`"lid"`,                            // Contact.phone é omitempty; pode vir só lid
		"1 dia depois que a mensagem chegou ao gateway", // PresignGet na hora do evento, reenvios por ~24 h
		"não reenvie",             // 504: o agente continua e a mensagem pode ter saído
		"Rotacionar chave de API", // o painel só mostra a chave ao gerar uma nova
	} {
		if !strings.Contains(body, s) {
			t.Error("missing in /docs:", s)
		}
	}
}
