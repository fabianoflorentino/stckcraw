# Arquitetura do stckcraw

Documento técnico do crawler e do dashboard. Para o guia rápido de uso, veja o [README](../README.md).

## 1. Visão geral

O projeto tem dois modos no mesmo binário:

1. **Dashboard** (`-dashboard`): consulta a brapi.dev e gera um JSON normalizado consumido pelo GitHub Pages.
2. **CSV legado**: baixa os leaderboards do InfoMoney/XP por variante de filtro e grava um CSV por arquivo.

No navegador, o frontend usa o `latest.json` como cache. Se o snapshot estiver ausente ou tiver mais de 35 minutos, ele consulta a brapi diretamente e monta o mesmo contrato. Isso mantém o site atualizado mesmo quando o scheduler do GitHub falha.

O modo dashboard é o usado no deploy automático. O modo CSV continua disponível para exploração e comparação.

## 2. Contexto

```mermaid
flowchart LR
  user["Usuário"] --> pages["GitHub Pages"]
  pages --> data["docs/data/latest.json"]
  actions["GitHub Actions"] --> crawler["stckcraw -dashboard"]
  crawler -->|13 requisições| brapi["brapi.dev"]
  crawler -->|18 + lotes de histórico| yahoo["Yahoo Finance"]
  crawler --> data
  actions -->|artifact docs/| pages
  local["Docker Compose"] --> localCrawler["dashboard container"]
  localCrawler -->|13 requisições| brapi
  localCrawler -->|18 + lotes de histórico| yahoo
  localCrawler --> volume[("dashboard-data")]
  localWeb["web container"] --> volume
  localWeb --> browser["Navegador local"]
```

## 3. Componentes

| Pacote | Tipo | Responsabilidade |
|---|---|---|
| `cmd/stckcraw` | entrypoint | cria o contexto com `signal.NotifyContext` e chama a CLI |
| `internal/cli` | interface | flags, validação, exit codes e seleção de modo |
| `internal/brapi` | adapter | client do `/quote/list`, grupos e `sortOrder` |
| `internal/marketindex` | adapter | client Yahoo Finance dos índices e do histórico diário |
| `internal/dashboard` | use case | consulta altas/baixas, normaliza itens e grava o snapshot |
| `internal/marketdata` | adapter legado | descoberta da config, client XP e variantes de filtro |
| `internal/crawler` | use case legado | orquestra as variantes CSV com concorrência limitada |
| `internal/export` | adapter | formatação e escrita dos CSVs |

## 4. Dependências entre pacotes

```mermaid
flowchart LR
  cmd["cmd/stckcraw"] --> cli["internal/cli"]
  cli --> dashboard["internal/dashboard"]
  cli --> brapi["internal/brapi"]
  cli --> marketindex["internal/marketindex"]
  cli --> crawler["internal/crawler"]
  cli --> export["internal/export"]
  cli --> marketdata["internal/marketdata"]
  crawler --> marketdata
  dashboard --> brapi
  dashboard --> marketindex
```

As dependências apontam para dentro: CLI conhece os casos de uso, os casos de uso conhecem interfaces/adapters, e o domínio (`Quote`, `Item`, `Group`) não importa HTTP.

## 5. Fluxo do CLI

```mermaid
flowchart TD
  start["stckcraw"] --> mode{"-dashboard?"}
  mode -->|não| csv["Modo CSV"]
  csv --> discover["Descobre config na página do InfoMoney"]
  discover --> xp["API InfoMoney/XP"]
  xp --> variants["30 variantes B3 + Nasdaq + NYSE"]
  variants --> files["CSV por variante"]
  mode -->|sim| brapi["brapi.dev"]
  mode -->|sim| yahoo["Yahoo Finance"]
  brapi --> groups["6 grupos B3 + Small caps"]
  yahoo --> indices["4 índices de mercado"]
  yahoo --> histories["histórico dos ativos (lotes de 20)"]
  groups --> normalize["Filtra fracionários e normaliza"]
  indices --> json["docs/data/latest.json"]
  histories --> normalize
  normalize --> json
```

