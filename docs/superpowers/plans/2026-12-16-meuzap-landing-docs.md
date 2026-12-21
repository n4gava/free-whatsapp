# MeuZap: troca de nome, landing e docs — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Renomear o projeto para MeuZap e servir pelo gateway uma landing pública em `/` e a documentação para o desenvolvedor do CRM em `/docs`.

**Architecture:** Novo pacote `gateway/site` com templates HTML embutidos (`embed`), igual ao `gateway/panel`, montado no mux do `gateway/cmd/gateway/main.go`. Os trechos de verificação de assinatura (Python e Node) ficam em arquivos próprios embutidos na página e são executados nos testes contra `webhook.Sign`.

**Tech Stack:** Go 1.26, `net/http`, `html/template`, `embed`. Nenhuma dependência nova.

**Spec:** `docs/superpowers/specs/2026-12-16-meuzap-landing-docs-design.md`

## Global Constraints

- Nome do produto: **MeuZap**. Cabeçalho do webhook: `X-MeuZap-Signature`. Instalador: `MeuZap-Setup-<token>.exe`.
- Binário: `meuzap-agent` (assets `meuzap-agent-<os>-<arch>[.exe]`). Serviço: `com.meuzap.agent`, `meuzap-agent.service`, tarefa `MeuZap Agent`.
- Pasta de instalação: Windows `%LOCALAPPDATA%\MeuZap`, macOS `~/Library/Application Support/MeuZap`, Linux `$XDG_DATA_HOME/meuzap` ou `~/.local/share/meuzap`.
- Variáveis do agente: `MEUZAP_ROOT`, `MEUZAP_NO_SERVICE`. Módulo Go: `meuzap`. Bucket padrão: `meuzap`. Projeto do compose: `meuzap`.
- Não mexer em `docs/superpowers/` (registro histórico) nem renomear a pasta do repositório.
- Páginas em pt-BR, mesmo visual simples do painel (CSS inline curto, sem framework, sem JS obrigatório), públicas (sem login).
- Exemplos de chamadas em `curl`; verificação de assinatura em Python e Node.
- Nada de dados pessoais reais nos exemplos: números fictícios `5511900000001` (conectado) e `5511900000002` (contato).

## Review Focus

- Desenvolvedor copia o trecho de verificação de assinatura e ele aceita uma assinatura errada ou recusa uma certa → Task 3 executa os dois trechos contra `webhook.Sign` (válida, corpo alterado, segredo errado, cabeçalho ausente).
- Rota nova na API sem doc → Task 3 compara as rotas registradas em `gateway/api/api.go` com o HTML de `/docs`.
- `/` deixa de abrir a landing porque o painel (montado em `/`) captura a rota, ou `/connections` para de funcionar → Task 2 testa `site.Mount` e um handler de painel no mesmo mux.
- Sobra "freewhatsapp" visível (cabeçalho, título, nome do dispositivo no celular) → Task 1 termina com `grep` que precisa voltar vazio.
- Containers antigos `freewhatsapp-*` seguram as portas 55432/56379/59000 e `make up` falha depois da troca do projeto do compose → Task 1 derruba o projeto antigo antes de subir.

---

### Task 1: Trocar o nome para MeuZap

**Files:**
- Modify: `go.mod` (module `meuzap`) e todos os imports `"freewhatsapp/...` → `"meuzap/...`
- Modify: `agent/paths/paths.go`, `agent/service/service.go`, `agent/cmd/agent/main.go`, `agent/qrpage/qrpage.go`, `agent/wa/session.go` (`SetOSInfo("MeuZap", …)`: nome que aparece em Dispositivos conectados no celular)
- Modify: `gateway/webhook/webhook.go`, `gateway/installer/installer.go`, `gateway/config.go`, `gateway/panel/templates/layout.html`, `tools/release/main.go` (nome dos assets e `-X meuzap/agent/update...`)
- Modify: `docker-compose.yml` (`name: meuzap`), `docs/e2e-fase1.md`
- Test: `agent/paths/paths_test.go`, `gateway/installer/installer_test.go`, `tools/release/main_test.go`, `gateway/config_test.go`

**Interfaces:**
- Produces: módulo `meuzap`; `webhook.SignatureHeader == "X-MeuZap-Signature"`; asset `meuzap-agent-<os>-<arch>`.

- [ ] **Step 1: Atualizar os testes para os nomes novos**

Nos quatro arquivos de teste acima, trocar as expectativas: `FreeWhatsapp-Setup-` → `MeuZap-Setup-`, `freewhatsapp-agent` → `meuzap-agent`, bucket `"freewhatsapp"` → `"meuzap"`.

