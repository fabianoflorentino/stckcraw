# Cloudflare Worker: gatilho do dashboard

Worker opcional que dispara o workflow `dashboard.yml` usando um cron da Cloudflare, independente do scheduler do GitHub.

```mermaid
flowchart LR
  cf["Cloudflare Cron<br/>seg-sex 10:05-18:05 BRT"] -->|POST workflow_dispatch| gh["GitHub Actions"]
  gh --> snapshot["docs/data/latest.json"]
  snapshot --> pages["GitHub Pages"]
  browser["Navegador"] --> pages
  browser -.->|snapshot velho| brapi["brapi.dev"]
```

O Worker **não gera dados**: ele apenas chama a API do GitHub para iniciar o workflow. O workflow continua sendo o responsável por consultar a brapi e publicar o Pages.

Ele também expõe um proxy público de histórico (`/history?symbol=PETR4`) usado pela busca do site e pelo seletor de períodos do gráfico. O endpoint consulta o Yahoo Chart (v8), valida o ticker, adiciona `.SA` para ativos, aceita `kind=index` para índices, resolve o intervalo por `range` e usa cache de borda.

## Dois Workers, papéis diferentes

| Worker | Papel | URL |
|---|---|---|
| `stckcraw-dispatch` | cron + `workflow_dispatch` | https://stckcraw-dispatch.fabianoflorentino.workers.dev |
| `stckcraw` | espelho estático do `docs/` | https://stckcraw.fabianoflorentino.workers.dev |

O Worker `stckcraw` é **assets-only**: ele serve o site, mas não aceita Cron Triggers. O cron fica no `stckcraw-dispatch`. O site principal continua no GitHub Pages; o `stckcraw` é um espelho opcional.

> **Importante:** o site principal continua no GitHub Pages. O `stckcraw` é um espelho **assets-only** e não aceita Cron Triggers. O cron fica no script `stckcraw-dispatch`; não adicione `[assets]` ao `wrangler.toml` do dispatcher.

**Worker deployado:** https://stckcraw-dispatch.fabianoflorentino.workers.dev

## Por que existe

O `schedule` do GitHub é “best effort” e, neste projeto, não disparou nenhum run por horas. A Cloudflare Cron é um scheduler independente: ela chama o GitHub, e o workflow roda pelo gatilho `workflow_dispatch` (que já funciona).

## Pré-requisitos

- Conta na Cloudflare.
- Node.js e `npx` (para o Wrangler).
- Um **fine-grained PAT** do GitHub com permissão de `Actions: write`.

## 1. Criar o PAT

Em GitHub → Settings → Developer settings → Personal access tokens → Fine-grained tokens:

- **Repository access:** Only select repositories → `stckcraw`
- **Permissions:**
  - Actions: **Read and write**
  - Metadata: **Read** (obrigatório)
- **Expiration:** 90 dias ou 1 ano (anote para renovar)

Não use um token clássico com `repo` inteiro; o fine-grained reduz o escopo.

## 2. Instalar/autenticar o Wrangler

```bash
cd cloudflare
npm install
npx wrangler login
```

## 3. Configurar os secrets

```bash
npx wrangler secret put GITHUB_TOKEN
# cole o PAT quando pedir

# opcional: protege o endpoint /trigger para testes manuais
npx wrangler secret put TRIGGER_SECRET
```

`GITHUB_TOKEN` e `TRIGGER_SECRET` nunca ficam no repositório. O `wrangler.toml` contém apenas variáveis públicas (`GITHUB_OWNER`, `GITHUB_REPO`, etc.).

> Sem `GITHUB_TOKEN`, o cron dispara mas falha com `missing GITHUB_OWNER, GITHUB_REPO, GITHUB_WORKFLOW or GITHUB_TOKEN`. Confira com `npx wrangler secret list`.

## 4. Deploy

```bash
npx wrangler deploy
npx wrangler tail
```

O cron configurado no `wrangler.toml` roda:

- `5,35 13-20 UTC` → 10:05–17:35 BRT
- `5 21 UTC` → 18:05 BRT
- somente segunda a sexta (`2-6`; no Cloudflare, `1` = domingo e `7` = sábado)

## 5. Testar

Com `TRIGGER_SECRET` configurado, dispare manualmente:

```bash
curl -X POST "https://stckcraw-dispatch.<seu-subdominio>.workers.dev/trigger" \
  -H "Authorization: Bearer $TRIGGER_SECRET"
```

Resposta esperada: `{"ok":true}` e um novo run `workflow_dispatch` no GitHub Actions.

Também é possível testar sem deploy:

```bash
npx wrangler dev --test-scheduled
curl "http://localhost:8787/__scheduled?cron=5,35+13-20+*+*+2-6"
```

`/health` responde `ok` e serve para verificar se o Worker está no ar.

### Histórico sob demanda

Com o Worker rodando localmente (`npx wrangler dev --port 8787`), teste:

```bash
curl "http://localhost:8787/history?symbol=PETR4&range=6mo"
curl "http://localhost:8787/history?symbol=%5EBVSP&range=5y&kind=index"
```

Resposta: `{"symbol":"PETR4","kind":"asset","range":"6mo","interval":"1d","points":[{"date":"...","close":50.71}, ...]}`.

Períodos aceitos: `1mo`, `6mo`, `ytd`, `1y` e `5y`. O Worker define o intervalo (`1d` para até 1 ano e `1wk` para 5 anos) e responde `400` para ticker ou período inválido.

O site em `localhost:8000` usa automaticamente `http://localhost:8787/history`; no domínio de produção ele usa `https://stckcraw-dispatch.fabianoflorentino.workers.dev/history` (o Worker precisa ser deployado com essa rota).

Mudanças em `/history` exigem `npx wrangler deploy` dentro de `cloudflare/`; o workflow do dashboard publica apenas o site estático.

### Cotação sob demanda

A carteira usa a mesma ideia para ativos fora do snapshot:

```bash
curl "http://localhost:8787/quote?symbol=PETR4"
```

Resposta: `{"symbol":"PETR4","name":"Petróleo Brasileiro S.A. - Petrobras","price":42.67,"change":-1.158,"currency":"BRL","asOf":"...","points":[...]}`. O endpoint aceita `PETR4` ou `PETR4.SA`, valida o ticker, responde `404` para ativo inexistente e usa cache de 5 minutos.

## Segurança

- O PAT deve ter o menor escopo possível: apenas este repositório e `Actions: write`.
- Defina expiração e renove antes de vencer.
- Não coloque o PAT no `docs/app.js`, no repositório ou em variáveis públicas do `wrangler.toml`.
- O endpoint `/trigger` exige `TRIGGER_SECRET`; sem o secret, ele responde `401`.
- O botão **Atualizar** do site **não** chama esse endpoint: ele busca a brapi diretamente no navegador. O Worker existe para manter o snapshot estático atualizado.
- Os endpoints públicos são `/health`, `/snapshot`, `/history`, `/quote` e `/trigger`; `/trigger` exige `TRIGGER_SECRET`.

## Espelho estático no Cloudflare

O `cloudflare/site/wrangler.toml` publica a pasta `docs/` no Worker `stckcraw`. O `docs/data/latest.json` é gerado e não fica no git; antes de um deploy manual, rode `make dashboard` para criá-lo (no CI ele já é gerado antes do deploy).

```bash
cd cloudflare/site
npx wrangler deploy
```

O workflow também faz esse deploy em cada execução, desde que o secret `CLOUDFLARE_API_TOKEN` exista no repositório. O token precisa de **Workers Scripts: Edit** para a conta `00539ff152759d320729c77d2d5ad481` (já no `wrangler.toml` do site). Se o secret não existir, a etapa é ignorada e o Pages continua funcionando.

Como o `docs/data/latest.json` é gerado e a integração Git do Cloudflare (Workers Builds) pode subir só os arquivos versionados, o frontend tem um fallback: se `/data/latest.json` retornar 404 no espelho, ele busca `GET https://stckcraw-dispatch.fabianoflorentino.workers.dev/snapshot`. Esse endpoint do dispatcher devolve o JSON atual do GitHub Pages com CORS. Assim o espelho continua mostrando os índices e a B3 mesmo sem o arquivo local.

Se você não quiser manter o espelho, pode apagar o Worker `stckcraw` e usar apenas o GitHub Pages.

## Custo

O plano free da Cloudflare é suficiente: cerca de 17 execuções por dia útil, sem armazenamento e sem banco de dados.

## Troubleshooting

| Sintoma | Verifique |
|---|---|
| `401` no `/trigger` | `TRIGGER_SECRET` configurado e header `Authorization: Bearer ...` correto |
| `GitHub dispatch failed: 401/403` | PAT expirado, sem `Actions: write` ou sem acesso ao repo |
| `GitHub dispatch failed: 404` | `GITHUB_OWNER`, `GITHUB_REPO`, `GITHUB_WORKFLOW` ou `GITHUB_REF` errados |
| Cron não roda | `wrangler tail`, status do Worker no dashboard e os horários em UTC |
| Workflow não publica | veja o run no Actions; o Worker só dispara o workflow |
| `Triggers cannot be added to a Worker that only has static assets` | o Worker foi criado/deployado como static assets ou Pages. O cron precisa ser um script Worker: `main = "src/index.js"` no `wrangler.toml`, sem `[assets]`. Rode `npx wrangler deploy` dentro de `cloudflare/`; o Worker de cron é `stckcraw-dispatch`, não o `stckcraw` de assets. Se o nome já existir como assets-only, apague esse Worker ou troque o `name` no `wrangler.toml` |

Se o Worker falhar, o site continua funcionando pelo fallback no navegador.
