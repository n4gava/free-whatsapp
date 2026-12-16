# FreeWhatsapp — Fase 1 (local) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Rodar o FreeWhatsapp inteiro na máquina do desenvolvedor: criar conexão no painel → instalar o agente → ler QR → mensagem chega no webhook → envio pela API → auto-update e rollback.

**Architecture:** Monorepo Go com três pacotes de topo: `protocol/` (mensagens agente ↔ gateway, compartilhadas), `gateway/` (WebSocket dos agentes, API REST do CRM, webhooks via asynq, roteamento entre instâncias via Redis, painel HTML) e `agent/` (processo de background por usuário com whatsmeow, outbox SQLite, página local de QR, auto-update assinado com ed25519).

**Tech Stack:** Go 1.26, `go.mau.fi/whatsmeow` (commit `c9d56b97bb4c`), `modernc.org/sqlite`, `github.com/coder/websocket`, `github.com/jackc/pgx/v5`, `github.com/pressly/goose/v3`, `github.com/redis/go-redis/v9`, `github.com/hibiken/asynq`, `github.com/minio/minio-go/v7`, `github.com/minio/selfupdate`, `github.com/skip2/go-qrcode`, `golang.org/x/crypto/bcrypt`, `golang.org/x/mod/semver`. Infra local: Postgres 17, Redis 7 (AOF), MinIO.

**Spec:** `docs/superpowers/specs/2026-12-16-freewhatsapp-design.md`

## Global Constraints

- Módulo Go: `freewhatsapp`, um `go.mod` na raiz.
- Agente compila com `CGO_ENABLED=0` para linux/darwin/windows × amd64/arm64.
- Agente instala **por usuário, sem admin**: macOS `~/Library/Application Support/FreeWhatsapp`, Linux `~/.local/share/freewhatsapp`, Windows `%LOCALAPPDATA%\FreeWhatsapp`.
- O QR **nunca** sai da máquina do agente (nem para o gateway, nem para logs).
- Gateway não grava conteúdo de mensagem no Postgres.
- Token de ativação: uso único, expira em **7 dias**. Credencial de dispositivo: 256 bits. Ambos guardados só como hash (SHA-256); senhas com bcrypt.
- Envio pela API é síncrono com timeout de **30 s**; agente offline → `409 connection_offline` imediato, sem fila.
- Webhooks: pelo menos uma vez, assinados `HMAC-SHA256`, reenvio por até **24 h**, sem ordem garantida (`seq` por conexão).
- `offline` só após **2 min** sem WebSocket.
- Histórico ao parear: **30 dias**, como `message.history`.
- v1 só conversas individuais: ignorar grupos (`@g.us`), broadcast/status e newsletters.
- Keepalive WebSocket a cada **25 s**; reconexão com backoff exponencial + jitter (1 s → 60 s).
- Auto-update: checagem a cada **6 h**; health check de **2 min**; assinatura ed25519 obrigatória.
- Redis com `appendonly yes`.
- Nenhum binário assinado com certificado de código nesta fase.

## Review Focus

1. **Agente cai no meio de um envio** (gateway esperando a resposta) → a API deve responder `409 connection_offline` na hora, não esperar os 30 s. Teste na Task 7.
2. **Agente reenvia um evento que já tinha sido entregue** (ack perdido na reconexão) → o CRM recebe exatamente um webhook por `event_id`. Teste na Task 8.
3. **Duas conexões do mesmo dispositivo** (agente reiniciou com o socket antigo pendurado, ou caiu em outra instância) → a mais nova vence e a antiga é fechada. Testes nas Tasks 6 e 7.
4. **Link de instalador usado ou expirado** → página de erro clara (410), nada de download nem enroll. Teste na Task 11.
5. **Mensagem de grupo, status ou newsletter** chegando no agente → ignorada, sem webhook. Teste na Task 16.

---

## Estrutura de arquivos

```
go.mod  Makefile  docker-compose.yml  .gitignore
internal/testenv/testenv.go            helpers de teste (Postgres/Redis/MinIO do compose)
protocol/protocol.go                   envelope, tipos, payloads
gateway/
  cmd/gateway/main.go                  serve + create-account
  config.go
  secret/secret.go                     tokens, credenciais, hashes
  store/store.go  store/accounts.go  store/connections.go  store/migrations/*.sql
  media/media.go                       URLs pré-assinadas (MinIO/S3)
  webhook/webhook.go                   assinatura, enqueue, worker asynq
  router/router.go                     presença + encaminhamento entre instâncias (Redis)
  hub/hub.go  hub/enroll.go            WebSocket dos agentes, enroll HTTP
  events/events.go                     eventos → webhooks, requests do agente, offline check
  conns/conns.go                       criar/reemitir/revogar (usado por API e painel)
  api/api.go                           REST do CRM
  panel/panel.go  panel/session.go  panel/templates/*.html
  installer/installer.go               /i/<token>, install.sh, /updates/*
agent/
  cmd/agent/main.go                    run | install <token> | uninstall
  paths/paths.go                       pastas, estado, token no nome do arquivo
  outbox/outbox.go
  link/link.go                         cliente WebSocket do gateway
  wa/session.go  wa/mapping.go         whatsmeow por conexão
  qrpage/qrpage.go
  manager/manager.go                   várias conexões + inbox de tokens
  service/service.go                   launchd / systemd --user / schtasks
  update/update.go
tools/release/main.go                  keygen + build 6 alvos + manifest assinado
```

---

### Task 1: Monorepo, protocolo e ambiente local

**Files:**
- Create: `go.mod`, `.gitignore`, `Makefile`, `docker-compose.yml`, `protocol/protocol.go`, `internal/testenv/testenv.go`
- Test: `protocol/protocol_test.go`

**Interfaces:**
- Produces (`protocol`):
  - `const Version = 1`
  - `type Envelope struct { ID string \`json:"id,omitempty"\`; Type string \`json:"type"\`; ConnectionID string \`json:"connection_id,omitempty"\`; Payload json.RawMessage \`json:"payload,omitempty"\`; Error *Error \`json:"error,omitempty"\` }`
  - `type Error struct { Code string \`json:"code"\`; Message string \`json:"message"\` }` com `func (e *Error) Error() string`
  - Tipos de envelope: `TypeHello="hello"`, `TypeHelloOK="hello_ok"`, `TypeResponse="response"`, `TypeAck="ack"`, `TypeEvent="event"`, `TypeSendText="send_text"`, `TypeSendMedia="send_media"`, `TypeCheckNumber="check_number"`, `TypeRevoke="revoke"`, `TypeUpdateCheck="update_check"`, `TypeEnroll="enroll"`, `TypeUploadURL="upload_url"`, `TypePairCheck="pair_check"`
  - Payloads: `Hello{Credential, AgentVersion string; ProtocolVersion int; OS, Arch string; Connections []string}`, `HelloOK{DeviceID string; RevokedConnections []string}`, `SendText{To, Text string}`, `SendMedia{To, Kind, URL, Caption, FileName, MimeType string}` (Kind ∈ `image|audio|video|document`), `SendResult{MessageID, JID string; Timestamp time.Time}`, `CheckNumber{Phone string}`, `CheckNumberResult{Exists bool; JID string}`, `Enroll{Token string}`, `EnrollResult{ConnectionID string}`, `UploadURL{ContentType string; Size int64}`, `UploadURLResult{URL, ObjectKey string}`, `PairCheck{JID string}`, `PairCheckResult{OK bool}`
  - Evento: `Event{Seq uint64; Kind string; Timestamp time.Time; Data json.RawMessage}`; o `Envelope.ID` de um evento é o `event_id`.
  - Kinds: `KindMessageReceived="message.received"`, `KindMessageSent="message.sent"`, `KindMessageHistory="message.history"`, `KindMessageStatus="message.status"`, `KindConnectionStatus="connection.status"`
  - Dados: `Contact{Phone, LID, PushName string}`, `MediaRef{ObjectKey, URL, MimeType, FileName string; Size int64}`, `MessageData{MessageID string; From, To Contact; FromMe bool; QuotedMessageID string; Message json.RawMessage; Media *MediaRef}` (`Message` = protojson de `waE2E.Message`), `StatusData{MessageIDs []string; Status string; Chat Contact}` (Status ∈ `delivered|read`), `ConnectionStatusData{Status, JID, Reason string}`
  - Status de conexão: `StatusPendingInstall="pending_install"`, `StatusWaitingQR="waiting_qr"`, `StatusConnected="connected"`, `StatusOffline="offline"`, `StatusLoggedOut="logged_out"`, `StatusNumberMismatch="number_mismatch"`, `StatusRevoked="revoked"`
  - Códigos de erro: `ErrCodeOffline="connection_offline"`, `ErrCodeTimeout="agent_timeout"`, `ErrCodeUnknownConnection="unknown_connection"`, `ErrCodeNotOnWhatsApp="not_on_whatsapp"`, `ErrCodeBadRequest="bad_request"`, `ErrCodeInternal="internal"`
  - `func NewID() string` (16 bytes aleatórios em hex), `func NewRequest(typ, connectionID string, payload any) (Envelope, error)`, `func NewResponse(req Envelope, payload any, err *Error) Envelope` (Type=`response`, mesmo ID), `func (e Envelope) Decode(v any) error`
- Produces (`internal/testenv`): `func Postgres(t *testing.T) string` (cria banco `fw_test_<rand>` e o remove no cleanup, retorna DSN), `func Redis(t *testing.T) string` (retorna addr e faz `FLUSHDB` num DB numerado livre), `func MinIO(t *testing.T) (endpoint, access, secret, bucket string)` (bucket aleatório). Leem `FW_TEST_DATABASE_URL`, `FW_TEST_REDIS_ADDR`, `FW_TEST_S3_ENDPOINT`/`FW_TEST_S3_ACCESS_KEY`/`FW_TEST_S3_SECRET_KEY`; serviço inalcançável → `t.Fatal` (nunca skip silencioso).

