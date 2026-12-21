# MeuZap: troca de nome, landing page e documentação

Data: 2026-12-16. Design curto (mudança pequena).

## Por quê

Quem vai ler é o **desenvolvedor do CRM que vai integrar**. As docs são o principal; a landing só explica em uma
tela o que é e leva para as docs. O nome muda de FreeWhatsapp para **MeuZap** (evita usar a marca WhatsApp no nome).

## Abordagens

- **A. Páginas servidas pelo próprio gateway** (escolhida pelo usuário): `/` = landing, `/docs` = documentação,
  HTML embutido no binário como o painel. Mesmo endereço da API, muda junto com o código, nenhuma ferramenta nova.
  Custo: HTML escrito à mão, sem busca.
- B. Site de docs separado (Starlight/Docusaurus): busca e visual prontos, mas traz Node e deploy separado.
- C. OpenAPI + referência gerada (Scalar/Redoc): "testar na página" e import no Postman, mas exige manter o
  `openapi.yaml` e ainda precisa de um guia à parte. Fica para quando a API crescer; não joga nada fora da A.

## Parte 1: troca de nome (antes das docs)

Para as docs não mostrarem nomes que vão mudar. Tudo que é visível passa a MeuZap:
módulo Go `freewhatsapp` → `meuzap`; cabeçalho `X-FreeWhatsapp-Signature` → `X-MeuZap-Signature`; instalador
`FreeWhatsapp-Setup-<token>.exe` → `MeuZap-Setup-<token>.exe`; binário `freewhatsapp-agent` → `meuzap-agent`;
serviço `com.freewhatsapp.agent` / `freewhatsapp-agent.service` / tarefa "FreeWhatsapp Agent" → equivalentes
`meuzap`; pasta de instalação `FreeWhatsapp` → `MeuZap`; variáveis `FREEWHATSAPP_*` → `MEUZAP_*`; títulos do painel;
`docs/e2e-fase1.md`; projeto do docker-compose. Não há agentes instalados em produção, então não há migração.
Fora: renomear a pasta `~/Developer/FreeWhatsapp` (fica com o usuário) e os documentos históricos em
`docs/superpowers/` (registros do que foi decidido).

## Parte 2: landing (`/`)

Hoje `/` redireciona para o painel; passa a ser a landing, pública. Uma tela:
- título e uma frase: o WhatsApp do cliente no seu CRM, por API e webhooks;
- como funciona em 3 passos: criar conexão → cliente instala e lê o QR → mensagens chegam por webhook e saem pela API;
- aviso honesto: integração não oficial, o número pode ser banido pelo WhatsApp, o computador precisa ficar ligado;
- botões "Ler a documentação" e "Entrar no painel".

## Parte 3: documentação (`/docs`)

Uma página com índice lateral e âncoras, pt-BR, exemplos em `curl`:
1. Como funciona (diagrama em texto: CRM ↔ gateway ↔ agente no computador do cliente ↔ WhatsApp).
2. Início rápido: pegar a api_key → criar conexão → mandar o link ao cliente → esperar `connected` → enviar.
3. Autenticação (`Authorization: Bearer`).
4. Conexões e o ciclo de status (`pending_install` … `revoked`), o que cada um significa e o que fazer.
5. Referência das 7 rotas `/v1`: requisição, resposta e erros de cada uma.
6. Webhooks: envelope, os 5 eventos com exemplo real (números trocados por fictícios), verificação da
   assinatura com código em Node e Python, reenvios por ~24 h, deduplicação por `id`, ordem por `seq`,
   URL de mídia que expira em 1 dia.
7. Limites e avisos: mídia até 100 MB, número travado na conexão, histórico de 30 dias, não oficial.

Os exemplos de JSON saem dos tipos em `protocol/` e de eventos reais capturados no teste, não de memória.
Um teste garante que toda rota registrada em `gateway/api` aparece em `/docs`, para a doc não ficar para trás.

## Decidido por mim (corrija se discordar)

- Português, mesmo visual simples do painel (sem framework CSS), uma página só para as docs.
- Exemplos em `curl`; verificação de assinatura em Node e Python (as linguagens mais prováveis num CRM).
- Renomear também o módulo Go, para não sobrar "freewhatsapp" em lugar nenhum do código.

## Fora do escopo

Busca, OpenAPI, versões da doc, cadastro self-service, preços.