## 6. Fluxo agendado

```mermaid
sequenceDiagram
  autonumber
  participant S as Scheduler
  participant R as Runner
  participant C as stckcraw
  participant B as brapi.dev
  participant Y as Yahoo Finance
  participant P as GitHub Pages

  S->>R: cron seg-sex 10:05-18:05 BRT
  R->>R: checkout + go test ./...
  R->>C: -dashboard -out docs/data -limit 10
  loop 6 grupos x 2 direções
    C->>B: GET /quote/list?type=...&sortOrder=...
    B-->>C: JSON com top N
  end
  C->>B: GET /quote/list?sortBy=market_cap_basic (Small caps)
  B-->>C: universo para o recorte de market cap
  C->>Y: GET /v8/finance/chart (4 índices + 6 cotações rápidas)
  Y-->>C: Ibovespa, S&P 500, Euro Stoxx 50, Shanghai, dólar, ouro, Brent...
  C->>Y: GET /v8/finance/chart (8 criptos)
  Y-->>C: BTC, ETH, SOL, XRP, ADA, DOGE, AVAX e LINK
  C->>Y: GET /v7/finance/spark (lotes de até 20 ativos)
  Y-->>C: fechamentos diários dos ativos
  C->>C: filtra fracionários e calcula volume
  C-->>R: docs/data/latest.json
  R->>P: upload artifact + deploy
  P-->>S: dashboard atualizado
```

O workflow também dispara em `push` para `main`/`master` e em `workflow_dispatch` manual. O cron usa `timezone: America/Sao_Paulo` e minutos `:05`/`:35` para reduzir a chance de o GitHub descartar a execução no topo da hora.

### Agendamento alternativo com Cloudflare

Se o scheduler do GitHub não disparar, o Worker opcional `cloudflare/` assume o papel de cron e chama `workflow_dispatch` pela API do GitHub:

```mermaid
flowchart LR
  cf["Cloudflare Cron<br/>seg-sex 10:05-18:05 BRT"] -->|POST workflow_dispatch| gh["GitHub Actions"]
  gh --> snapshot["docs/data/latest.json"]
  snapshot --> pages["GitHub Pages"]
```

O PAT fica como secret do Worker; não entra no repositório nem no `docs/app.js`. O Worker não gera dados: apenas inicia o workflow, que continua consultando a brapi e publicando o Pages.

### Espelho estático no Cloudflare

O `cloudflare/site/wrangler.toml` publica `docs/` no Worker `stckcraw` (assets-only). O cron continua separado no `stckcraw-dispatch`.

```mermaid
flowchart LR
  actions["GitHub Actions"] -->|artifact docs/| pages["GitHub Pages"]
  actions -->|wrangler deploy docs/| cf["Cloudflare static Worker"]
  pages --> user["Navegador"]
  cf --> user
  cf -->|404 em /data/latest.json| dispatch["stckcraw-dispatch /snapshot"]
  dispatch -->|proxy| pages
```

O workflow só faz o deploy do espelho quando o secret `CLOUDFLARE_API_TOKEN` existe; sem ele, a etapa é ignorada e o Pages continua sendo a fonte principal. O `/snapshot` do dispatcher é o fallback do espelho quando o JSON gerado não está nos assets (caso típico de um build Git do Cloudflare sem `docs/data/latest.json`).

## 7. Fallback no navegador

```mermaid
sequenceDiagram
  autonumber
  participant U as Navegador
  participant P as GitHub Pages
  participant B as brapi.dev

  U->>P: GET index.html + data/latest.json
  alt snapshot com menos de 35 min
    P-->>U: latest.json
  else snapshot velho ou ausente
    U->>B: GET /quote/list (6 tipos x 2 direções)
    B-->>U: JSON de altas e baixas
    U->>U: filtra fracionários e monta o contrato
    Note over U: índices e históricos continuam vindo do último snapshot
  end
  U->>U: renderiza cards de índices e abas Altas/Baixas
```

O fallback depende de CORS. A brapi responde `access-control-allow-origin: *`, então o navegador pode chamar o endpoint diretamente.

