# FreeWhatsapp — desenho

Data: 2026-12-16 · Status: aguardando aprovação

Decisões marcadas com *(decisão do Claude)* foram propostas sem confirmação explícita; o resto foi decidido pelo dono do projeto.

## 1. Intenção

Ponte entre o WhatsApp de uma empresa e um CRM, usando o protocolo não oficial do WhatsApp Web (biblioteca [whatsmeow](https://github.com/tulir/whatsmeow)). O WhatsApp roda **na máquina do cliente** (computador do atendente), como um dispositivo vinculado, e um gateway na nuvem expõe tudo para o CRM via webhooks + API.

Primeiro consumidor: o CRM **Datacrazy** (integração planejada depois, fora deste projeto). O `messaging` do Datacrazy já integra uazapi, Evolution API, Z-API e WhatsApp Cloud como módulos; o FreeWhatsapp seria mais um. Deve ser genérico o bastante para outros CRMs.

Por que rodar na máquina do cliente e não num servidor: cada número usa o IP e a máquina do próprio cliente (uso parecido com o normal), e não há infraestrutura por número do nosso lado.

## 2. Objetivos, não-objetivos, anti-objetivos

**Objetivos**
- Integrador (ex.: Datacrazy) cria uma conexão e recebe um link de instalador para mandar ao seu cliente.
- O cliente instala, lê o QR no celular, e a partir daí o CRM recebe eventos por webhook e envia mensagens pela API.
- O agente roda em background no macOS, Windows e Linux, sobe sozinho no login e **se atualiza sozinho**.
- Uma máquina pode ter **várias conexões** (vários números). *(decisão do Claude)*
- O integrador vê o estado de cada conexão e pode revogá-la.
- **Primeira fase: tudo testável localmente**, sem certificados de assinatura de código.
- Escala não trivial: gateway com **várias instâncias** desde o desenho.

**Não-objetivos (v1)**
- Cadastro público, cobrança, planos (contas são criadas por nós).
- Guardar histórico de mensagens no gateway.
- API oficial do WhatsApp (Cloud API).
- **Grupos** (só conversas individuais na v1). *(decisão do Claude)*
- Chamadas de voz/vídeo, status/stories.
- Ícone na bandeja/menu do sistema, UI rica no agente.
- Assinatura de código (Apple/Windows) na primeira fase — vem antes de distribuir para clientes reais.

**Anti-objetivos (seria fracasso mesmo funcionando)**
- O QR de pareamento trafegar pela internet ou aparecer no site.
- Perder mensagem recebida porque o gateway estava fora (deploy, queda de rede).
- O gateway acumular dados pessoais além do necessário para entregar o evento (LGPD).
- Um instalador vazado permitir sequestrar uma conexão já ativada.
- Mensagem enviada pelo CRM sair horas depois porque ficou presa numa fila.
- Protocolo agente ↔ gateway divergente entre os dois lados.
- Auto-update que aceite binário não assinado por nós.

## 3. Restrições

- whatsmeow é não oficial: viola os Termos do WhatsApp, há risco de banimento, e mudanças do lado do WhatsApp podem quebrar até atualizarmos.
- Máquina do cliente desligada/dormindo = conexão offline. Fora do nosso controle; precisa ficar visível.
- Cada número aceita até 4 dispositivos vinculados; o agente ocupa um.
- Sem certificados hoje. Primeira fase roda com binários não assinados compilados localmente (macOS só bloqueia arquivos baixados com quarentena; Windows mostra SmartScreen). Antes de distribuir: Apple Developer Program (Developer ID + notarização) e, no Windows, Azure Trusted Signing ou certificado OV.
- Instalação **por usuário, sem admin**, para o agente conseguir se autoatualizar.
- Testado em spike: whatsmeow + SQLite em Go puro (`modernc.org/sqlite`, `CGO_ENABLED=0`) compila para linux/darwin/windows × amd64/arm64; o servidor do WhatsApp aceita a conexão normalmente.
- Infra que o time já opera (Datacrazy): Kafka, Redis, RabbitMQ, Postgres.

## 4. Abordagens consideradas

### Onde roda o whatsmeow
| Opção | Trade-off | Escolha |
|---|---|---|
| Extensão do Chrome usando a aba do WhatsApp Web (wa-js) | Instalação fácil; depende de JS interno do WhatsApp (quebra muito), aba aberta, projetos existentes pouco mantidos | não |
| Extensão do Chrome com whatsmeow em WASM (POC feita) | Não depende da aba; store próprio para manter, `.wasm` de 26 MB, ciclo de vida frágil no Chrome | não |
| **Serviço nativo do SO com whatsmeow** | Mais estável, store oficial (SQLite), ciclo de vida pelo SO; exige instalador, assinatura e auto-update próprio | **escolhida** |

### Quem cria conexões
| Opção | Trade-off | Escolha |
|---|---|---|
| **A. Integrador cria para os clientes dele** | Painel para poucas contas, sem cadastro/cobrança; mesma estrutura conta → conexões | **escolhida** |
| B. Cada empresa se cadastra (SaaS) | Cadastro, senha, cobrança, isolamento | não (possível depois sem refazer) |

### O que o gateway guarda
| Opção | Trade-off | Escolha |
|---|---|---|
| **A. Só repassa** (mídia via storage com link temporário) | Simples, mínimo de dado pessoal; o CRM é dono do histórico | **escolhida** |
| B. Guarda histórico consultável | Duplica dados e aumenta responsabilidade LGPD | não |

### Stack
| Opção | Trade-off | Escolha |
|---|---|---|
| **1. Tudo em Go, monorepo** (painel renderizado pelo gateway) | Uma linguagem, protocolo definido uma vez; painel visualmente simples | **escolhida** |
| 2. Agente + gateway em Go, site em Next.js | Painel mais rico; dois deploys e API de admin a mais | não (dá para migrar só o painel depois) |
| 3. Gateway em NestJS | Stack do Datacrazy; protocolo duplicado em Go e TS | não |

### Fila / roteamento
| Opção | Trade-off | Escolha |
|---|---|---|
| Kafka | Retry com espera exige tópicos extras; CRM lento trava a partição; ruim para pedido/resposta | não |
| RabbitMQ | Bom para retry de webhooks; precisa de outra peça para saber onde cada agente está | não |
| **Redis** (asynq + pub/sub) | Resolve retry de webhooks e roteamento entre instâncias com uma peça; exige persistência AOF | **escolhida** |

## 5. Visão geral

```
 Máquina do cliente                          Nuvem
┌─────────────────────────┐   WSS (443)   ┌───────────────────────────────┐   webhooks   ┌──────┐
│ agent (Go, background)  │──────────────►│ gateway (Go) × N instâncias   │─────────────►│ CRM  │
│  whatsmeow + SQLite     │◄──────────────│  WS dos agentes · API do CRM  │◄─────────────│      │
│  N conexões por máquina │  req/resp +   │  painel web                   │   API REST   └──────┘
│  fila local de eventos  │  eventos      └──────┬──────────┬─────────────┘
│  auto-update · QR local │                      │          │
└───────────┬─────────────┘               Postgres     Redis (asynq + pub/sub + presença)
            │ upload de mídia (URL pré-assinada)        storage S3
            └────────────────────────────────────────►
```

Repositório `~/Developer/FreeWhatsapp`, um `go.mod` na raiz *(decisão do Claude)*:
```
agent/      background no SO: whatsmeow, conexão com gateway, auto-update, instalação
gateway/    servidor: WS dos agentes, API do CRM, webhooks, painel
protocol/   tipos das mensagens agente ↔ gateway (compartilhado pelos dois)
docs/
```
Ambiente local: `docker compose` com Postgres, Redis e MinIO (S3).

## 6. Protocolo agente ↔ gateway (`protocol/`)

- WebSocket sobre TLS, iniciado **pelo agente** (só precisa de saída 443). Uma conexão WebSocket por máquina, multiplexando todas as conexões de WhatsApp dela.
- JSON com envelope `{ "id", "type", "connection_id", "payload" }`.
  - **Requisição/resposta** (correlacionadas por `id`), nos dois sentidos.
  - **Eventos** agente → gateway, cada um com `event_id` único e `seq` crescente por conexão.
- **Fila local de eventos (outbox)** *(decisão do Claude)*: o agente grava cada evento num SQLite local antes de mandar e só apaga quando o gateway responde `ack` (depois de enfileirar o webhook). Reconectou → reenvia o que não teve ack. O gateway deduplica por `event_id`. Assim, deploy ou queda do gateway não perde mensagem. Conteúdo fica no disco do cliente só até o ack.
- Handshake: credencial do dispositivo, versão do agente, versão do protocolo, SO/arquitetura, lista de conexões que a máquina hospeda. Credencial inválida ou revogada → gateway responde `revoked` e o agente apaga os dados daquela conexão.
- Compatibilidade: o gateway aceita a versão atual e a anterior do protocolo; campos novos são opcionais. *(decisão do Claude)*
- Keepalive: ping a cada ~25 s; reconexão com backoff exponencial + jitter.

Tipos iniciais:
| Direção | Tipo | Uso |
|---|---|---|
| gw → agent | `send_text`, `send_media` | enviar mensagem (`send_media` traz URL de onde baixar o arquivo) |
| gw → agent | `check_number` | número tem WhatsApp? retorna JID canônico (resolve 9º dígito BR) |
| gw → agent | `revoke` | logout no WhatsApp, apagar dados locais da conexão |
| gw → agent | `update_check` | forçar checagem de atualização |
| agent → gw | `enroll` (req) | adicionar uma nova conexão a esta máquina (ver §7) |
| agent → gw | `upload_url` (req) | URL pré-assinada para subir mídia recebida |
| agent → gw | `event` | mensagem, status, estado da conexão (com `ack` do gateway) |

## 7. Agente (`agent/`)

**Instalação e ciclo de vida** (por usuário, sem admin)
| SO | Pasta | Inicialização / reinício |
|---|---|---|
| macOS | `~/Library/Application Support/FreeWhatsapp` | LaunchAgent com `KeepAlive` |
| Linux | `~/.local/share/freewhatsapp` | unit `systemd --user`, `Restart=always` |
| Windows | `%LOCALAPPDATA%\FreeWhatsapp` | Tarefa Agendada "ao fazer logon" com reinício em falha (Serviço do Windows exigiria admin) |

Um processo por máquina/usuário; cada conexão tem sua subpasta (`connections/<connection_id>/`, com o SQLite do whatsmeow) e seu próprio cliente whatsmeow. *(decisão do Claude)*

**Ativação (o ID no instalador)** *(decisão do Claude)*
- O binário/instalador é **o mesmo para todos**. O token de ativação vai **no nome do arquivo** baixado (`FreeWhatsapp-Setup-<token>.exe` / `.pkg`; Linux: `curl …/i/<token>/install.sh | sh`). Fallback: pede o código se o nome foi alterado.
- Primeira instalação na máquina: troca o token por uma **credencial de dispositivo** (256 bits aleatórios) e cria a primeira conexão.
- Instalador de outra conexão numa máquina que já tem o agente: não reinstala; entrega o token ao agente existente, que faz `enroll` e adiciona a conexão.
- Token é de **uso único** e expira (ex.: 7 dias). Instalador vazado depois da ativação não serve para nada.
- Credencial guardada em arquivo com permissão só do usuário (keychain do SO fica para depois).

**Reinstalação e troca de número** *(decisão do Claude)*
- PC novo / formatado / reinstalado: o integrador clica **"gerar novo instalador"** na mesma conexão (mesmo ID para o CRM); a credencial antiga é invalidada.
- A conexão fica **presa ao primeiro número pareado**. Parear outro número → estado `number_mismatch`, pareamento recusado (logout imediato).

**Pareamento (QR)**
- Quando uma conexão precisa de QR, o agente sobe uma página em `127.0.0.1:<porta aleatória>` e abre no navegador padrão, com o QR e o estado. O QR **nunca sai da máquina**. O gateway só recebe o estado `waiting_qr`.

**WhatsApp**
- whatsmeow com `sqlstore` + `modernc.org/sqlite` (sem cgo).
- Na inicialização: `whatsmeow.GetLatestVersion()` + `store.SetWAVersion()`.
- Histórico ao parear: limitado a **30 dias** e enviado como `message.history`. *(decisão do Claude)*
- Mensagens acumuladas com o PC desligado chegam como `message.received` normal.
- Mídia recebida: agente baixa/decifra, pede `upload_url`, sobe direto no storage (nunca tem credencial do S3).

**Auto-update**
- A cada ~6 h e quando o gateway mandar `update_check`: busca `manifest.json` (versão, URL, sha256, assinatura **ed25519** por SO/arquitetura). Chave pública embutida.
- Baixa, verifica sha256 + assinatura, troca o executável (`minio/selfupdate`; no Windows renomeia o atual para `.old`), sai para o SO reiniciar.
- Health check: se a versão nova não conectar ao gateway em ~2 min, volta para o `.old`.
- Banco: o backup do SQLite só é restaurado no rollback **se a versão nova mudou o schema** — restaurar sempre pode retroceder o estado de criptografia e quebrar a decifragem. *(decisão do Claude)*
- Campo `rollout` (%) no manifest para liberar gradualmente.
- Na primeira fase o manifest é servido pelo gateway local e assinado com uma chave ed25519 gerada localmente.

**Revogação**: logout no WhatsApp (libera a vaga de dispositivo) e apaga os dados da conexão. Se for a última conexão da máquina, remove o agente.

## 8. Gateway (`gateway/`)

Go (`net/http`, `coder/websocket`), Postgres, Redis, storage S3-compatível. Sem estado próprio além dos WebSockets abertos; **N instâncias** atrás de um balanceador.

**Redis**
- **Presença/roteamento**: chave `agent:<device_id> → <instância>` com TTL renovado pelo keepalive. Pedido da API que chega numa instância sem o agente → publica no canal da instância dona (pub/sub) e espera a resposta por um canal de retorno.
- **Webhooks**: fila [asynq](https://github.com/hibiken/asynq) com retry e espera crescente por até 24 h; depois descarta e registra.
- Persistência **AOF ligada** (a fila não pode sumir num restart).

**Postgres**
- `accounts`: nome, hash da chave de API, URL de webhook, segredo do webhook.
- `users`: login do painel (email + senha), pertencem a uma conta; papel `superadmin` gerencia contas.
- `devices`: máquina do agente — hash da credencial, versão, SO, último contato.
- `connections`: conta, dispositivo, nome, estado, JID pareado (trava), hash do token de ativação + expiração + usado_em.
- `processed_events`: `event_id` recentes para deduplicar (limpeza periódica).
- Nenhum conteúdo de mensagem no Postgres.

**API para o CRM** (REST, `Authorization: Bearer <api_key>`)
| Método | Rota | Descrição |
|---|---|---|
| POST | `/v1/connections` | cria conexão; retorna id + link do instalador |
| GET | `/v1/connections`, `/v1/connections/{id}` | lista / estado |
| POST | `/v1/connections/{id}/installer` | gera novo instalador (invalida o anterior) |
| DELETE | `/v1/connections/{id}` | revoga |
| POST | `/v1/connections/{id}/messages` | envia texto ou mídia (mídia por URL) |
| POST | `/v1/connections/{id}/check-number` | verifica número |

- Envio **síncrono**: o gateway repassa ao agente e espera a resposta (timeout ~30 s). **Agente offline → `409 connection_offline` na hora**, sem fila.

**Webhooks** (POST na URL da conta)
- Envelope próprio: `{ "id", "event", "connection_id", "seq", "timestamp", "data" }`; assinatura `HMAC-SHA256` do corpo no header.
- Mensagem em `data`: **estrutura crua do WhatsApp** (`conversation`, `imageMessage`, …, como no protobuf `waE2E.Message`), que é o que os parsers dos provedores existentes no Datacrazy já leem, mais campos normalizados: `from` / `to` com **telefone, LID e nome do perfil**, `message_id`, `from_me`, `quoted_message_id`. *(decisão do Claude — parsers do Datacrazy não foram conferidos)*
- Entrega **pelo menos uma vez** (CRM deduplica pelo `id`). **Sem ordem garantida**; o CRM ordena por `seq`/`timestamp`. *(decisão do Claude)*
- Eventos: `message.received`, `message.sent` (inclui enviadas pelo celular), `message.history`, `message.status` (entregue/lido), `connection.status` (`pending_install`, `waiting_qr`, `connected`, `offline`, `logged_out`, `number_mismatch`, `revoked`).
- `offline`: agente sem WebSocket por mais de ~2 min.
- Mídia: `data.media.url` é link pré-assinado válido por ~24 h; o objeto no storage expira depois disso.

**Tipos de mensagem v1** *(decisão do Claude)*
- Receber: todos os tipos que o whatsmeow entrega (texto, imagem, áudio, vídeo, documento, figurinha, localização, contato, reação, edição, exclusão, resposta); o que não for mapeado vai como `unsupported` com a estrutura crua.
- Enviar: texto, imagem, áudio (como mensagem de voz), vídeo, documento.

**Downloads do instalador**: `/i/<token>` detecta o SO e serve o arquivo com o token no nome; página com os três sistemas.

**Painel** (HTML renderizado no servidor + JS mínimo)
- Login.
- Conexões: lista com estado, criar (mostra link), detalhe, gerar novo instalador, revogar.
- Conta: URL e segredo do webhook, gerar/rotacionar chave de API.
- Superadmin: criar/editar contas e usuários.

## 9. Fases

1. **Local**: tudo roda na máquina do desenvolvedor (`docker compose` + gateway + agente compilado), binários não assinados, manifest de update local. Critério: criar conexão no painel → instalar → ler QR → mensagem chega no webhook → envio pela API → update automático e rollback funcionando.
2. **Distribuição**: certificados (Apple + Windows), CI compilando os 6 alvos, assinando, notarizando e publicando binários + manifest; deploy do gateway.

## 10. Segurança (resumo)

- TLS em tudo. Token de ativação de uso único com expiração; credencial de dispositivo, chaves de API e senhas guardadas só como hash.
- Webhooks assinados (HMAC). Updates assinados (ed25519, chave privada só no CI/na máquina de release).
- Agente nunca tem credencial do storage. QR só local. Revogação apaga os dados da conexão no agente.
- Conteúdo de mensagem só em trânsito: outbox do agente até o ack, fila de webhook até a entrega (máx. 24 h), mídia no storage por ~24 h.

## 11. Deixado para o builder

Ferramenta de migração do banco, roteamento HTTP, cronograma exato de reenvio, visual do painel, formato de log, provedor de CI, alvo de deploy do gateway, formato exato dos instaladores por SO (.pkg/.msi/.exe), texto da página local de QR, formato exato dos campos normalizados no webhook.