- [ ] **Step 1: `git init`, `go mod init freewhatsapp`, `.gitignore` (`dist/`, `keys/`, `*.db`), `docker-compose.yml`** com `postgres:17` (porta 5432, senha `fw`), `redis:7` com `command: redis-server --appendonly yes` (6379), `minio/minio` (`server /data --console-address :9001`, 9000/9001, `fwminio`/`fwminio123`). `Makefile` com `up` (`docker compose up -d`), `test` (exporta as `FW_TEST_*` apontando para o compose e roda `go test ./...`), `lint` (`go vet ./...`).

- [ ] **Step 2: Write the failing test** `protocol/protocol_test.go`

```go
func TestRequestResponseRoundTrip(t *testing.T) {
	req, err := NewRequest(TypeSendText, "conn1", SendText{To: "5511999999999", Text: "oi"})
	if err != nil || req.ID == "" || req.Type != TypeSendText || req.ConnectionID != "conn1" { t.Fatal(req, err) }
	raw, _ := json.Marshal(req)
	var back Envelope
	_ = json.Unmarshal(raw, &back)
	var p SendText
	if err := back.Decode(&p); err != nil || p.Text != "oi" { t.Fatal(p, err) }
	resp := NewResponse(back, nil, &Error{Code: ErrCodeOffline, Message: "x"})
	if resp.ID != req.ID || resp.Type != TypeResponse || resp.Error.Code != ErrCodeOffline { t.Fatal(resp) }
}

func TestNewIDUnique(t *testing.T) {
	if a, b := NewID(), NewID(); a == b || len(a) != 32 { t.Fatal(a, b) }
}
```

- [ ] **Step 3: Run** `go test ./protocol/` → FAIL (undefined).
- [ ] **Step 4: Implement `protocol/protocol.go` and `internal/testenv/testenv.go`** com as definições acima.
- [ ] **Step 5: Run** `make up && go test ./protocol/` → PASS.
- [ ] **Step 6: Commit** `git add -A && git commit -m "chore: monorepo, protocol package and local compose"` (inclui `docs/`).

---

### Task 2: Gateway — segredos, migrações, contas e usuários

**Files:**
- Create: `gateway/secret/secret.go`, `gateway/store/store.go`, `gateway/store/accounts.go`, `gateway/store/migrations/001_init.sql`
- Test: `gateway/secret/secret_test.go`, `gateway/store/accounts_test.go`

**Interfaces:**
- Consumes: `testenv.Postgres`
- Produces (`secret`): `func NewToken() string` (20 bytes, base32 minúsculo sem padding → 32 chars `[a-z2-7]`), `func NewCredential() string` (32 bytes, base64url sem padding), `func Hash(s string) []byte` (SHA-256)
- Produces (`store`):
  - `type Store struct` com `func Open(ctx context.Context, dsn string) (*Store, error)` (pgxpool + goose com migrações embutidas via `embed`) e `func (s *Store) Close()`
  - `var ErrNotFound, ErrTokenInvalid, ErrEmailTaken = errors.New(...)`
  - `type Account struct { ID, Name, WebhookURL, WebhookSecret string; CreatedAt time.Time }`
  - `type User struct { ID, AccountID, Email string; Superadmin bool }`
  - `CreateAccount(ctx, name, webhookURL string) (Account, string /*apiKey*/, error)` (apiKey = `fw_` + `secret.NewCredential()`, guarda o hash; `WebhookSecret` = `secret.NewCredential()` em texto, porque é usado para assinar)
  - `AccountByAPIKey(ctx, apiKey string) (Account, error)`, `GetAccount(ctx, id string) (Account, error)`, `ListAccounts(ctx) ([]Account, error)`, `UpdateWebhookURL(ctx, accountID, url string) error`, `RotateAPIKey(ctx, accountID string) (string, error)`, `RotateWebhookSecret(ctx, accountID string) (string, error)`
  - `CreateUser(ctx, accountID, email, password string, superadmin bool) (User, error)`, `Authenticate(ctx, email, password string) (User, error)` (erro → `ErrNotFound`, sem distinguir email/senha), `GetUser(ctx, id string) (User, error)`
- Schema `001_init.sql` (tudo que as Tasks 2–3 usam): `accounts(id uuid pk default gen_random_uuid(), name, api_key_hash bytea unique, webhook_url text default '', webhook_secret text, created_at)`, `users(id uuid pk, account_id fk, email unique, password_hash bytea, superadmin bool)`, `devices(id uuid pk, credential_hash bytea unique, agent_version, os, arch text, last_seen timestamptz)`, `connections(id uuid pk, account_id fk, device_id uuid null fk, name, status text, jid text default '', token_hash bytea unique null, token_expires_at timestamptz, token_used_at timestamptz null, created_at)`, `processed_events(event_id text pk, created_at timestamptz default now())`.

- [ ] **Step 1: Write the failing tests**

```go
// secret_test.go
func TestTokenShape(t *testing.T) {
	tok := NewToken()
	if !regexp.MustCompile(`^[a-z2-7]{32}$`).MatchString(tok) { t.Fatal(tok) }
	if bytes.Equal(Hash("a"), Hash("b")) || len(Hash("a")) != 32 { t.Fatal("hash") }
}

// accounts_test.go
func TestAccountsAndUsers(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testenv.Postgres(t)); if err != nil { t.Fatal(err) }
	acc, key, err := s.CreateAccount(ctx, "Datacrazy", "http://crm/hook")
	if err != nil || !strings.HasPrefix(key, "fw_") || acc.WebhookSecret == "" { t.Fatal(acc, err) }
	got, err := s.AccountByAPIKey(ctx, key); if err != nil || got.ID != acc.ID { t.Fatal(got, err) }
	if _, err := s.AccountByAPIKey(ctx, "fw_wrong"); !errors.Is(err, ErrNotFound) { t.Fatal(err) }
	newKey, _ := s.RotateAPIKey(ctx, acc.ID)
	if _, err := s.AccountByAPIKey(ctx, key); !errors.Is(err, ErrNotFound) { t.Fatal("old key still valid") }
	if _, err := s.AccountByAPIKey(ctx, newKey); err != nil { t.Fatal(err) }
	u, _ := s.CreateUser(ctx, acc.ID, "a@b.c", "s3nha-forte", false)
	if _, err := s.CreateUser(ctx, acc.ID, "a@b.c", "x", false); !errors.Is(err, ErrEmailTaken) { t.Fatal(err) }
	if au, err := s.Authenticate(ctx, "a@b.c", "s3nha-forte"); err != nil || au.ID != u.ID { t.Fatal(err) }
	if _, err := s.Authenticate(ctx, "a@b.c", "errada"); !errors.Is(err, ErrNotFound) { t.Fatal(err) }
}
```

- [ ] **Step 2: Run** `make test` (ou `go test ./gateway/...` com as `FW_TEST_*`) → FAIL.
- [ ] **Step 3: Implement** `secret.go`, `store.go`, `accounts.go`, `001_init.sql`.
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `git commit -am "feat(gateway): store with accounts and users"` (com `git add` dos novos arquivos).

---

### Task 3: Gateway — conexões, dispositivos, enrollment e deduplicação

**Files:**
- Create: `gateway/store/connections.go`
- Test: `gateway/store/connections_test.go`

**Interfaces:**
- Consumes: `secret.*`, schema da Task 2
- Produces (`store`):
  - `type Device struct { ID, AgentVersion, OS, Arch string; LastSeen time.Time }`
  - `type Connection struct { ID, AccountID, DeviceID, Name, Status, JID string; TokenExpiresAt time.Time; CreatedAt time.Time }` (`DeviceID` = `""` quando desvinculada)
  - `const TokenTTL = 7 * 24 * time.Hour`
  - `CreateConnection(ctx, accountID, name string) (Connection, string /*token*/, error)` → status `pending_install`
  - `ReissueInstaller(ctx, accountID, connID string) (Connection /*estado anterior, com DeviceID antigo*/, string /*token*/, error)` → novo token, `device_id = NULL`, status `pending_install`, `jid` mantido (trava de número)
  - `GetConnection(ctx, accountID, connID string) (Connection, error)` (escopo da conta; outra conta → `ErrNotFound`), `ConnectionByID(ctx, connID string) (Connection, error)`, `ListConnections(ctx, accountID string) ([]Connection, error)`
  - `ConnectionByToken(ctx, token string) (Connection, error)` → `ErrTokenInvalid` se desconhecido, usado ou expirado
  - `RevokeConnection(ctx, accountID, connID string) (Connection /*com DeviceID antigo*/, error)` → status `revoked`, `device_id = NULL`, token invalidado
  - `EnrollNewDevice(ctx, token, os, arch, version string) (deviceID, credential string, conn Connection, err error)` → em transação: valida token (`ErrTokenInvalid`), cria device, vincula, marca `token_used_at`, status `waiting_qr`
  - `EnrollExistingDevice(ctx, deviceID, token string) (Connection, error)` → mesma validação, vincula ao device existente
  - `DeviceByCredential(ctx, credential string) (Device, error)`, `TouchDevice(ctx, deviceID, version, os, arch string) error`, `DeviceConnections(ctx, deviceID string) ([]Connection, error)`, `GetDevice(ctx, id string) (Device, error)`
  - `SetConnectionStatus(ctx, connID, status string) error`
  - `LockJID(ctx, connID, jid string) (bool, error)` → grava se vazio; `true` se vazio ou igual; `false` se outro número já travado. Comparar só a parte do usuário (sem `:device`).
  - `MarkEventProcessed(ctx, eventID string) (bool /*fresh*/, error)` (`INSERT … ON CONFLICT DO NOTHING`), `PruneProcessedEvents(ctx, olderThan time.Duration) error`

