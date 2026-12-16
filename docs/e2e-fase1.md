# FreeWhatsapp fase 1 — verificação ponta a ponta (manual)

Critério de aceite da fase 1 (spec §9). Cada item tem um campo **Resultado** para anotar o que foi observado
(data, versão, OK/FALHOU e detalhes). Nenhum item vem marcado: quem executa preenche.

## Preparação

```sh
make up                                    # Postgres, Redis, MinIO
go run ./tools/release keygen -out keys    # uma vez só; keys/ não vai para o git
go run ./tools/release build -version v0.1.0 -gateway http://localhost:8080 -key keys/update.key -out dist
FW_RELEASES_DIR=$PWD/dist make gateway     # em outro terminal
```

Receptor de webhook local (responde 200 e imprime cabeçalhos e corpo; `python3 -m http.server` não aceita POST,
e `nc -lk 9999` não responde, então o gateway reenviaria cada evento):

```sh
python3 -c '
import http.server
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        b = self.rfile.read(int(self.headers["Content-Length"]))
        print(self.headers.get("X-FreeWhatsapp-Signature"), b.decode(), flush=True)
        self.send_response(200); self.end_headers()
http.server.HTTPServer(("127.0.0.1", 9999), H).serve_forever()'
```

```sh
FW_DATABASE_URL='postgres://postgres:fw@localhost:55432/postgres?sslmode=disable' \
  go run ./gateway/cmd/gateway create-account --name Teste --email voce@exemplo.com --password 'senha-forte' \
  --webhook http://127.0.0.1:9999/hook --superadmin
```

Guarde o `api_key` e o `webhook_secret` impressos. O `webhook_secret` confere `X-FreeWhatsapp-Signature`, que é
`sha256=` + HMAC-SHA256 hex do corpo (também dá para gerar um novo em Painel → Conta).

### Overrides de desenvolvimento do agente

| Variável | Efeito |
|---|---|
| `FREEWHATSAPP_ROOT=<dir>` | usa `<dir>` como pasta de instalação no lugar da pasta padrão do usuário |
| `FREEWHATSAPP_NO_SERVICE=1` | `install` não instala o serviço do SO e `uninstall` não o remove (rode `run` à mão) |

Exemplo sem tocar no serviço da máquina:

```sh
ROOT=$(mktemp -d)
FREEWHATSAPP_ROOT=$ROOT FREEWHATSAPP_NO_SERVICE=1 ./dist/freewhatsapp-agent-darwin-arm64 install <token>
FREEWHATSAPP_ROOT=$ROOT FREEWHATSAPP_NO_SERVICE=1 $ROOT/bin/freewhatsapp-agent run   # imprime qr_page=<url>
```

Sem as variáveis o `install` instala o serviço do usuário (LaunchAgent / systemd --user / Tarefa Agendada) e o
log vai para `<pasta de instalação>/agent.log` (no macOS; no Linux, `journalctl --user -u freewhatsapp-agent`).
O `run` sempre escreve a URL da página de QR no log (`qr_page=...`), para máquinas sem navegador.

## Checklist

1. **Infra e receptor.** `make up`, `make gateway`, `create-account` com `--webhook` apontando para o receptor acima.
   - Resultado:
2. **Instalação.** Painel (`http://localhost:8080/login`) → login → criar conexão "teste" → copiar o comando do
   instalador → rodar no terminal → a página local de QR abre no navegador.
   - Resultado:
3. **Pareamento.** Ler o QR com um celular de teste → o painel mostra `connected` e o webhook recebe
   `connection.status` com `"status":"connected"`.
   - Resultado:
4. **Recebimento.** Mandar "oi" de outro celular → webhook `message.received` com `"conversation":"oi"` e
   assinatura válida. Mandar uma foto → `data.media.url` abre a imagem.
   - Resultado:
5. **Envio.** `curl -X POST localhost:8080/v1/connections/<id>/messages -H "Authorization: Bearer <api_key>" -d '{"type":"text","to":"<número>","text":"teste"}'`
   → chega no celular. Repetir com o número sem o 9º dígito → também chega.
   - Resultado:
6. **Outbox.** Parar o gateway, mandar 2 mensagens para o número conectado, subir o gateway → as 2 chegam no
   webhook, sem duplicar.
   - Resultado:
7. **Reinício e offline.** Matar o processo do agente → o serviço do SO o reinicia. Manter parado por mais de
   2 min (`launchctl bootout gui/$(id -u)/com.freewhatsapp.agent`, `systemctl --user stop freewhatsapp-agent`
   ou `schtasks /End /TN "FreeWhatsapp Agent"`) → webhook `connection.status` `offline`. Religar depois.
   - Resultado:
8. **Update.** `go run ./tools/release build -version v0.1.1 ...` (mesmo `-out dist`) → reiniciar o agente (ou esperar
   ~1 min após o start; depois disso o loop checa a cada 6 h ou ao receber `update_check`) → ele troca de versão; o painel mostra `agent_version`
   v0.1.1. Depois gerar uma v0.1.2 quebrada: temporariamente, em `run` (`agent/cmd/agent/main.go`), logo depois do
   bloco `update.Overdue`, colocar `go func() { time.Sleep(5 * time.Second); os.Exit(1) }()`, rodar o `build`
   com `-version v0.1.2` e desfazer a alteração. O agente instala a v0.1.2 e entra em crash-loop (o serviço do SO
   a reinicia a cada poucos segundos); ela conecta, mas nunca fica 1 min no ar, então o update não é aceito.
   Assim que passam 2 min desde o início do update, o próximo start faz o rollback e o agente volta para v0.1.1
   (painel mostra `agent_version` v0.1.1). A v0.1.2 fica gravada em `update-skip` na pasta de instalação e não é
   reinstalada, mesmo seguindo no manifest; uma v0.1.3 boa gerada depois é instalada normalmente.
   - Windows: confirmar numa máquina Windows real que a Tarefa Agendada reinicia o agente quando ele sai com
     código 1 (rollback) ou 75 (reinício após update); o Agendador de Tarefas pode reiniciar só em falhas de
     inicialização.
   - Resultado:
9. **Revogação.** Revogar a conexão no painel → o celular perde o dispositivo vinculado e a pasta
   `connections/<id>` some. Sendo a última conexão, o agente se desinstala (serviço e pasta de instalação).
   - Resultado:
10. **Segunda conexão.** Criar outra conexão e rodar o novo comando do instalador na mesma máquina (com o agente
    já instalado, o token vai para `inbox/`) → aparece a nova pasta em `connections/`, novo QR; depois de
    pareadas, as duas recebem mensagens.
    - Resultado:

## Limpeza

```sh
./dist/freewhatsapp-agent-<os>-<arch> uninstall   # remove serviço e pasta de instalação
```