## 8. Deploy local com Docker

```mermaid
flowchart LR
  subgraph local["Máquina local"]
    dash["dashboard container<br/>loop de 30 min"]
    web["web container<br/>nginx :8080"]
    vol[("dashboard-data")]
  end

  dash -->|12 GETs| brapi["brapi.dev"]
  dash --> vol
  vol --> web
  web --> browser["Navegador"]
```

- O container `dashboard` roda o binário imediatamente e depois alinha as execuções aos múltiplos de `UPDATE_INTERVAL` (padrão 1800 s).
- O container `web` monta `docs/` e o volume `dashboard-data` em `/usr/share/nginx/html/data`.
- Se uma atualização falhar, o snapshot anterior permanece no volume.

## 9. Contrato JSON

O frontend prefere este contrato, venha ele do snapshot gerado pelo Go ou do fallback no navegador:

```json
{
  "generatedAt": "2026-10-28T21:41:09Z",
  "source": "brapi.dev",
  "limit": 10,
  "b3AsOf": "2026-10-28T17:22:00Z",
  "b3Closed": false,
  "indices": [
    {
      "key": "ibovespa",
      "label": "Ibovespa",
      "symbol": "^BVSP",
      "price": 169081.88,
      "change": -1.12,
      "currency": "BRL",
      "timezone": "America/Sao_Paulo",
      "asOf": "2026-10-28T17:22:00Z",
      "history": [
        { "date": "2026-10-27T13:00:00Z", "close": 171006.1 },
        { "date": "2026-10-28T13:00:00Z", "close": 169081.88 }
      ]
    }
  ],
  "groups": [
    {
      "key": "acoes",
      "label": "Ações",
      "items": [
        {
          "rank": 1,
          "symbol": "MAPT3",
          "name": "CEMEPE INVESTIMENTOS S.A.",
          "price": 2.51,
          "change": 21.84,
          "financialVolume": 753,
          "marketCap": 2097277,
          "sector": "Miscellaneous",
          "history": [
            { "date": "2026-10-27T13:00:00Z", "close": 2.4 },
            { "date": "2026-10-28T13:00:00Z", "close": 2.51 }
          ]
        }
      ]
    }
  ],
  "lows": []
}
```

| Campo | Origem | Observação |
|---|---|---|
| `symbol` | `stock` | ticker B3 |
| `name` | `name` | nome do ativo |
| `price` | `close` | último preço |
| `change` | `change` | variação percentual do dia |
| `financialVolume` | `close * volume` | aproximado, pois `volume` é quantidade |
| `marketCap` | `market_cap` | pode ser nulo |
| `sector` | `sector` | pode ser nulo |
| `rank` | calculado | 1..limit após filtro de fracionários |
| `error` | calculado | presente apenas quando o grupo falha |
| `indices[].price` | `regularMarketPrice` | último valor do índice |
| `indices[].change` | `regularMarketChangePercent`; fallback pelos dois últimos fechamentos | variação percentual do dia |
| `indices[].asOf` | `regularMarketTime` | horário UTC da última cotação |
| `indices[].timezone` | `exchangeTimezoneName` | fuso usado no card |
| `indices[].history` | `timestamp` + `indicators.quote[].close` | fechamentos diários dos últimos 30 dias, em ordem cronológica |
| `groups[].items[].history` | Spark `response[].timestamp` + `close` | fechamentos diários do ativo; ausente quando a Yahoo não tem a série |
| `b3AsOf` | `indices[ibovespa].asOf` | horário UTC do último pregão da B3 |
| `b3Closed` | calculado | `true` quando o último pregão é de um dia UTC anterior ao `generatedAt` |

## 10. Falhas e resiliência

```mermaid
flowchart TD
  run["Execução"] --> group{"Grupo respondeu?"}
  group -->|sim| ok["Itens normalizados"]
  group -->|não| err["Grupo com error"]
  ok --> any{"Pelo menos um grupo ok?"}
  err --> any
  any -->|sim| write["Grava latest.json e publica"]
  any -->|não| abort["Aborta sem sobrescrever o snapshot"]
  abort --> previous["Deploy anterior continua no ar"]
```