- [ ] **Step 1: Write the failing test**

```go
func TestEnrollLifecycle(t *testing.T) {
	ctx := context.Background()
	s, _ := Open(ctx, testenv.Postgres(t))
	acc, _, _ := s.CreateAccount(ctx, "A", "")
	c, tok, _ := s.CreateConnection(ctx, acc.ID, "Loja 1")
	if c.Status != "pending_install" { t.Fatal(c.Status) }
	devID, cred, ec, err := s.EnrollNewDevice(ctx, tok, "darwin", "arm64", "v0.1.0")
	if err != nil || ec.ID != c.ID || ec.Status != "waiting_qr" { t.Fatal(ec, err) }
	if _, _, _, err := s.EnrollNewDevice(ctx, tok, "darwin", "arm64", "v0.1.0"); !errors.Is(err, ErrTokenInvalid) { t.Fatal("token reused") }
	if d, err := s.DeviceByCredential(ctx, cred); err != nil || d.ID != devID { t.Fatal(err) }
	// second connection on the same device
	c2, tok2, _ := s.CreateConnection(ctx, acc.ID, "Loja 2")
	if _, err := s.EnrollExistingDevice(ctx, devID, tok2); err != nil { t.Fatal(err) }
	if cs, _ := s.DeviceConnections(ctx, devID); len(cs) != 2 { t.Fatal(len(cs)) }
	// number lock
	if ok, _ := s.LockJID(ctx, c.ID, "5511999999999:12@s.whatsapp.net"); !ok { t.Fatal("first lock") }
	if ok, _ := s.LockJID(ctx, c.ID, "5511999999999:3@s.whatsapp.net"); !ok { t.Fatal("same number other device") }
	if ok, _ := s.LockJID(ctx, c.ID, "5511888888888@s.whatsapp.net"); ok { t.Fatal("other number accepted") }
	// reissue detaches from device, keeps jid
	old, tok3, _ := s.ReissueInstaller(ctx, acc.ID, c.ID)
	if old.DeviceID != devID || tok3 == tok { t.Fatal(old) }
	if cs, _ := s.DeviceConnections(ctx, devID); len(cs) != 1 || cs[0].ID != c2.ID { t.Fatal(cs) }
	// revoke
	if _, err := s.RevokeConnection(ctx, acc.ID, c2.ID); err != nil { t.Fatal(err) }
	if got, _ := s.ConnectionByID(ctx, c2.ID); got.Status != "revoked" || got.DeviceID != "" { t.Fatal(got) }
	// account scoping
	other, _, _ := s.CreateAccount(ctx, "B", "")
	if _, err := s.GetConnection(ctx, other.ID, c.ID); !errors.Is(err, ErrNotFound) { t.Fatal("cross-account read") }
}

func TestTokenExpiryAndDedupe(t *testing.T) {
	ctx := context.Background()
	s, _ := Open(ctx, testenv.Postgres(t))
	acc, _, _ := s.CreateAccount(ctx, "A", "")
	c, tok, _ := s.CreateConnection(ctx, acc.ID, "x")
	_, _ = s.pool.Exec(ctx, `UPDATE connections SET token_expires_at = now() - interval '1 second' WHERE id = $1`, c.ID)
	if _, err := s.ConnectionByToken(ctx, tok); !errors.Is(err, ErrTokenInvalid) { t.Fatal(err) }
	if f, _ := s.MarkEventProcessed(ctx, "e1"); !f { t.Fatal("first") }
	if f, _ := s.MarkEventProcessed(ctx, "e1"); f { t.Fatal("dup") }
}
```

- [ ] **Step 2: Run** → FAIL. **Step 3: Implement** `connections.go` (o campo interno do pool chama-se `pool`). **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): connections, devices and enrollment`

---

### Task 4: Gateway — mídia (URLs pré-assinadas)

**Files:**
- Create: `gateway/media/media.go`
- Test: `gateway/media/media_test.go`

**Interfaces:**
- Consumes: `testenv.MinIO`
- Produces: `type Signer struct`; `func New(ctx context.Context, endpoint, accessKey, secretKey, bucket string, useSSL bool) (*Signer, error)` (cria o bucket se faltar e aplica lifecycle de expiração de **1 dia**); `func (s *Signer) PresignPut(ctx context.Context, connectionID, contentType string) (url, objectKey string, err error)` (chave `<connectionID>/<protocol.NewID()>`, validade 15 min); `func (s *Signer) PresignGet(ctx context.Context, objectKey string) (string, error)` (validade **24 h**)

- [ ] **Step 1: Write the failing test** `TestPutThenGet`: `PresignPut(ctx, "c1", "image/jpeg")` → `http.NewRequest(PUT, url, "abc")` com `Content-Type: image/jpeg` → 200; `strings.HasPrefix(objectKey, "c1/")`; `PresignGet(objectKey)` → GET retorna corpo `"abc"`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): presigned media URLs`

---

### Task 5: Gateway — entrega de webhooks (asynq)

**Files:**
- Create: `gateway/webhook/webhook.go`
- Test: `gateway/webhook/webhook_test.go`

**Interfaces:**
- Consumes: `testenv.Redis`, `store.Account`
- Produces:
  - `type Body struct { ID string \`json:"id"\`; Event string \`json:"event"\`; ConnectionID string \`json:"connection_id"\`; Seq uint64 \`json:"seq"\`; Timestamp time.Time \`json:"timestamp"\`; Data json.RawMessage \`json:"data"\` }`
  - `const SignatureHeader = "X-FreeWhatsapp-Signature"`; `func Sign(secret string, body []byte) string` → `"sha256=" + hex(HMAC-SHA256)`
  - `const TaskDeliver = "webhook:deliver"`; `const MaxRetry = 32`; `func RetryDelay(n int, _ error, _ *asynq.Task) time.Duration` → `min(10s·2^n, 1h)` (soma ≈ 24 h)
  - `type Enqueuer struct`; `func NewEnqueuer(c *asynq.Client) *Enqueuer`; `func (e *Enqueuer) Enqueue(ctx context.Context, accountID string, b Body) error` (task com `asynq.MaxRetry(MaxRetry)`, `asynq.Timeout(15*time.Second)`, `asynq.TaskID(b.ID)` para não duplicar o enqueue)
  - `type AccountLookup interface { GetAccount(ctx context.Context, id string) (store.Account, error) }`
  - `func NewHandler(accounts AccountLookup, httpc *http.Client) asynq.Handler` → busca a conta **no momento da entrega** (URL/segredo atuais); URL vazia → descarta sem erro; resposta não-2xx ou erro de rede → retorna erro (asynq reenvia)

- [ ] **Step 1: Write the failing tests**

```go
func TestSignVerifies(t *testing.T) {
	sig := Sign("s3cret", []byte(`{"a":1}`))
	m := hmac.New(sha256.New, []byte("s3cret")); m.Write([]byte(`{"a":1}`))
	if sig != "sha256="+hex.EncodeToString(m.Sum(nil)) { t.Fatal(sig) }
}

func TestRetryDelayCoversADay(t *testing.T) {
	var total time.Duration
	for n := 0; n < MaxRetry; n++ { total += RetryDelay(n, nil, nil) }
	if total < 24*time.Hour || total > 26*time.Hour { t.Fatal(total) }
	if RetryDelay(20, nil, nil) != time.Hour { t.Fatal("cap") }
}

// Delivery uses the account's CURRENT URL and retries on 500.
func TestHandlerRetriesAndUsesCurrentURL(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get(SignatureHeader) != Sign("sec", body) { t.Error("bad signature") }
		if hits.Add(1) == 1 { w.WriteHeader(500); return }
	}))
	defer srv.Close()
	acc := &fakeAccounts{a: store.Account{ID: "a1", WebhookURL: "http://127.0.0.1:1/dead", WebhookSecret: "sec"}}
	h := NewHandler(acc, srv.Client())
	payload, _ := json.Marshal(taskPayload{AccountID: "a1", Body: Body{ID: "e1", Event: "message.received"}})
	task := asynq.NewTask(TaskDeliver, payload)
	if err := h.ProcessTask(ctx, task); err == nil { t.Fatal("dead URL must error") }
	acc.a.WebhookURL = srv.URL // account changed URL while retry pending
	if err := h.ProcessTask(ctx, task); err == nil { t.Fatal("500 must error") }
	if err := h.ProcessTask(ctx, task); err != nil { t.Fatal(err) }
	if hits.Load() != 2 { t.Fatal(hits.Load()) }
}
```
(`taskPayload{AccountID string; Body Body}` é o JSON interno da task; `fakeAccounts` é um stub no arquivo de teste.)

- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): signed webhook delivery with retries`

---

### Task 6: Gateway — roteamento entre instâncias (Redis)

**Files:**
- Create: `gateway/router/router.go`
- Test: `gateway/router/router_test.go`

**Interfaces:**
- Consumes: `protocol.Envelope`, `testenv.Redis`
- Produces:
  - `var ErrOffline = errors.New("device offline")`
  - `type Local interface { Has(deviceID string) bool; Call(ctx context.Context, deviceID string, req protocol.Envelope) (protocol.Envelope, error); Send(deviceID string, env protocol.Envelope) error; Kick(deviceID string) }`
  - `type Router struct`; `func New(rdb *redis.Client, instanceID string) *Router`; `func (r *Router) SetLocal(l Local)`
  - `Online(ctx, deviceID string) error` → `SET agent:<id> <instance> EX 60` com GETSET; se o dono anterior era outra instância, publica `kick` para ela
  - `Refresh(ctx, deviceID string) (bool, error)` → renova o TTL só se o dono ainda for esta instância (script Lua); `false` = perdeu a posse
  - `Offline(ctx, deviceID string) error` → apaga só se o dono for esta instância (Lua compare-and-delete)
  - `IsOnline(ctx, deviceID string) (bool, error)`
  - `Call(ctx, deviceID string, req protocol.Envelope) (protocol.Envelope, error)` → local se `Has`; senão publica em `instance:<dono>` e espera em `reply:<req.ID>` até o deadline do ctx; sem dono → `ErrOffline`. Se o agente local cair no meio, devolve o erro do `Local.Call`.
  - `Send(ctx, deviceID string, env protocol.Envelope) error` → idem, sem esperar resposta
  - `Run(ctx context.Context) error` → assina `instance:<self>` e atende chamadas encaminhadas e kicks

- [ ] **Step 1: Write the failing tests**

```go
func TestForwardsCallToOwningInstance(t *testing.T) {
	addr := testenv.Redis(t)
	r1, r2 := New(redis.NewClient(&redis.Options{Addr: addr}), "i1"), New(redis.NewClient(&redis.Options{Addr: addr}), "i2")
	l2 := &fakeLocal{devices: map[string]bool{"dev1": true}} // replies with Payload "pong"
	r1.SetLocal(&fakeLocal{}); r2.SetLocal(l2)
	go r1.Run(ctx); go r2.Run(ctx)
	_ = r2.Online(ctx, "dev1")
	req, _ := protocol.NewRequest(protocol.TypeCheckNumber, "c1", protocol.CheckNumber{Phone: "1"})
	resp, err := r1.Call(ctxWithTimeout(5*time.Second), "dev1", req)
	if err != nil || string(resp.Payload) != `"pong"` || resp.ID != req.ID { t.Fatal(resp, err) }
	if _, err := r1.Call(ctx, "nobody", req); !errors.Is(err, ErrOffline) { t.Fatal(err) }
}

func TestNewestConnectionWins(t *testing.T) {
	// dev1 online at i1, then reconnects at i2 → i1 receives Kick, i1.Refresh returns false, i1.Offline does not delete i2's claim
	...
	waitFor(t, func() bool { return l1.kicked["dev1"] })
	if ok, _ := r1.Refresh(ctx, "dev1"); ok { t.Fatal("old owner refreshed") }
	_ = r1.Offline(ctx, "dev1")
	if on, _ := r1.IsOnline(ctx, "dev1"); !on { t.Fatal("old owner deleted new claim") }
}
```

- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): cross-instance routing over redis`

---

### Task 7: Gateway — hub WebSocket dos agentes e enroll HTTP

**Files:**
- Create: `gateway/hub/hub.go`, `gateway/hub/enroll.go`
- Test: `gateway/hub/hub_test.go`

**Interfaces:**
- Consumes: `protocol.*`, `store.Device`, `store.Connection`
- Produces:
  - `var ErrNotConnected = errors.New("agent not connected")`
  - `type Auth interface { DeviceByCredential(ctx, credential string) (store.Device, error); TouchDevice(ctx, deviceID, version, os, arch string) error; DeviceConnections(ctx, deviceID string) ([]store.Connection, error) }`
  - `type Backend interface { HandleEvent(ctx, deviceID string, env protocol.Envelope) error; HandleAgentRequest(ctx, deviceID string, env protocol.Envelope) protocol.Envelope; DeviceConnected(ctx, deviceID string); DeviceDisconnected(ctx, deviceID string) }`
  - `type Presence interface { Online(ctx, deviceID string) error; Refresh(ctx, deviceID string) (bool, error); Offline(ctx, deviceID string) error }`
  - `type Hub struct`; `func New(auth Auth, be Backend, pr Presence) *Hub`; `func (h *Hub) ServeHTTP(w, r)` (rota `GET /agent/ws`)
  - `Has`, `Call`, `Send`, `Kick` com as assinaturas de `router.Local`
  - Fluxo: o primeiro frame tem que ser `hello` em até 10 s. Credencial inválida → fecha com status `4001 "unauthorized"`. `ProtocolVersion` fora de `{protocol.Version, protocol.Version-1}` → fecha com `4002 "unsupported protocol"`. Válida → `TouchDevice`, `HelloOK{DeviceID, RevokedConnections: hello.Connections − DeviceConnections}`, `Presence.Online`, `Backend.DeviceConnected`. Mesmo device já conectado localmente → fecha o antigo com `4000 "replaced"`. Ping a cada 25 s + `Presence.Refresh`; `false` → fecha. `event` → `Backend.HandleEvent`; `nil` → responde `ack` com o mesmo ID; erro → sem ack (o agente reenvia). Requisições do agente (`enroll`, `upload_url`, `pair_check`) → `Backend.HandleAgentRequest` → resposta. `response` → completa o `Call` pendente. Na desconexão: todos os `Call` pendentes daquele device falham **na hora** com `ErrNotConnected`, `Presence.Offline`, `Backend.DeviceDisconnected`.
  - `type Enroller interface { EnrollNewDevice(ctx, token, os, arch, version string) (string, string, store.Connection, error) }`
  - `func EnrollHandler(e Enroller) http.Handler` → `POST /agent/enroll` com JSON `{token, os, arch, agent_version}` → 200 `{device_id, credential, connection_id}`; `store.ErrTokenInvalid` → 410 `{"error":{"code":"token_invalid"}}`

- [ ] **Step 1: Write the failing tests** (cliente fake com `websocket.Dial` contra `httptest.NewServer(h)`):
  - `TestHelloRejectsBadCredential`: hello com credencial errada → leitura retorna `websocket.CloseStatus(err) == 4001`.
  - `TestProtocolVersionWindow`: hello com `ProtocolVersion: protocol.Version-1` → `hello_ok`; com `protocol.Version+1` → close 4002.
  - `TestHelloReportsRevokedConnections`: Auth devolve conexões `[c1]`; hello com `Connections: [c1, c2]` → `HelloOK.RevokedConnections == [c2]`.
  - `TestEventAckedOnlyOnSuccess`: Backend falha no primeiro `HandleEvent` e aceita no segundo → nenhum ack depois do primeiro envio; ack com o mesmo ID depois do segundo.
  - `TestCallRoundTrip`: `h.Call(ctx, dev, req)`, o fake agente responde `NewResponse(req, SendResult{MessageID:"m1"}, nil)` → `Call` devolve `m1`.
  - `TestCallFailsFastOnDisconnect` (Review Focus 1): o fake agente lê o request e fecha o socket → `Call` devolve `ErrNotConnected` em **< 1 s** com um ctx de 30 s.
  - `TestSecondConnectionReplacesFirst` (Review Focus 3): dois hellos com a mesma credencial → o primeiro socket fecha com 4000; `h.Call` chega ao segundo.
  - `TestEnrollHandler`: token válido → 200 com credencial; Enroller devolvendo `store.ErrTokenInvalid` → 410.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): agent websocket hub and enrollment endpoint`

---

### Task 8: Gateway — processamento de eventos e serviço de conexões

**Files:**
- Create: `gateway/events/events.go`, `gateway/conns/conns.go`
- Test: `gateway/events/events_test.go`, `gateway/conns/conns_test.go`

**Interfaces:**
- Consumes: `store.Store`, `webhook.Enqueuer`, `media.Signer`, `router.Router`, `hub.Backend`
- Produces (`events`):
  - `type Processor struct`; `func New(st *store.Store, enq *webhook.Enqueuer, signer *media.Signer, online func(ctx context.Context, deviceID string) (bool, error), asq *asynq.Client) *Processor` — implementa `hub.Backend`
  - `HandleEvent`: decodifica `protocol.Event`; `MarkEventProcessed(env.ID)`; repetido → `nil` sem webhook (Review Focus 2). A conexão tem que pertencer ao device (senão erro `unknown_connection`). `connection.status` → `SetConnectionStatus`. Mensagem com `Media.ObjectKey` → preenche `Media.URL` com `PresignGet`. Enfileira `webhook.Body{ID: env.ID, Event: ev.Kind, ConnectionID, Seq, Timestamp, Data}` para a conta da conexão (conta sem URL → não enfileira).
  - `HandleAgentRequest`: `enroll` → `EnrollExistingDevice` → `EnrollResult`; `upload_url` → `PresignPut(env.ConnectionID, ct)`; `pair_check` → `LockJID`; `false` → `SetConnectionStatus(number_mismatch)` e `PairCheckResult{OK:false}`. Conexão de outro device → erro `unknown_connection`.
  - `DeviceDisconnected` → agenda a task `device:offline_check` com `asynq.ProcessIn(2*time.Minute)`, payload `{device_id}`. `DeviceConnected` → no-op.
  - `const TaskOfflineCheck = "device:offline_check"`; `func (p *Processor) OfflineCheckHandler() asynq.Handler` → se `online(device)` for falso, cada conexão do device em `connected`/`waiting_qr` vira `offline` + webhook `connection.status` (ID novo, `seq` 0)
  - `func (p *Processor) ConnectionStatus(ctx, conn store.Connection, status string) error` → webhook `connection.status` com ID novo
- Produces (`conns`):
  - `type Sender interface { Send(ctx context.Context, deviceID string, env protocol.Envelope) error }`
  - `type Notifier interface { ConnectionStatus(ctx context.Context, conn store.Connection, status string) error }`
  - `type Service struct { Store *store.Store; Router Sender; Notify Notifier; PublicURL string }`
  - `func (s *Service) Create(ctx, accountID, name string) (store.Connection, string /*installerURL*/, error)` → `installerURL = PublicURL + "/i/" + token`
  - `func (s *Service) Reissue(ctx, accountID, connID string) (string, error)` → se havia device, manda `revoke` para ele (best-effort); notifica `pending_install`
  - `func (s *Service) Revoke(ctx, accountID, connID string) error` → `RevokeConnection` + `revoke` best-effort para o device + notifica `revoked`

- [ ] **Step 1: Write the failing tests** (Postgres + Redis reais; `webhook.Enqueuer` com um `asynq.Inspector` para ler as tasks pendentes):
  - `TestDuplicateEventEnqueuesOnce`: o mesmo envelope (`ID "e1"`) passado duas vezes em `HandleEvent` → os dois retornam `nil`, só 1 task `webhook:deliver`.
  - `TestMediaURLInjected`: `MessageData{Media:{ObjectKey:"c1/x"}}` → o `data.media.url` da task começa com o endpoint do MinIO.
  - `TestPairCheckMismatch`: primeiro `pair_check` com A → OK; com B → `OK:false` e status `number_mismatch`.
  - `TestEventFromForeignConnectionRejected`: device X enviando evento de uma conexão do device Y → erro, sem task.
  - `TestOfflineCheck`: com `online` devolvendo `false` e a conexão `connected` → o handler da task deixa o status `offline` e enfileira 1 webhook; com `online` devolvendo `true` → nada.
  - `TestRevokeSendsToDevice` (conns): `Revoke` → o `Sender` fake recebe `revoke` com o `connection_id` certo; o status vira `revoked`; o `Notifier` fake é chamado com `revoked`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): event processing, offline detection, connection service`