- [ ] **Step 2: Rodar e ver falhar**

Run: `go test ./agent/paths ./gateway/installer ./tools/release ./gateway/ 2>&1 | tail -20`
Expected: FAIL nas comparações de nome.

- [ ] **Step 3: Trocar o nome no código**

`go mod edit -module meuzap` e trocar os imports (ex.: `grep -rl '"freewhatsapp/' --include=*.go . | xargs sed -i '' 's#"freewhatsapp/#"meuzap/#g'`), depois cada string visível listada em Files para os valores de Global Constraints. O regex do token em `paths.go` passa a `^MeuZap-Setup-([a-z2-7]{32})(?: \(\d+\))?(?:\.exe)?$`. Textos ao usuário ("FreeWhatsapp instalado…", títulos) viram "MeuZap".

- [ ] **Step 4: Verificar que não sobrou nada**

Run: `grep -rIn -i freewhatsapp --exclude-dir=.superpowers --exclude-dir=dist --exclude-dir=keys --exclude-dir=superpowers --exclude-dir=.git . ; gofmt -l . ; go vet ./...`
Expected: nenhuma linha de saída.

- [ ] **Step 5: Trocar o projeto do compose e rodar a suíte**

Run: `docker compose -p freewhatsapp down && make up && make test && rm -f dist/freewhatsapp-agent-* && go run ./tools/release build -version v0.1.0 -gateway http://localhost:8080 -key keys/update.key -out dist`
Expected: containers `meuzap-*` de pé; todos os pacotes `ok`; `dist/` só com `meuzap-agent-*` e `manifest.json`. (Os dados locais antigos ficam no volume do projeto `freewhatsapp`, que não é apagado; a conta de teste precisa ser recriada.)

- [ ] **Step 6: Commit**

```bash
git add -A ':!dist' ':!keys'
git commit -m "chore: rename FreeWhatsapp to MeuZap"
```

---

### Task 2: Landing em `/`

**Files:**
- Create: `gateway/site/site.go`, `gateway/site/templates/layout.html`, `gateway/site/templates/landing.html`
- Modify: `gateway/panel/panel.go` (remover a rota `GET /{$}` que redireciona para `/connections`)
- Modify: `gateway/cmd/gateway/main.go` (montar o site antes do painel)
- Test: `gateway/site/site_test.go`

**Interfaces:**
- Produces: `func Mount(mux *http.ServeMux)` em `gateway/site`, que registra `GET /{$}` (landing) e, na Task 3, `GET /docs`. Templates parseados uma vez com `template.Must`, como no painel.

- [ ] **Step 1: Escrever o teste**

```go
func TestLandingAndPanelCoexist(t *testing.T) {
	mux := http.NewServeMux()
	Mount(mux)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(299) })) // painel
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		return w
	}
	w := get("/")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "MeuZap") || !strings.Contains(body, `href="/docs"`) || !strings.Contains(body, `href="/login"`) || !strings.Contains(body, "não oficial") {
		t.Fatal(w.Code, body)
	}
	if get("/connections").Code != 299 || get("/login").Code != 299 {
		t.Fatal("panel routes captured by site")
	}
}
```

- [ ] **Step 2: Rodar e ver falhar**

Run: `go test ./gateway/site/`
Expected: FAIL (pacote/`Mount` não existe).

- [ ] **Step 3: Implementar `Mount` e a landing**

Landing, nesta ordem: título "MeuZap" + frase "O WhatsApp do seu cliente dentro do seu CRM, por API e webhooks."; "Como funciona" em 3 passos (1. você cria a conexão e manda o link de instalação ao cliente; 2. o cliente instala o agente no computador dele e lê o QR Code com o celular; 3. as mensagens chegam no seu sistema por webhook e saem pela API); bloco de aviso: "Integração não oficial: o MeuZap usa o protocolo do WhatsApp Web, sem a API oficial da Meta. O número pode ser banido pelo WhatsApp, e o computador do cliente precisa ficar ligado para as mensagens fluírem."; botões `<a href="/docs">Ler a documentação</a>` e `<a href="/login">Entrar no painel</a>`. Em `main.go`, `site.Mount(mux)` antes de `mux.Handle("/", panel.New(...))`; em `panel.go`, apagar a linha `GET /{$}`.

- [ ] **Step 4: Rodar e ver passar**

Run: `go test ./gateway/site/ ./gateway/panel/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add gateway/site gateway/panel/panel.go gateway/cmd/gateway/main.go
git commit -m "feat(site): public landing page at /"
```