| Cenário | Comportamento |
|---|---|
| brapi `429`/`5xx` em um grupo | grupo marcado com `error`, demais publicados |
| brapi falha em todos os grupos | `Build` retorna erro; nada é gravado |
| deploy do Pages falha | versão anterior permanece publicada |
| volume Docker sem permissão | `docker compose down -v` recria o volume |
| cron atrasado/descartado | `push` ou `workflow_dispatch` atualizam manualmente |
| snapshot velho/ausente | navegador consulta a brapi diretamente |
| Yahoo falha em um índice | usa o último valor bom do snapshot de fallback; sem fallback, card com `error` |
| Yahoo `429` em todos os índices | crawler preserva o último snapshot bom do espelho, em vez de sobrescrever com erros |
| Yahoo falha no histórico dos ativos | lotes com sucesso continuam no snapshot; ativos sem série ficam sem sparkline, mas o dashboard é publicado |
| B3 fechada (fim de semana/feriado) | `b3Closed=true`; o site mantém o último pregão e mostra o aviso, enquanto os índices que operaram são atualizados |

## 11. Decisões

### Por que Yahoo para os índices?

A API de chart da Yahoo entrega os quatro índices com uma única chamada por símbolo, sem autenticação, e inclui o horário, o fuso e os fechamentos diários do último mês. O frontend desenha esses pontos em SVG, sem biblioteca externa: o card mostra uma sparkline e o clique abre a janela com o gráfico completo e uma linha de referência que interpola os fechamentos diários. A desvantagem é que a Yahoo não envia CORS: o fallback do navegador não consegue atualizá-la, então os cards de índice usam o último snapshot gerado pelo Go. Como o Worker da Cloudflare mantém o snapshot fresco a cada 30 min, isso é suficiente para o painel.

### Por que Yahoo Spark para os ativos?

O endpoint `/v7/finance/spark` devolve os fechamentos diários de vários símbolos em uma chamada. A Yahoo aceita até 20 símbolos por request, então os ~120 ativos únicos de altas+baixas viram 6 requests por execução, sem token. O sufixo `.SA` mapeia o ticker B3; quando a Yahoo não reconhece o ativo, ele simplesmente fica sem histórico. O endpoint brapi `/quote/{ticker}` também tem histórico, mas exige token e retornou `401` sem autenticação neste projeto.

### Por que brapi no dashboard?

| Fonte | Prós | Contras |
|---|---|---|
| **brapi** | sem auth, tipos e subtipos da B3, 6 requests por direção + 1 para Small caps, JSON simples | limite de 20 req/min, dados do dia |
| TradingView scanner | mais colunas (1M, YTD, 1Y), B3 e EUA | endpoint não oficial, schema mais complexo |
| InfoMoney/XP | dataset exato do site | WAF bloqueia IPs de datacenter e pode derrubar o cron |

O dashboard prioriza simplicidade operacional. O modo CSV mantém a fonte InfoMoney/XP para quem precisa do dataset original.

### Outras decisões