---

### Task 9: Gateway — API REST do CRM

**Files:**
- Create: `gateway/api/api.go`
- Test: `gateway/api/api_test.go`

**Interfaces:**
- Consumes: `conns.Service`, `store.Store`, `router.Router.Call`
- Produces: `type Caller interface { Call(ctx context.Context, deviceID string, req protocol.Envelope) (protocol.Envelope, error) }`; `func New(st *store.Store, svc *conns.Service, rt Caller) http.Handler` com as rotas da spec §8 (`net/http.ServeMux`, padrões Go 1.22):
  - Auth `Authorization: Bearer <api_key>` → `AccountByAPIKey`; ausente/errada → 401.
  - Erros no formato `{"error":{"code","message"}}`.
  - `POST /v1/connections` `{name}` → 201 `{id,name,status,installer_url}`
  - `GET /v1/connections` → `[{id,name,status,jid,device_os,agent_version,last_seen}]`; `GET /v1/connections/{id}` → um item (outra conta → 404)
  - `POST /v1/connections/{id}/installer` → `{installer_url}`; `DELETE /v1/connections/{id}` → 204
  - `POST /v1/connections/{id}/messages` `{to, type, text?, url?, caption?, file_name?, mime_type?}` (type ∈ `text|image|audio|video|document`) → 200 `SendResult`
  - `POST /v1/connections/{id}/check-number` `{phone}` → 200 `CheckNumberResult`
  - Envio: conexão sem device ou status ≠ `connected` → 409 `connection_offline`; `router.ErrOffline`/`hub.ErrNotConnected` → 409; ctx de 30 s estourado → 504 `agent_timeout`; erro do agente `not_on_whatsapp` → 422; `bad_request` → 400.
- [ ] **Step 1: Write the failing tests** (`httptest`, Postgres real, `Caller` fake):
  - `TestAuthRequired`: sem header → 401.
  - `TestCreateAndList`: POST → 201 com `installer_url` contendo `/i/`; GET de outra conta → 404.
  - `TestSendOffline`: conexão `pending_install` → 409 `connection_offline`, Caller não chamado.
  - `TestSendText`: conexão `connected` com device; Caller devolve `SendResult{MessageID:"m1"}` → 200 `m1`; o Caller recebeu `send_text` com `To`/`Text` e o `connection_id`.
  - `TestSendAgentTimeout`: Caller bloqueia até o ctx acabar → 504 (o timeout fica num campo `timeout` do handler, 30 s em produção e 50 ms no teste).
  - `TestValidation`: `type: "sticker"` → 400; texto vazio com `type: text` → 400.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): CRM REST API`

---

### Task 10: Gateway — painel

**Files:**
- Create: `gateway/panel/panel.go`, `gateway/panel/session.go`, `gateway/panel/templates/{layout,login,connections,connection,account,admin}.html`
- Test: `gateway/panel/panel_test.go`

**Interfaces:**
- Consumes: `store.Store`, `conns.Service`
- Produces: `func New(st *store.Store, svc *conns.Service, sessionSecret []byte, publicURL string) http.Handler` com:
  - Sessão: cookie `fw_session` = `base64(userID|expiresUnix|HMAC-SHA256)`, validade 12 h, `HttpOnly`, `SameSite=Strict`, `Secure` se `publicURL` for https. Funções `signSession(userID string, exp time.Time) string` / `verifySession(v string) (userID string, ok bool)` em `session.go`.
  - CSRF: todo POST exige `Origin` (ou `Referer`) com o mesmo host de `publicURL`; senão 403.
  - Rotas: `GET/POST /login`, `POST /logout`, `GET /` → redireciona para `/connections`, `GET /connections`, `POST /connections` (nome → mostra o link do instalador), `GET /connections/{id}`, `POST /connections/{id}/installer`, `POST /connections/{id}/revoke`, `GET/POST /account` (URL do webhook; "rotacionar chave de API" e "rotacionar segredo" mostram o valor novo **uma vez**), `GET/POST /admin/accounts` (só superadmin: lista + cria conta com o primeiro usuário).
  - Templates com `html/template` embutidos via `embed`; labels com `<label for>`; a lista de conexões mostra nome, status, número, SO, versão e último contato.
- [ ] **Step 1: Write the failing tests**:
  - `TestSessionTamper`: `verifySession(signSession("u1", future))` → ok; um byte alterado → falso; expirado → falso.
  - `TestLoginFlow`: POST `/login` com credenciais certas → 303 e cookie; GET `/connections` com o cookie → 200 contendo o nome de uma conexão criada.
  - `TestCSRF`: POST `/connections` sem `Origin` → 403.
  - `TestAdminOnlySuperadmin`: usuário comum em `/admin/accounts` → 403.
  - `TestCreateShowsInstallerLink`: POST `/connections` (com Origin) → corpo contém `/i/`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): admin panel`

---

### Task 11: Gateway — downloads do instalador e endpoint de updates

**Files:**
- Create: `gateway/installer/installer.go`
- Test: `gateway/installer/installer_test.go`

**Interfaces:**
- Consumes: `store.ConnectionByToken`; diretório de releases gerado pela Task 21 (`dist/`: `manifest.json`, `freewhatsapp-agent-<os>-<arch>[.exe]`)
- Produces: `func New(st TokenLookup, releasesDir, publicURL string) http.Handler`, com `type TokenLookup interface { ConnectionByToken(ctx context.Context, token string) (store.Connection, error) }`:
  - `GET /i/{token}` → token inválido, usado ou expirado → **410** com página "Link expirado ou já usado — peça um novo ao seu fornecedor" (Review Focus 4). Válido → página que detecta o SO pelo `User-Agent`, destaca o do visitante e lista os três: Windows (link `.exe`), macOS e Linux (comando `curl -fsSL <publicURL>/i/<token>/install.sh | sh`, com botão de copiar).
  - `GET /i/{token}/install.sh` → script POSIX que detecta `uname -s`/`uname -m`, baixa `<publicURL>/updates/files/freewhatsapp-agent-<os>-<arch>` para um arquivo temporário com `curl` (sem quarentena no macOS), dá `chmod +x` e executa `<bin> install <token>`. Token inválido → 410 com um script que só faz `echo` do erro e `exit 1`.
  - `GET /i/{token}/download/windows-{arch}` → serve `freewhatsapp-agent-windows-<arch>.exe` com `Content-Disposition: attachment; filename="FreeWhatsapp-Setup-<token>.exe"`.
  - `GET /updates/manifest.json` e `GET /updates/files/{name}` → arquivos de `releasesDir` (nome validado contra `^[a-z0-9.-]+$`).
- [ ] **Step 1: Write the failing tests**:
  - `TestInvalidTokenGone`: lookup devolvendo `store.ErrTokenInvalid` → 410 em `/i/x`, `/i/x/install.sh` e `/i/x/download/windows-amd64`.
  - `TestWindowsFilenameCarriesToken`: `Content-Disposition` contém `FreeWhatsapp-Setup-<token>.exe`.
  - `TestInstallScript`: corpo contém `uname -m`, `/updates/files/freewhatsapp-agent-` e `install <token>`.
  - `TestUpdatesPathTraversal`: `/updates/files/..%2Fsecret` → 404.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(gateway): installer downloads and update endpoints`

---

### Task 12: Gateway — `main`, configuração e CLI

**Files:**
- Create: `gateway/config.go`, `gateway/cmd/gateway/main.go`
- Test: `gateway/config_test.go`

**Interfaces:**
- Consumes: todos os pacotes do gateway
- Produces:
  - `type Config struct { Addr, PublicURL, DatabaseURL, RedisAddr, S3Endpoint, S3AccessKey, S3SecretKey, S3Bucket string; S3SSL bool; SessionSecret []byte; ReleasesDir, InstanceID string }`; `func LoadConfig(getenv func(string) string) (Config, error)` lendo `FW_ADDR` (default `:8080`), `FW_PUBLIC_URL` (default `http://localhost:8080`), `FW_DATABASE_URL`, `FW_REDIS_ADDR`, `FW_S3_ENDPOINT`, `FW_S3_ACCESS_KEY`, `FW_S3_SECRET_KEY`, `FW_S3_BUCKET` (default `freewhatsapp`), `FW_S3_SSL`, `FW_SESSION_SECRET` (obrigatório, ≥ 32 bytes), `FW_RELEASES_DIR` (default `dist`), `FW_INSTANCE_ID` (default hostname + `-` + 4 bytes aleatórios em hex). Faltando um obrigatório → erro que nomeia a variável.
  - `gateway serve` → monta: store, redis, asynq client + server (handlers `webhook:deliver` com `RetryDelayFunc: webhook.RetryDelay` e `device:offline_check`), media, router (`go Run`), hub, events, conns, api, panel, installer. Rotas: `/agent/ws`, `/agent/enroll`, `/v1/`, `/i/`, `/updates/`, o resto vai para o painel. Uma goroutine poda `processed_events` com mais de 7 dias a cada hora. Shutdown gracioso com SIGINT/SIGTERM.
  - `gateway create-account --name N --email E --password P [--webhook URL] [--superadmin]` → imprime o ID da conta e a chave de API.
  - `Makefile`: alvo `gateway` (`go run ./gateway/cmd/gateway serve` com as `FW_*` do compose e um `FW_SESSION_SECRET` de dev).
