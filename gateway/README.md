# Gateway

Where it is going (a design, not built): [`docs/EGRESS-GATEWAY.md`](../docs/EGRESS-GATEWAY.md): shared auth and protocol pieces for each upstream, priorities and budgets, APIs that push (a WebSocket feed, an MQTT broker), and where overlapping data from several APIs is merged.

The one place the system calls outside APIs from, as its own service. The graphics server and the Tips Portal ask the gateway for an API's data instead of calling the API themselves, and the gateway

- **answers from its cache** while a copy is fresh enough, with a time to live for each kind of question (a day's meetings, a race, a form), set from the question alone for TAB (design step 7), and fresher when the caller asks (`x-max-age-ms`);
- **shares** one request between callers that want the same URL at once;
- **spaces requests out** to the upstream's rate (`TAB_RPS`, `<NAME>_RPS` or `<NAME>_INTERVAL_MS`) however many callers there are, with an hourly budget for an API that counts calls (`<NAME>_BUDGET`);
- **opens a circuit breaker** after a 403 or 429, or repeated failures, and backs off, serving the last good copy meanwhile;
- **remembers** a 404 or a rejection for a while, so a bad URL is not asked for again;
- **keeps its cache on disk**, so a restart (or a stretch with the upstream down) still has the data.

So how often an API is called depends on its budget and the data, never on how often anything asks. TAB is the first upstream, and the third-party tips feed for the Tips Portal the second (set `TIPS_FEED_URL`); a further API is one more file (see "Adding an upstream").

It is a Go service with no dependencies beyond the standard library, with its own module (`gateway/go.mod`) and nothing shared with the graphics server's code: the only link is HTTP.

## Run it

```sh
# Docker (not started by default; port 8082 while the graphics server still has its own gateway endpoint on 8081)
GATEWAY_CLIENTS=portal:<16+ character key>,graphics:<another>:full docker compose -f gateway/docker-compose.yml up --build -d    # from the repository's folder; it is its own deployment

# Without Docker
cd gateway && GATEWAY_CLIENTS=... go run .
```

It refuses to start without at least one client, so it never answers anybody who has no key.

## Using it

Every request needs `x-gateway-key`, and the key says who is asking and what they may ask for. Every upstream is served under its own name, at the upstream's own paths, so anything written for the API works by changing its base URL:

| Request | Answer |
| --- | --- |
| `GET /tab/v1/tab-info-service/racing/dates` | TAB's list of dates |
| `GET /tab/v1/tab-info-service/racing/dates/<date>/meetings` | a day's meetings |
| `GET /tab/v1/tab-info-service/racing/dates/<date>/meetings/<R\|H\|G>/<venue>/races/<n>` | one race |
| `GET /tab/v1/tab-info-service/racing/next-to-go/races` | TAB's next-to-go list: the races still to close, soonest first, every code (kept 10 seconds; both scopes) |
| `GET /gateway/status` | what each upstream's engine has done (requests, cache hits, stale answers, the breaker) |
| `GET /healthz` | `ok`, no key needed: for a health check |

The links inside an answer are rewritten to point at the gateway (at `GATEWAY_PUBLIC_BASE`, or the address the request came to), so a caller that follows them stays on it.

### Who may ask for what (scopes)

| Scope | For | May ask |
| --- | --- | --- |
| `read` (default) | another system that wants the data (the Tips Portal) | the three paths above, with the configured jurisdiction; a copy that is not held is fetched only for dates close to today, so it can't be used to sweep the API |
| `full` | the system that runs on this data (the graphics server) | anything under `.../racing/dates` (a race's form, its exacta approximates), with its own query (a tote's `jurisdiction`), any date; it may also force a refresh |

Both still share the cache, the budget and the breaker. A `full` key is a secret like any other: give each caller its own, so one can be withdrawn without the rest.

### How fresh

A read is answered from the cache however old (`x-data-age-ms` says how old; `x-data-stale: 1` means it is past its time to live), with a refresh started in the background. A caller that needs better says so in a request header:

| Header | Does |
| --- | --- |
| `x-max-age-ms: N` | wait for a copy no older than N ms (never more often than every 2 s) |
| `x-gateway-fresh: ttl` | wait for a copy within the data's own time to live |
| `x-gateway-force: 1` | refresh even if the copy is fresh (`full` only; still limited, shared and under the breaker) |

A response also carries `x-data-fetched: 1` when this request made an upstream call, and `x-data-error` with the reason when what it returns is an older copy served because the upstream could not be asked. If the upstream cannot be asked and nothing is held, the answer is a 502; a path the upstream has no data for is a 404, and the upstream's own rejection of that URL (400, 401, 410, 422) comes back with the same code. `x-data-origin` names the API host that answered, so a stand-in can be told from the real thing.

Where an answer came from (2026-11-12): every answer also says `x-data-upstream`, the name of the gateway's upstream (`tab`, `digiapi`, `ras`, `betmakers`...), and `x-data-at`, the time the data was received from the API (RFC 3339, UTC, in nanoseconds). Unlike `x-data-age-ms`, the time stays true however long the answer is kept and passed on, so the layer above can say "price from BetMakers, received at 14:03:21".

### Priorities

When an upstream's turns are short, its requests queue for them, and each request carries a priority (docs/EGRESS-GATEWAY.md):

| `x-gateway-priority` | For | In the queue |
| --- | --- | --- |
| `on-air` | what a graphic on air is showing | goes first |
| `warm` | the next races, kept loaded so selecting one is instant; also a `full` key that names no priority | after on-air |
| `background` | the venue registry, crawls, surveys, futures; every `read` key, whatever it asks | last |

Each upstream's limiter (and each class it paces apart) lets out the waiting request of the highest priority first, and of those the one that has waited longest; the rate is unchanged, only the order. A request that several callers share waits at the priority of the most important of them, so a caller on air that asks for what a background request is waiting for moves it up. A `read` key is also sent away at once with a 503 and `Retry-After: 30` when its wait for a turn would be longer than 10 seconds, on every upstream (this was the DigiAPI's rule alone before). A `full` key's background request is never sent away: it waits at the back, as the venue registry waits out the DigiAPI's gaps. `/gateway/status` shows, for each upstream, the requests waiting now by priority (`queued`) and the readers sent away (`refusedBusy`).