---

### Task 3: Documentação em `/docs`

**Files:**
- Create: `gateway/site/templates/docs.html`, `gateway/site/snippets/verify.py`, `gateway/site/snippets/verify.js`
- Modify: `gateway/site/site.go` (rota `GET /docs`, embutir `snippets/*`, passá-los ao template como texto)
- Test: `gateway/site/docs_test.go`

**Interfaces:**
- Consumes: `Mount` (Task 2); `webhook.Sign(secret string, body []byte) string` e `webhook.SignatureHeader`.
- Produces: `verify.py` define `def verify(secret: str, body: bytes, header: str | None) -> bool`; `verify.js` exporta `module.exports = function verify(secret, body /* Buffer */, header) /* -> boolean */`. Ambos comparam em tempo constante (`hmac.compare_digest` / `crypto.timingSafeEqual` com checagem de tamanho antes) e calculam sobre o **corpo cru**, nunca sobre JSON re-serializado.

- [ ] **Step 1: Escrever os testes**

```go
// Toda rota registrada na API aparece na doc como "MÉTODO /caminho".
func TestDocsCoverEveryAPIRoute(t *testing.T) {
	src, _ := os.ReadFile("../api/api.go")
	routes := regexp.MustCompile(`HandleFunc\("([A-Z]+ /v1/[^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(routes) < 7 { t.Fatal("route scan broke", routes) }
	body := getDocs(t) // GET /docs via Mount, exige 200
	for _, m := range routes {
		if !strings.Contains(body, m[1]) { t.Error("missing in /docs:", m[1]) }
	}
	for _, s := range []string{"X-MeuZap-Signature", "message.received", "message.sent", "message.history", "message.status", "connection.status", "pending_install", "waiting_qr", "connected", "offline", "logged_out", "number_mismatch", "revoked"} {
		if !strings.Contains(body, s) { t.Error("missing:", s) }
	}
}