- [ ] **Step 1: Write the failing test** `TestLoadConfig`: sem `FW_SESSION_SECRET` → erro contendo `FW_SESSION_SECRET`; com tudo → defaults certos (`Addr == ":8080"`, `S3Bucket == "freewhatsapp"`) e `InstanceID != ""`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS. Smoke: `make up && make gateway`, depois `go run ./gateway/cmd/gateway create-account --name Dev --email dev@local --password devdevdev --superadmin --webhook http://localhost:9999/hook`; `curl -H "Authorization: Bearer <key>" -XPOST localhost:8080/v1/connections -d '{"name":"teste"}'` → 201 com `installer_url`.
- [ ] **Step 5: Commit** `feat(gateway): main, config and CLI`

---

### Task 13: Agente — caminhos, estado e token no nome do arquivo

**Files:**
- Create: `agent/paths/paths.go`
- Test: `agent/paths/paths_test.go`

**Interfaces:**
- Produces:
  - `type Paths struct { Root, Bin, State, Outbox, ConnectionsDir, Inbox, Backup, UpdateMarker string }`; `func ForRoot(root, goos string) Paths` (`Bin` = `Root/bin/freewhatsapp-agent` + `.exe` no windows; `State` = `Root/state.json`; `Outbox` = `Root/outbox.db`; `ConnectionsDir` = `Root/connections`; `Inbox` = `Root/inbox`; `Backup` = `Root/backup`; `UpdateMarker` = `Root/update-pending.json`); `func Default() (Paths, error)` → root por SO conforme as Global Constraints
  - `func (p Paths) Connection(id string) string` → `ConnectionsDir/<id>`
  - `type State struct { GatewayURL string \`json:"gateway_url"\`; DeviceID string \`json:"device_id"\`; Credential string \`json:"credential"\` }`; `func LoadState(path string) (State, error)` (ausente → `os.ErrNotExist`); `func SaveState(path string, s State) error` (escreve num temporário + rename, permissão **0600**)
  - `func TokenFromExecutable(path string) (string, bool)` → aceita `FreeWhatsapp-Setup-<token>`, com ou sem `.exe` e sufixos de download duplicado como ` (1)`, e token `^[a-z2-7]{32}$`
- [ ] **Step 1: Write the failing tests**:
  - `TestTokenFromExecutable`: `C:\Users\x\Downloads\FreeWhatsapp-Setup-<32 chars>.exe` → ok; `FreeWhatsapp-Setup-<tok> (1).exe` → ok com o mesmo token; `freewhatsapp-agent` → falso; token com maiúscula → falso.
  - `TestStateRoundTripPerm`: `SaveState` + `LoadState` iguais; em sistemas não-Windows, `Stat().Mode().Perm() == 0600`.
  - `TestForRootWindowsExe`: `ForRoot("/r","windows").Bin` termina em `.exe`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(agent): paths, state and installer token parsing`

---

### Task 14: Agente — outbox

**Files:**
- Create: `agent/outbox/outbox.go`
- Test: `agent/outbox/outbox_test.go`

**Interfaces:**
- Consumes: `protocol.*`, `modernc.org/sqlite`
- Produces: `type Outbox struct`; `func Open(path string) (*Outbox, error)`; `func (o *Outbox) Close() error`; `func (o *Outbox) Append(connectionID, kind string, data any) (protocol.Envelope, error)` (`ID = protocol.NewID()`, `Seq` = próximo da conexão, persistido numa tabela `seqs`, `Timestamp = now`, Type `event`); `func (o *Outbox) Pending(limit int) ([]protocol.Envelope, error)` (ordem de inserção); `func (o *Outbox) Ack(eventID string) error`; `func (o *Outbox) DeleteConnection(connectionID string) error` (apaga eventos e seq)
- [ ] **Step 1: Write the failing test** `TestOutboxSurvivesReopen`: `Append` em c1 (2×) e c2 (1×) → `Seq` de c1 = 1, 2 e de c2 = 1; `Close` + `Open` → `Pending(10)` com 3 itens em ordem; `Ack` do primeiro → 2 pendentes; novo `Append` em c1 → `Seq == 3`; `DeleteConnection("c1")` → só o de c2 fica.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(agent): durable event outbox`

---

### Task 15: Agente — link com o gateway

**Files:**
- Create: `agent/link/link.go`
- Test: `agent/link/link_test.go`

**Interfaces:**
- Consumes: `protocol.*`, `outbox.Outbox`; nos testes, o **`hub.Hub` real** (Task 7) com `Auth`/`Backend` fakes
- Produces:
  - `var ErrNotConnected = errors.New("not connected to gateway")`
  - `type Handler interface { HandleRequest(ctx context.Context, env protocol.Envelope) protocol.Envelope; HandleRevoked(connectionIDs []string); HandleUpdateCheck(); OnConnected() }`
  - `type Link struct`; `func New(gatewayURL string, hello func() protocol.Hello, ob *outbox.Outbox, h Handler) *Link`
  - `func (l *Link) Run(ctx context.Context) error` → disca `ws(s)://<host>/agent/ws` (troca http→ws, https→wss), manda `hello`, lê `hello_ok`; se `RevokedConnections` não estiver vazio → `HandleRevoked`; chama `OnConnected`; manda todos os pendentes do outbox; daí loop de leitura: `ack` → `outbox.Ack`; `revoke` → `HandleRevoked([connection_id])`; `update_check` → `HandleUpdateCheck`; `response` → completa o `Call` pendente; demais tipos → `HandleRequest` numa goroutine e responde. Fechou com 4001 → retorna erro `unauthorized` (sem reconectar). Outros erros → reconecta com backoff 1 s → 60 s com jitter ±20 %. Ping a cada 25 s.
  - `func (l *Link) Call(ctx context.Context, req protocol.Envelope) (protocol.Envelope, error)` (desconectado → `ErrNotConnected`)
  - `func (l *Link) Notify()` → acorda o envio de pendentes (canal com buffer 1); cada evento é enviado no máximo uma vez por sessão de conexão
  - `func (l *Link) Connected() bool`