### Recording

Off unless `GATEWAY_RECORD` is set: `GATEWAY_RECORD=true` records into `record/` in the gateway's data folder (`/data/record` in Docker, the gateway's volume), or name a folder instead; `false` (or `0`, `off`, `no`, or nothing) is off. Then every request the gateway sends to an outside API, and what came back, is written down (`record.go`): one line a request with when it went (`at`, UTC), the `upstream`, the `url`, the `status` (0 when no answer came, with the `error`), `ms` until the answer was read, `contentType`, `bytes`, and the answer itself (`body` when it is JSON, `text` when it is other text, only its size when it is a picture). Answers served from the cache are not recorded: they are what was already recorded. Credentials travel in headers, which are not recorded, so a recording holds no secret (the sign-in servers' token requests are never recorded at all).

- One file for each upstream and UTC day, `<upstream>-<YYYY-MM-DD>.jsonl.gz`, each line its own gzip block: it can be appended to, a crash loses nothing already written, and `zcat tab-2026-11-20.jsonl.gz | jq` reads it whole.
- `node scripts/gateway-record.mjs --dir <folder>` sums it up: requests for each upstream and each kind of question (dates, venues and race numbers taken out, so the same question about another race counts together), answers by status, the median and slowest time, each hour, and the busiest minute; for each kind of question how many requests and how many distinct URLs (the same race asked again is one URL), which is how often each was asked; and the failed requests grouped (status, the message with the address taken out, the kind of question, and when it first and last happened), so a few unanswered requests say why. `--upstream`, `--from`, `--to`, `--json`; `--s3` reads the object store. `docker compose -f gateway/docker-compose.yml cp gateway:/data/record ./record` copies the folder out of the volume.
- Limits: files older than `GATEWAY_RECORD_DAYS` go; past `GATEWAY_RECORD_MAX_MB` recording pauses (logged once) and goes on when a sweep has made room.
- The object store: with `S3_ENDPOINT`, `S3_BUCKET` and both keys (the compose file takes them from `ASSETS_ACCESS_KEY` and `ASSETS_SECRET_KEY`, like the graphics server), a finished day (UTC, which is the start of racing in Sydney) is put in the bucket under `archive/gateway/` within `GATEWAY_RECORD_UPLOAD_MINUTES` of midnight and removed from the folder once the store has it, and today's file is put there every `GATEWAY_RECORD_UPLOAD_MINUTES` when it has grown. A store that is down is tried again at the next pass, and nothing is removed until it has the file.
- `/metrics` counts it: `gfx_gateway_recorded_total{upstream=...}` and `gfx_gateway_record_failures_total`.

A day of everything is large (the simulator's stack wrote about 4 MB of TAB answers in its first minute, most of it the start-up's prefetch of every race), so record what is being studied: `GATEWAY_RECORD_UPSTREAMS=digiapi` for one upstream.

**Replay.** The simulator reads a recording of TAB: `SIM_DATA=<the folder>` (its `tab-*.jsonl.gz` files; the other upstreams' files and the failures are left out) or `SIM_DATA=<one day's file>`, several comma separated. It plays the day as if it were live, shifted to now, with every answer the gateway recorded for a URL, the latest last (`sim/README.md`). `scripts/no-outside.sh` proves it: the gateway records what the simulator served it, and a second simulator with no fixtures and nothing made up serves that day from the recording alone.

## Settings (environment)

| Variable | Default | |
| --- | --- | --- |
| (HTTP limits) | built in | a request's headers must arrive in 5 s and the whole request in 15 s, an answer must be written in 90 s (longer than the 40 s a request may wait for the API), an idle connection is closed after 2 minutes, and headers over 16 KB are refused: a slow or oversized client is cut off rather than held |
| `GATEWAY_CLIENTS` | none | `name:key[:full]`, comma separated; keys of at least 16 characters. A key that is written in the repository (the development ones, the placeholders of `.env.example`, anything starting `dev-` or containing `change-me`) makes the gateway log a WARNING at start: it answers on the network, so make real ones (`openssl rand -hex 16`; `scripts/dev-stack.sh` and the live scripts make them per stack folder) |
| `GATEWAY_KEY` | none | the older single key: one `read` client called `default` |
| `GATEWAY_ADDR` | `:8081` | where it listens |
| `GATEWAY_DATA_DIR` | `data` (`/data` in Docker) | the cache, one folder per upstream |
| `GATEWAY_PUBLIC_BASE` | from the request | what links in answers point at, e.g. `https://gateway.example` |
| `GATEWAY_RECORD` | none (off) | `true` to record into `record/` of the data folder (`/data/record` in Docker), or the folder to write to (see Recording); `false` is off |
| `GATEWAY_RECORD_UPSTREAMS` | all | the upstreams recorded, comma separated (`tab`, `tipsfeed`, `digiapi`, `skytracks`, `silks`, `tabsilks`, `ras`, `betmakers`) |
| `GATEWAY_RECORD_DAYS`, `GATEWAY_RECORD_MAX_MB` | `7`, `2048` | how long the folder keeps a file, and the most it holds before recording pauses |
| `GATEWAY_RECORD_UPLOAD_MINUTES` | `15` | how often today's file is put in the object store, when it has grown |
| `S3_ENDPOINT`, `S3_BUCKET`, `S3_ACCESS_KEY`, `S3_SECRET_KEY`, `S3_REGION` | none, `graphics-assets`, none, none, `us-east-1` | the object store the recording is put in (the graphics server's names); any of the first four empty: the files stay in the folder |
| `CACHE_ONLY` | `false` | never call an upstream: serve what the cache holds (a `full` caller's forced refresh excepted) |
| `API_CACHE_DAYS`, `API_CACHE_MAX_MB` | `7`, `512` | how long a copy is kept without being rewritten, and the most the cache may hold (the oldest go first) |
| **Every upstream** (2026-11-12) | | each reads the same names with its own prefix (`TAB`, `TIPS_FEED`, `DIGIAPI`, `SKY_TRACKS`, `SILKS_HOST`, `RAS`, `BETMAKERS`; `settings.go`): `<NAME>_URL` (its address; empty leaves it out), `<NAME>_SECONDS` (how long a copy is kept), `<NAME>_RPS` or `<NAME>_INTERVAL_MS` (most requests a second, or the least gap between two in milliseconds; the gap wins when both are set, and a rate that is set replaces a default gap), `<NAME>_BUDGET` (calls allowed an hour, for an API that counts them: with a fifth of the hour's budget left, background requests are refused, and with none left every request is, the last copy coming back stale or, with none, a 503 with `Retry-After`; `/gateway/status` shows `budgetPerHour`, `budgetLeft` and `refusedOverBudget`). RAS and BetMakers also read `_TOKEN`, `_CLIENT_ID`, `_CLIENT_SECRET` and `_TOKEN_URL`. The rows below give each upstream's defaults and what is its own. The names from before (`TAB_API_ROOT`, `GATEWAY_RPS`, `GATEWAY_LISTING_SECONDS`, `SKY_TRACKS_HOURS`) still work; the new name wins when both are set, and the gateway logs which old ones are in use |
| `TAB_URL` (was `TAB_API_ROOT`) | TAB's production API (`api.beta.tab.com.au`: production, despite the name) | the TAB racing dates endpoint (or the stand-in, `sim`) |
| `TAB_JURISDICTION` | `NSW` | added to a request that has none |
| `TAB_RPS` (was `GATEWAY_RPS`) | `4` | most TAB requests per second, across everything |
| `TAB_SECONDS` (was `GATEWAY_LISTING_SECONDS`) | `20` | how long the day's meetings listing is reused |
| `TIPS_FEED_URL` | none | the third-party tips feed (`tipsfeed.go`), e.g. `https://sra-digiapi.skyracing.cloud/ott-tips?server=a&legacy=0&asjson=true&limit=5000`. Served at `/tipsfeed/<its last path segment>` (`/tipsfeed/ott-tips`) whatever query a caller sends, to both kinds of key. Only a machine the feed allows (the NUC) can reach it |
| `TIPS_FEED_SECONDS` | `30` | how long a copy of the feed is reused |
| `DIGIAPI_URL` | none | Sky's Data-DigiAPI (`digiapi.go`), e.g. `https://data-digiapi.skyracing.cloud`: no key, it answers by the caller's address. Served at `/digiapi/<path>` to a `full` key only, for its sixteen GET paths (the twelve the crawl asks, and `/races-vic-wings`, `/view-divs-tab` with a day and a venue, and `/vizone/getarchivemetadata`, added 2026-11-10 for the crawl of the whole API, and `/getradioframestores` with a `server`, added 2026-12-09: which track is on which radio framestore through the day, asked by GET although its spec says POST) with only the parameters each takes, checked (one it does not know is dropped, not refused); never a POST. **Unset, every `/digiapi/...` is a 404 `no such upstream`**: the start-up line's `paths=` then has no `/digiapi` (seen on the ST 2110 test box on 2026-12-09, where it also left the graphics server's venue registry without Sky codes and every runner on TAB's silks). `/getliverundown` passes the parameters of the API's spec of 2026-12-09 (`from`, `to`, `dayType`, `channelNames`, `tabState`, `server`). Not passed on yet against that spec: the paths `/vizone/archive-metadata` and `/getframestores` (apiCollection `apis/digiapi/gateway.md`) |
| `SKY_TRACKS_URL` | none | Sky's track list (`skytracks.go`), e.g. `https://dashboard.skyracing.cloud/tracks/getskytracklist`: every track Sky knows, as one answer of about 650 KB, reachable only from Sky's network (like the DigiAPI). Served at `/skytracks/list`, to a `full` key only, with no query; the address is the one setting, so nothing else on that host can be asked for. The venue registry reads it (`server/venues_skylist.go`) |
| `SKY_TRACKS_SECONDS` (was `SKY_TRACKS_HOURS`, in hours) | `604800` (a week) | how long a copy is reused: the list changes rarely, so a week; a full caller's forced refresh (the monitoring page's read-now button) goes to Sky at once |
| `SILKS_HOST_URL` | none | (Not `SILKS_URL`: that is the graphics server's own setting, where the displays reach this `/silks`, often in the same `.env`.) Sky's silks host (`silks.go`), e.g. `https://silks.skyracing.com.au`: a plain image host. The gateway fetches a runner's picture (`/silks/JC<SilkColor>.png`) once, keeps it on its disk, and serves it at its own `/silks/JC<SilkColor>.png` **with no key** (a browser's `<img>` cannot send one): that one path, GET and HEAD only, digits only. A code the host does not have is a 404, remembered for ten minutes; because the path needs no key, a client that tries code after code is limited: after 60 such misses in a minute the gateway answers 429 (`Retry-After: 30`) for any code it has no copy of and does not ask the host, until the minute has passed (pictures it already holds are still served). |
| `DIGIAPI_SECONDS` | `30` | how long a copy of an answer is reused |
| `DIGIAPI_INTERVAL_MS` | `5000` | the least time between two calls to it, in milliseconds (or `DIGIAPI_RPS`, which replaces this default). The API allowed one every 5 seconds at first; for today's crawl Brendan has permission for five a second (`200`) |
| `RAS_URL` | none | Racing and Sports' GraphQL endpoint (`ras.go`; notes in `carmacoma/apiCollection`, `apis/ras/`), e.g. `https://demogql.dev.racingandsports.com/query`. Served to a `full` key only, as four named questions (`/ras/meetings?date=`, `/ras/speedmaps?date=[&codes=][&places=]`, `/ras/race?id=`, `/ras/running?id=`): the gateway builds the GraphQL itself and takes none from a caller |
| `RAS_TOKEN` | none | a fixed bearer token for it, e.g. the public `DEMO`. Either this or the client settings below |
| `RAS_CLIENT_ID`, `RAS_CLIENT_SECRET` | none | the account's client: the gateway exchanges them for a token (`client_credentials`) and renews it a minute before it expires. The secret and the token are never logged |
| `RAS_TOKEN_URL` | the dev realm's | where the client settings are exchanged for a token |
| `RAS_SECONDS` | `30` | how long an answer about a race that is near is reused (a race hours away, a final one, and sectionals that are in are kept longer; an answer with GraphQL errors 5 seconds) |
| `RAS_RPS` | `2` | most requests a second to it |
| `BETMAKERS_URL` | none | BetMakers' RaceOdds GraphQL endpoint, Deltafusor (`betmakers.go`; notes and BetMakers' docs in `carmacoma/apiCollection`, `apis/betmakers/`), e.g. `https://graphql.deltafusor.gcpintau.tbm.sh/query` (integration). Production is `https://ql.betmakers.com/query`, with its own token URL. Served to a `full` key only, as six named questions: `/betmakers/sources` (the providers the account may read), `/betmakers/meetings?date=YYYY-MM-DD` (a day's meetings, worldwide, and their races), `/betmakers/meeting?id=<meeting id>` (one meeting and its races), `/betmakers/races[?from=][&to=][&limit=][&include=][&exclude=]` (races by start time, soonest first: next-to-go; `from` and `to` are UTC to the minute, e.g. `2026-11-10T03:40Z`, from this minute and 24 hours on by default, 5 days at most; `limit` 1 to 100, the API's default 10; `include` and `exclude` are the API's filters, e.g. `MeetingType:HARNESS,Country:AUS`, the same key either-or, different keys both), `/betmakers/race?id=<race id>&sources=V[,N,Q,OP...]` (a race's runners, their prices and its results from those providers), `/betmakers/triggers?id=<race id>&sources=V,N,Q` (one race's trigger states in one question: status, jump, pre-jump steps, scratchings, each source's results and price-set times; for the BetMakers trigger controller), `/betmakers/meeting-triggers?id=<meeting id>&sources=V,N,Q` (the same for every race of a meeting, in one question; for the trigger survey). The gateway builds the GraphQL itself and takes none from a caller |
| `BETMAKERS_TOKEN` | none | a fixed bearer token, e.g. `DEMO-ALL` (public, integration only: Queensland meetings and VIC tote prices). Either this or the client settings below |
| `BETMAKERS_CLIENT_ID`, `BETMAKERS_CLIENT_SECRET` | none | the account's client: the gateway exchanges them (HTTP Basic, `client_credentials`, scope `graphql/api`) for a one-hour token and renews it a minute before it expires. A 403 `Token is expired` drops the token and asks once more; a 403 `Invalid token` opens the breaker. The secret and the token are never logged |
| `BETMAKERS_TOKEN_URL` | the integration issuer | where the client settings are exchanged for a token (production has its own) |
| `BETMAKERS_SECONDS` | `15` | how long an answer about a race that is near is reused (a race more than an hour away 10 minutes, a final or abandoned one 30 minutes, the sources an hour, an answer with GraphQL errors 5 seconds) |
| `BETMAKERS_RPS` | `4` | most requests a second to it (BetMakers throttles at 10) |

The gateway speaks plain HTTP. Put it behind the TLS front door (or a reverse proxy) for anything off a trusted network, and set `GATEWAY_PUBLIC_BASE` to its public address.

## Adding an upstream

An upstream is a type that satisfies `Upstream` (`upstream.go`): its name (the first path segment and the cache folder), a label for logs, its request budget, how long each kind of its data is worth keeping (`TTL`), how a request path maps to its URL for each scope (`Resolve`), and how its own links are pointed back at the gateway (`RewriteLinks`). `tab.go` is the example. An upstream that needs a credential on each request also satisfies `Authorizer` (`engine.go`; `ras.go` is the example): the credential goes in a header, never the URL. Its settings are one line in `upstreamSpecs` (`settings.go`: its prefix and defaults), a field of `Config` and the names in `docker-compose.yml` (`TestComposeFileListsEverySetting` says which are missing; `TestNoSettingIsAlsoTheServers` that none is a name the graphics server reads too). Then `main.go` builds it and adds it with `add(upstream, cfg.<its settings>)`, which makes its engine with its rate and budget. The engine, the cache, the breaker, the keys and the HTTP side are already shared.

## Tests

`cd gateway && go test ./...`. The engine tests (cache, sharing, limiter, breaker, 404s, sweeping) and the endpoint tests use a fake TAB; the file cache, scopes, headers, cache-only mode and the settings are tested on their own.