- **Sem dependências Go externas:** o binário usa apenas a standard library, o que simplifica build, Docker e auditoria.
- **Contrato normalizado:** o frontend e o Docker dependem de `latest.json`, não do formato da brapi.
- **Uma chamada por direção:** altas e baixas usam o mesmo endpoint com `sortOrder` diferente.
- **Filtro de fracionários:** tickers terminados em `F` não entram no top 10.
- **Persistência de UI:** o estado dos cards colapsados fica no `localStorage`.
- **Cron com timezone explícito:** `America/Sao_Paulo` evita conversão manual de horário de verão e deixa a intenção legível.
- **Feriado da B3 sem calendário fixo:** o timestamp do Ibovespa (`^BVSP`) indica o último pregão; se for de um dia UTC anterior ao `generatedAt`, o snapshot marca `b3Closed` e a UI avisa. Não é necessário manter uma lista de feriados.
- **Fallback no navegador:** o site não depende exclusivamente do scheduler do GitHub; se o snapshot envelhecer, a própria página busca a brapi.
- **Fallback no navegador:** a busca live atualiza os grupos B3, mas preserva o último Small caps e a última lista de cripto do snapshot anterior para essas seções não desaparecerem em atrasos do scheduler.
- **Offline/PWA:** o service worker mantém o shell e o `latest.json` em cache. O snapshot é network-first; o último snapshot renderizado também vai para `localStorage` (até 7 dias), cobrindo recargas sem rede.
- **Períodos do gráfico:** o snapshot mantém 1 mês para o carregamento inicial; 6M/YTD/1A/5A são buscados sob demanda no Worker `/history`, com cache por símbolo+período e 5A em candles semanais.
- **Tabelas no mobile:** as colunas `#` e do ativo ficam fixas durante o scroll horizontal, mantendo o contexto do ticker.
- **Small caps:** um request extra ordenado por `market_cap_basic` (limite 1000) alimenta um recorte de R$ 50 mi a R$ 5 bi, exibido como sétimo grupo e reaproveitando histórico, gráfico e favoritos.
- **Cripto:** lista curada no Go (BTC, ETH, SOL, XRP, ADA, DOGE, AVAX, LINK) via Yahoo, exibida em cards separados; o gráfico usa o Worker como `kind=index` e os preços ficam em USD.
- **Cripto na carteira:** favoritos/posições mantêm `currency: USD`; a tabela mostra valores em USD e o resumo converte para BRL usando a cotação do dólar (`BRL=X`) do snapshot.
- **Cloudflare Worker opcional:** um cron independente do GitHub chama `workflow_dispatch`; é a alternativa para manter o snapshot estático confiável sem depender do scheduler do GitHub.

## 12. Limitações e próximos passos

- Apenas B3; índices (IBOV, IDIV etc.) e Nasdaq/NYSE não entram no dashboard.
- A variação é a do dia; não há variação de 30 minutos.
- O volume é aproximado.
- Os índices vêm da Yahoo Finance (não oficial) e usam o último valor disponível de cada bolsa; sessões e feriados são diferentes entre B3, EUA, Europa e China.
- O navegador não atualiza os índices no fallback porque a Yahoo não libera CORS; o histórico dos ativos é reaproveitado do snapshot anterior.
- Ativos sem série diária na Yahoo ficam sem sparkline/gráfico; o restante do dashboard continua normal.
- O preço e a variação da tabela vêm da brapi; o histórico do gráfico vem da Yahoo, então pode haver pequenas diferenças de fechamento/ajuste.
- A leitura interativa do gráfico interpola os fechamentos diários; o valor entre dois pontos não representa uma cotação intradiária.
- Feriados da B3 são detectados pelo `b3AsOf` do Ibovespa: o site mantém o último pregão e mostra o aviso, mas o workflow continua rodando para atualizar os índices que abriram.
- O service worker exige HTTPS/localhost e uma primeira visita online para preencher o cache.
- Dados offline podem estar desatualizados; o status marca snapshots com mais de 35 min.
- Períodos acima de 1 mês exigem conexão com o Worker; o modo offline mantém o gráfico de 1 mês do snapshot.
- O grupo Small caps depende do limite de 1000 itens do brapi e de um recorte fixo de market cap (R$ 50 mi–R$ 5 bi); empresas fora da faixa não entram.
- A seção Cripto é uma lista fixa, não um ranking dinâmico por market cap; para top N automático seria necessário outra fonte, como CoinGecko.
- A conversão dos totais da carteira para BRL depende da cotação do dólar no snapshot; sem ela, os totais ficam indisponíveis.
- O scheduler do GitHub é best effort; um gatilho externo via `workflow_dispatch` é o fallback.

Possíveis evoluções:

1. Filtro de liquidez mínima para evitar ativos muito ilíquidos.
2. Histórico de snapshots para gráficos de evolução.
3. Índices via composição da B3 + consulta por ticker.
4. Fonte alternativa (TradingView) para EUA e colunas de 1M/ano.