- [ ] **Step 1: Write the failing tests** (hub real via `httptest`):
  - `TestOutboxFlushedAndAcked`: 2 eventos no outbox antes do `Run` → o Backend fake recebe os 2 → o outbox fica vazio.
  - `TestResendAfterReconnect`: o Backend falha no primeiro evento (sem ack); o servidor derruba o socket → depois da reconexão o evento chega de novo e é confirmado.
  - `TestRevokedOnHello`: Auth sem conexões e hello com `[c1]` → `HandleRevoked([c1])`.
  - `TestGatewayRequestDispatched`: `hub.Call(dev, send_text)` → o `Handler.HandleRequest` fake responde → o hub recebe a resposta.
  - `TestUnauthorizedStops`: credencial ruim → `Run` retorna erro contendo `unauthorized` em < 2 s.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(agent): gateway link with outbox flush and reconnect`

---

### Task 16: Agente — sessão WhatsApp e mapeamento de eventos

**Files:**
- Create: `agent/wa/mapping.go`, `agent/wa/session.go`
- Test: `agent/wa/mapping_test.go`

**Interfaces:**
- Consumes: whatsmeow (`sqlstore`, `events`, `types`, `waE2E`), `protocol.*`
- Produces (`mapping.go`, funções puras):
  - `func Ignored(chat types.JID) bool` → verdadeiro para `types.GroupServer`, `types.BroadcastServer` (inclui `status@broadcast`), `types.NewsletterServer`
  - `func MessageData(evt *events.Message, contact func(types.JID) protocol.Contact) (protocol.MessageData, error)` → `Message` = `protojson.Marshal(evt.Message)`; `From`/`To` conforme `IsFromMe`; `QuotedMessageID` de `ContextInfo.StanzaID` (texto estendido e mídias); `MessageID = evt.Info.ID`
  - `func MessageKind(evt *events.Message, history bool) string` → `message.history` se `history`; senão `message.sent` se `IsFromMe`; senão `message.received`
  - `func StatusData(evt *events.Receipt, contact func(types.JID) protocol.Contact) (protocol.StatusData, bool)` → só `types.ReceiptTypeDelivered` (`""`) → `delivered` e `types.ReceiptTypeRead` → `read`; outros → falso
  - `func WithinHistoryWindow(ts, now time.Time) bool` → `now.Sub(ts) <= 30*24h`
- Produces (`session.go`):
  - `type Emitter interface { Emit(connectionID, kind string, data any) }`
  - `type Gateway interface { Call(ctx context.Context, req protocol.Envelope) (protocol.Envelope, error) }` (usado para `upload_url` e `pair_check`)
  - `type QRSink interface { ShowQR(connectionID, code string); SetStatus(connectionID, status string) }`
  - `type Session struct`; `func Open(ctx context.Context, dir, connectionID string, em Emitter, gw Gateway, qr QRSink) (*Session, error)` → `sqlstore.New(ctx, "sqlite", "file:<dir>/wa.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)", log)`, `GetFirstDevice`; antes de criar clientes: `store.SetOSInfo("FreeWhatsapp", …)`, `store.DeviceProps.HistorySyncConfig.FullSyncDaysLimit = proto.Uint32(30)` e `GetLatestVersion` + `SetWAVersion` (falha → loga e segue com a versão embutida)
  - `func (s *Session) Start(ctx context.Context) error` → sem pareamento: `GetQRChannel` → `QRSink.ShowQR` a cada código + emite `connection.status waiting_qr`; `PairSuccess` → `pair_check` com o JID; `OK:false` → `Logout` + emite `number_mismatch`; `Connected` → emite `connected` com o JID; `LoggedOut` → emite `logged_out` e reabre o fluxo de QR; `Message` (não `Ignored`) → mídia: `Download`, depois `upload_url`, depois `PUT` → `MediaRef{ObjectKey, MimeType, FileName, Size}` → `Emit(kind, MessageData)`; `Receipt` → `StatusData`; `HistorySync` → para cada mensagem de conversa não ignorada, `ParseWebMessage`, filtro `WithinHistoryWindow` e `Emit(message.history)`
  - Função `contact` da sessão: a partir do JID (PN ou LID), preenche `Phone` e `LID` usando `MessageSource.SenderAlt`/`RecipientAlt` quando presentes e, se não, `cli.Store.LIDs` (`GetPNForLID`/`GetLIDForPN`); `PushName` vem de `Info.PushName` (remetente) ou de `cli.Store.Contacts.GetContact`.
  - `func (s *Session) Status() string` (último status emitido, para reenviar em `OnConnected`)
  - `SendText(ctx, protocol.SendText) (protocol.SendResult, error)`, `SendMedia(ctx, protocol.SendMedia) (protocol.SendResult, error)` (baixa a URL com limite de 100 MB, `Upload`, monta a mensagem pelo Kind; áudio com `PTT: true`), `CheckNumber(ctx, protocol.CheckNumber) (protocol.CheckNumberResult, error)` (via `IsOnWhatsApp("+"+phone)`); os envios também resolvem o destino via `IsOnWhatsApp` e devolvem um `*protocol.Error` com `not_on_whatsapp` quando o número não existe
  - `Logout(ctx) error`, `Close()`
- [ ] **Step 1: Write the failing tests** (`mapping_test.go`, eventos montados à mão):
  - `TestIgnoredChats` (Review Focus 5): `123@g.us`, `status@broadcast`, `x@newsletter` → verdadeiro; `5511…@s.whatsapp.net` e `123@lid` → falso.
  - `TestMessageDataText`: `events.Message` com `Conversation: "oi"`, recebida → `MessageKind == "message.received"`; o JSON de `Message` contém `"conversation":"oi"`; `From.Phone` vem da função `contact`.
  - `TestMessageDataQuoted`: `ExtendedTextMessage.ContextInfo.StanzaID = "Q1"` → `QuotedMessageID == "Q1"`.
  - `TestKindFromMeAndHistory`: `IsFromMe` → `message.sent`; `history=true` → `message.history`.
  - `TestStatusData`: `ReceiptTypeRead` → `read`; `ReceiptTypeRetry` → falso.
  - `TestHistoryWindow`: 29 dias → verdadeiro; 31 → falso.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement** `mapping.go` e `session.go`. A sessão não tem teste automatizado (depende de um WhatsApp real) e é coberta pelo checklist manual da Task 21.
- [ ] **Step 4: Run** `go test ./agent/wa/ && GOOS=windows CGO_ENABLED=0 go build ./agent/...` → PASS.
- [ ] **Step 5: Commit** `feat(agent): whatsmeow session and event mapping`

---

### Task 17: Agente — página local de QR

**Files:**
- Create: `agent/qrpage/qrpage.go`
- Test: `agent/qrpage/qrpage_test.go`

**Interfaces:**
- Produces: `type Page struct`; `func Start(open func(url string) error) (*Page, error)` → escuta em `127.0.0.1:0`, com prefixo secreto aleatório `/<16 bytes hex>/`; `func (p *Page) URL() string`; `func (p *Page) ShowQR(connectionID, code string)` (implementa `wa.QRSink`; no primeiro QR pendente, chama `open(URL())`); `func (p *Page) SetStatus(connectionID, status string)`; `func OpenBrowser(url string) error` (`open` / `xdg-open` / `rundll32 url.dll,FileProtocolHandler`). Rotas sob o prefixo: `GET /` (HTML que consulta `state.json` a cada 2 s e mostra uma imagem por conexão em `waiting_qr`), `GET /state.json` (`[{connection_id,status}]`, **sem o código**), `GET /qr/{connectionID}.png` (gera o PNG na hora com `go-qrcode`).
- [ ] **Step 1: Write the failing tests**:
  - `TestSecretPrefixRequired`: GET `http://127.0.0.1:<porta>/state.json` sem o prefixo → 404.
  - `TestQRServedAndOpenedOnce`: `ShowQR("c1","code1")` 2× → `open` chamado 1×; `/qr/c1.png` → 200 `image/png`; `state.json` não contém `code1`.
  - `TestConnectedHidesQR`: `SetStatus("c1","connected")` → `/qr/c1.png` → 404.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(agent): local QR page`

---

### Task 18: Agente — gerenciador de conexões e inbox de tokens

**Files:**
- Create: `agent/manager/manager.go`
- Test: `agent/manager/manager_test.go`

**Interfaces:**
- Consumes: `paths.Paths`, `outbox.Outbox`, `link.Handler`, `wa.Emitter`, `wa.Gateway`, `protocol.*`
- Produces:
  - `type WA interface { Start(ctx context.Context) error; Status() string; SendText(context.Context, protocol.SendText) (protocol.SendResult, error); SendMedia(context.Context, protocol.SendMedia) (protocol.SendResult, error); CheckNumber(context.Context, protocol.CheckNumber) (protocol.CheckNumberResult, error); Logout(context.Context) error; Close() }`
  - `type Opener func(ctx context.Context, dir, connectionID string) (WA, error)` (em produção: um adaptador sobre `wa.Open`)
  - `type Manager struct`; `func New(p paths.Paths, ob *outbox.Outbox, gw wa.Gateway, open Opener, notify func(), onEmpty func()) *Manager` (`notify` = `link.Notify`; `onEmpty` = desinstalar e sair)
  - `LoadAll(ctx) error` → abre e inicia uma sessão por subpasta de `ConnectionsDir`
  - `IDs() []string` (para o `Hello.Connections`)
  - `Add(ctx context.Context, token string) (string, error)` → `gw.Call(enroll)` → cria a pasta → abre → inicia
  - `WatchInbox(ctx context.Context)` → a cada 2 s, para cada arquivo em `Inbox` (nome = token): `Add` e apaga o arquivo; erro → renomeia para `<token>.failed`
  - Implementa `link.Handler`: `HandleRequest` despacha `send_text`/`send_media`/`check_number` para a sessão do `connection_id` (desconhecida → `unknown_connection`); `HandleRevoked(ids)` → para cada um: `Logout` (melhor esforço), `Close`, `os.RemoveAll(dir)`, `outbox.DeleteConnection`; nenhuma restante → `onEmpty()`; `OnConnected` → `Emit(connection.status, Status())` de cada sessão; `HandleUpdateCheck` → chama o callback definido por `SetUpdateTrigger(func())`
  - Implementa `wa.Emitter`: `Emit` → `outbox.Append` + `notify()`
- [ ] **Step 1: Write the failing tests** (`WA` e `Gateway` fakes, `t.TempDir()`):
  - `TestAddViaInbox`: arquivo `Inbox/<tok>` → em até 3 s o Gateway fake recebe `enroll{Token:tok}` e devolve `c9` → a pasta `connections/c9` existe e o arquivo do inbox sumiu.
  - `TestRequestRouting`: duas sessões, `send_text` com `connection_id: c2` → só a fake c2 recebe; `c404` → erro `unknown_connection`.
  - `TestRevokeWipes`: `HandleRevoked([c1])` → `Logout` chamado, pasta apagada, eventos de c1 sumiram do outbox; revogar a última → `onEmpty` chamado.
  - `TestOnConnectedReemitsStatus`: sessão com `Status() == "connected"` → `OnConnected` → outbox com 1 evento `connection.status`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(agent): multi-connection manager and token inbox`

---

### Task 19: Agente — instalação como serviço do usuário

**Files:**
- Create: `agent/service/service.go`
- Test: `agent/service/service_test.go`

**Interfaces:**
- Produces:
  - `type Spec struct { Exec string; Args []string; LogPath string }`
  - Constantes: `LaunchdLabel = "com.freewhatsapp.agent"`, `SystemdUnitName = "freewhatsapp-agent.service"`, `WindowsTaskName = "FreeWhatsapp Agent"`
  - Funções puras: `func LaunchdPlist(s Spec) []byte` (`RunAtLoad` e `KeepAlive` verdadeiros, `StandardOutPath`/`StandardErrorPath` = LogPath), `func SystemdUnit(s Spec) []byte` (`Restart=always`, `RestartSec=5`, `WantedBy=default.target`), `func SchtasksXML(s Spec) []byte` (UTF-16LE com BOM, `LogonTrigger` do usuário atual, `RestartOnFailure` intervalo `PT1M` count 999, `ExecutionTimeLimit` `PT0S`, `MultipleInstancesPolicy` `IgnoreNew`)
  - `func Install(s Spec) error` → por `runtime.GOOS`: grava `~/Library/LaunchAgents/<label>.plist` + `launchctl bootstrap gui/<uid>` (antes `bootout`, ignorando erro); grava `~/.config/systemd/user/<unit>` + `systemctl --user daemon-reload` + `enable --now`; grava o XML num temporário + `schtasks /Create /F /TN <name> /XML <file>` + `schtasks /Run /TN <name>`
  - `func Uninstall() error` → o inverso, ignorando "não encontrado"