// Os trechos publicados verificam de verdade.
func TestVerifySnippets(t *testing.T) {
	body := []byte(`{"id":"e1","event":"message.received"}`)
	good := webhook.Sign("segredo", body)
	cases := []struct{ secret, body, header string; want bool }{
		{"segredo", string(body), good, true},
		{"segredo", string(body) + " ", good, false},
		{"outro", string(body), good, false},
		{"segredo", string(body), "", false},
		{"segredo", string(body), "sha256=00", false},
	}
	// para cada linguagem disponível (python3, node; t.Skip se faltar o binário),
	// grava o snippet num t.TempDir() e roda um driver que lê secret/body/header de
	// variáveis de ambiente e imprime true/false; compara com want.
}
```

E: a página `/docs` contém o texto dos dois snippets exatamente como estão nos arquivos.

- [ ] **Step 2: Rodar e ver falhar**

Run: `go test ./gateway/site/ -run 'Docs|Verify' -v`
Expected: FAIL (`/docs` 404, snippets inexistentes).

- [ ] **Step 3: Escrever os snippets e a página**

Página com índice lateral (âncoras) e estas seções, com os fatos abaixo. Prosa curta; cada rota com exemplo `curl`, corpo de resposta e erros.

1. **Como funciona** — diagrama em texto: `CRM ⇄ (API /v1 e webhooks) ⇄ gateway MeuZap ⇄ agente no computador do cliente ⇄ WhatsApp`. O agente é um dispositivo vinculado (como o WhatsApp Web), roda como serviço do usuário em Windows/macOS/Linux e se atualiza sozinho.
2. **Início rápido** — api_key no Painel → Conta; `POST /v1/connections` → mandar `installer_url` ao cliente → aguardar webhook `connection.status` `connected` → `POST /v1/connections/{id}/messages`.
3. **Autenticação** — `Authorization: Bearer <api_key>`. Sem chave ou chave inválida: `401 {"error":{"code":"unauthorized","message":"missing or invalid API key"}}`. Todos os erros têm o formato `{"error":{"code","message"}}`.
4. **Conexões e status** — tabela: `pending_install` (aguardando o cliente instalar; link vale 7 dias e funciona uma vez), `waiting_qr` (agente instalado, esperando ler o QR), `connected`, `offline` (agente sem contato há mais de 2 min: computador desligado ou sem internet; volta sozinho), `logged_out` (o aparelho foi desconectado pelo celular; o agente volta a mostrar QR), `number_mismatch` (leram o QR com um número diferente do que já estava travado na conexão; o pareamento é recusado), `revoked` (definitivo; crie outra conexão).
5. **Referência da API** (base: endereço do gateway):
   - `POST /v1/connections` body `{"name":"Loja Centro"}` → `201 {"id","name","status":"pending_install","installer_url"}`; `400 bad_request` sem `name`.
   - `GET /v1/connections` → `200 [ConnView]`; `GET /v1/connections/{id}` → `200 ConnView` | `404 not_found`. ConnView: `{"id","name","status","jid","device_os","agent_version","last_seen"}` (`last_seen` pode ser `null`).
   - `POST /v1/connections/{id}/installer` → `200 {"installer_url"}`. **Aviso:** se a conexão já está instalada, desconecta o WhatsApp no computador atual e desinstala o agente se for a única conexão dele.
   - `DELETE /v1/connections/{id}` → `204`; desconecta e é definitivo.
   - `POST /v1/connections/{id}/messages` body `{"type":"text","to":"5511900000002","text":"Olá"}` ou `{"type":"image|audio|video|document","to","url","caption?","file_name?","mime_type?"}` (`url` público de onde o agente baixa a mídia, até 100 MB) → `200 {"message_id","jid","timestamp"}`. `to` aceita número com DDI, com ou sem o 9º dígito.
   - `POST /v1/connections/{id}/check-number` body `{"phone":"5511900000002"}` → `200 {"exists":true,"jid":"5511900000002@s.whatsapp.net"}`.
   - Erros das duas últimas: `400 bad_request`, `404 not_found`, `409 connection_offline` (conexão não está `connected`), `422 not_on_whatsapp`, `502 agent_error`, `504 agent_timeout` (30 s).
6. **Webhooks** — URL configurada no Painel → Conta; `POST` JSON; responder `2xx` em até 15 s, senão é reenviado com espera crescente (10 s, 20 s, … até 1 h) por cerca de 24 h. Entrega **pelo menos uma vez**: deduplicar por `id`; a ordem não é garantida, usar `timestamp`. Envelope: `{"id","event","connection_id","seq","timestamp","data"}`. Exemplos:
   ```json
   {"id":"9f1c…","event":"message.received","connection_id":"b4f9f4cf-…","seq":42,"timestamp":"2026-12-16T21:40:00Z",
    "data":{"message_id":"3EB0…","from":{"phone":"5511900000002","push_name":"Maria"},"to":{"phone":"5511900000001"},
            "from_me":false,"message":{"conversation":"oi"}}}
   ```
   Foto: `"message":{"imageMessage":{"mimetype":"image/jpeg","caption":"…"}}` mais `"media":{"object_key","url","mime_type","file_name","size"}` (o `url` expira em 1 dia: baixe e guarde). `quoted_message_id` quando é resposta. `message` é a mensagem do WhatsApp em JSON, com nomes em camelCase (`conversation`, `extendedTextMessage.text`, `imageMessage`, …). `message.sent` = enviada pelo celular ou por outro aparelho do número (mesmo `data`, `from_me:true`); envios feitos pela API **não** geram `message.sent`: o `message_id` vem na resposta da API. `message.history` = histórico dos últimos 30 dias, enviado logo depois de parear (mesmo `data`); podem ser milhares de eventos em poucos minutos. `message.status`: `{"message_ids":["3EB0…"],"status":"delivered|read","chat":{"phone":"5511900000002"}}`. `connection.status`: `{"status":"connected","jid":"5511900000001@s.whatsapp.net"}` (`reason` opcional).
   **Assinatura:** `X-MeuZap-Signature: sha256=<hex>` = HMAC-SHA256 do corpo cru com o `webhook_secret` (Painel → Conta). Mostrar `verify.py` e `verify.js` aqui.
7. **Limites e avisos** — mídia até 100 MB; uma conexão fica travada no primeiro número pareado; histórico de 30 dias; computador do cliente ligado; integração não oficial com risco de banimento.

- [ ] **Step 4: Rodar e ver passar**

Run: `go test ./gateway/site/ -v`
Expected: PASS, sem `SKIP` de linguagem nesta máquina (python3 e node instalados).

- [ ] **Step 5: Conferir no navegador**

Run: `make gateway` e abrir `http://localhost:8080/` e `/docs`.
Expected: landing com os dois botões; docs com índice funcionando e exemplos legíveis no celular (largura 375 px sem rolagem horizontal da página; blocos de código rolam sozinhos).

- [ ] **Step 6: Commit**

```bash
git add gateway/site
git commit -m "feat(site): developer docs at /docs with tested signature snippets"
```