- [ ] **Step 1: Write the failing tests** (só as funções puras):
  - `TestLaunchdPlist`: contém `<key>KeepAlive</key>`, `<true/>`, o `Exec` e cada arg em `<string>`.
  - `TestSystemdUnit`: contém `Restart=always` e `ExecStart=<exec> run`.
  - `TestSchtasksXML`: começa com o BOM `FF FE`; decodificado contém `<LogonTrigger>`, `<Count>999</Count>` e `<Interval>PT1M</Interval>`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS; `GOOS=windows`/`darwin`/`linux` `go vet ./agent/service/` sem erro.
- [ ] **Step 5: Commit** `feat(agent): per-user service installation`

---

### Task 20: Agente — auto-update com health check e rollback

**Files:**
- Create: `agent/update/update.go`
- Test: `agent/update/update_test.go`

**Interfaces:**
- Consumes: `paths.Paths`, `golang.org/x/mod/semver`, `github.com/minio/selfupdate`
- Produces:
  - `var Version = "v0.0.0-dev"` e `var PublicKeyB64 = ""` (preenchidos via `-ldflags -X`)
  - `type Asset struct { URL string \`json:"url"\`; SHA256 string \`json:"sha256"\`; Sig string \`json:"sig"\` }` (`Sig` = base64 da assinatura ed25519 sobre os bytes do binário)
  - `type Manifest struct { Version string \`json:"version"\`; Rollout int \`json:"rollout"\`; Assets map[string]Asset \`json:"assets"\` }` (chave `"<goos>-<goarch>"`)
  - `func Fetch(ctx context.Context, url string) (Manifest, error)`
  - `func Eligible(m Manifest, current, deviceID string) bool` → `semver.Compare(m.Version, current) > 0` e `bucket(deviceID) < m.Rollout`, onde `bucket` = primeiros 2 bytes de `sha256(deviceID)` mod 100
  - `func Verify(pub ed25519.PublicKey, bin []byte, a Asset) error` → confere sha256 e assinatura; qualquer falha → erro, sem aplicar
  - `func Apply(bin []byte, target string) error` → `selfupdate.Apply` com `TargetPath: target`, `OldSavePath: target+".old"`
  - `type Marker struct { From, To string; Started time.Time; Schemas map[string]int }` gravado em `paths.UpdateMarker`; `func Prepare(p paths.Paths, from, to string) error` → copia cada `connections/*/wa.db` para `Backup/<from>/<id>.db`, registra a `MAX(version)` de `whatsmeow_version` de cada um e grava o marker
  - `func HealthCheck(ctx context.Context, p paths.Paths, connected func() bool, timeout time.Duration) (rolledBack bool, err error)` → sem marker: no-op. Conectou dentro do `timeout` (2 min em produção) → apaga o marker, o `.old` e o backup. Não conectou → restaura o `.old` sobre o `Bin`, restaura só os bancos cujo `whatsmeow_version` atual difere do registrado, apaga o marker e retorna `true` (o chamador sai com código 1 para o SO reiniciar a versão antiga).
  - `func Loop(ctx context.Context, manifestURL, deviceID string, p paths.Paths, trigger <-chan struct{}, interval time.Duration, restart func())` → a cada `interval` (6 h) ou `trigger`: `Fetch`, depois `Eligible`, download, `Verify`, `Prepare`, `Apply` e `restart()`
- [ ] **Step 1: Write the failing tests**:
  - `TestVerifyRejectsTampered`: chave gerada no teste; binário assinado → nil; um byte trocado → erro; assinatura de outra chave → erro.
  - `TestEligible`: versão igual → falso; maior com `Rollout: 100` → verdadeiro; `Rollout: 0` → falso; o mesmo deviceID dá sempre o mesmo resultado.
  - `TestApplyKeepsOld`: alvo temporário com `"v1"` → `Apply([]byte("v2"), alvo)` → alvo = `"v2"` e `alvo.old` = `"v1"`.
  - `TestHealthRollbackRestoresOnlyChangedSchema`: duas pastas de conexão com SQLite contendo `whatsmeow_version(version int)` = 5; `Prepare`; o banco A passa a 6 e o B continua 5 (os dois com uma linha nova numa tabela `x`); `HealthCheck` com `connected` sempre falso e timeout de 50 ms → `rolledBack`; A restaurado (sem a linha nova); B **mantido** (com a linha nova); o `Bin` voltou ao conteúdo do `.old`.
  - `TestHealthSuccessCleansUp`: `connected` verdadeiro → marker, `.old` e backup apagados.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(agent): signed self-update with health check and rollback`

---

### Task 21: Ferramenta de release, `main` do agente e verificação ponta a ponta

**Files:**
- Create: `tools/release/main.go`, `agent/cmd/agent/main.go`, `docs/e2e-fase1.md`
- Test: `tools/release/main_test.go`

**Interfaces:**
- Consumes: `update.Verify`, `update.Manifest`, todos os pacotes do agente
- Produces (`tools/release`):
  - `go run ./tools/release keygen -out keys` → `keys/update.key` (seed ed25519 em base64, 0600) e `keys/update.pub` (base64)
  - `go run ./tools/release build -version vX.Y.Z -gateway http://localhost:8080 -key keys/update.key -out dist` → compila `./agent/cmd/agent` para os 6 alvos com `CGO_ENABLED=0` e `-ldflags "-s -w -X freewhatsapp/agent/update.Version=<v> -X freewhatsapp/agent/update.PublicKeyB64=<pub> -X main.gatewayURL=<gateway>"`, gerando `dist/freewhatsapp-agent-<os>-<arch>[.exe]`; escreve `dist/manifest.json` com `rollout: 100`, `url = <gateway>/updates/files/<nome>`, sha256 e assinatura
  - `func signManifest(priv ed25519.PrivateKey, version, gateway string, files map[string][]byte /*chave os-arch*/) update.Manifest` (testável)
- Produces (`agent/cmd/agent`):
  - `var gatewayURL = "http://localhost:8080"` (sobrescrito via ldflags)
  - Sem argumentos e com `paths.TokenFromExecutable(os.Args[0])` → equivale a `install <token>`
  - `install <token>`: sem `State` → `POST <gatewayURL>/agent/enroll` (410 → mensagem "link expirado ou já usado" e sai com código 1), salva o `State`, copia o executável para `Paths.Bin`, cria a pasta da conexão, `service.Install(Spec{Exec: Bin, Args: ["run"], LogPath: Root/agent.log})`. Com `State` → grava `Inbox/<token>`, garante o serviço instalado e espera até 30 s pela pasta nova em `connections/` (avisa se não aparecer).
  - `run`: carrega `State` (ausente → sai com código 1); abre o outbox; `qrpage.Start(qrpage.OpenBrowser)`; cria o `Manager` (o `Opener` adapta `wa.Open` com a página como `QRSink`); cria o `Link` (o hello usa `Manager.IDs()`, `update.Version` e o SO); `go link.Run`; `update.HealthCheck(ctx, paths, link.Connected, 2*time.Minute)` numa goroutine (rollback → `os.Exit(1)`); `Manager.LoadAll`; `go WatchInbox`; `go update.Loop(…, gatewayURL+"/updates/manifest.json", …, 6*time.Hour, restart = os.Exit(0))`; espera um sinal.
  - `uninstall`: `service.Uninstall()` e apaga o `Root`.
  - `onEmpty` do Manager = `uninstall` seguido de saída.
- [ ] **Step 1: Write the failing test** `TestSignedManifestVerifies`: `signManifest` com uma chave de teste e `files{"linux-amd64": []byte("bin")}` → `update.Verify(pub, []byte("bin"), m.Assets["linux-amd64"]) == nil`; a URL termina em `/updates/files/freewhatsapp-agent-linux-amd64`; o asset de Windows termina em `.exe`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement** `tools/release` e `agent/cmd/agent`.
- [ ] **Step 4: Run** `go test ./... && go run ./tools/release keygen -out keys && go run ./tools/release build -version v0.1.0 -gateway http://localhost:8080 -key keys/update.key -out dist` → PASS, 6 binários em `dist/` mais `manifest.json`.
- [ ] **Step 5: Escrever `docs/e2e-fase1.md` e executar o checklist manual** (critério da fase 1, spec §9). Cada item marca o resultado observado:
  1. `make up`, `make gateway`, `create-account` com `--webhook` apontando para um receptor local (`python3 -m http.server` não serve; usar `nc -lk 9999` ou um mini servidor Go em `tools/` que só imprime).
  2. Painel: login → criar conexão "teste" → copiar o comando do instalador → rodar → a página local de QR abre no navegador.
  3. Ler o QR com um celular de teste → o painel mostra `connected` e o webhook recebe `connection.status connected`.
  4. Mandar "oi" do outro celular → webhook `message.received` com `"conversation":"oi"` e cabeçalho de assinatura válido. Mandar uma foto → `data.media.url` abre a imagem.
  5. `POST /v1/connections/{id}/messages` com texto → chega no celular. Número sem o 9º dígito → também chega.
  6. Parar o gateway, mandar 2 mensagens, subir o gateway → as 2 chegam no webhook (outbox), sem duplicar.
  7. Parar o agente (matar o processo) → o serviço do SO o reinicia; mantido parado por > 2 min → webhook `offline`.
  8. Update: `build -version v0.1.1` → `update_check` (ou esperar o loop) → o agente troca de versão (`hello` com v0.1.1). Build de uma v0.1.2 que sai na hora → rollback para v0.1.1 em ~2 min.
  9. Revogar no painel → o celular perde o dispositivo vinculado e a pasta da conexão some.
  10. Segunda conexão na mesma máquina via o novo link → as duas recebem mensagens.
- [ ] **Step 6: Commit** `feat: release tool, agent entrypoint and e2e checklist`
