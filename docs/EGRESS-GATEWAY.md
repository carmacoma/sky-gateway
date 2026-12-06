# The egress gateway: design for many outside APIs

> Moved here from `carmacoma/2026-graphics-system-poc` (`docs/EGRESS-GATEWAY.md`) on 2026-12-03; its history up to then is there. `gateway/...`, `sim/...` and `fixtures/...` in this page are in this repository; `server/...`, `scripts/...`, `apps/...`, `packages/...` and other `docs/...` are in [carmacoma/2026-graphics-system-poc](https://github.com/carmacoma/2026-graphics-system-poc). Each outside API's own notes are in `carmacoma/apiCollection` (private).

A design (Brendan, 2026-11-12: "it's more an egress gateway - and how it should best be designed for our system of multiple third party apis - with some overlapping data - and more apis to come"). Nothing here is built yet except what "Today" describes. It says what the gateway should and should not do, how a new API of any kind is added, how APIs that push data (a WebSocket feed, an MQTT broker) fit, and where data that several APIs give is merged. The WebSocket and MQTT APIs are hypothetical, chosen to test the design. The first real one is TAB's WIFT feed ("The first real stream: TAB's WIFT", decided 2026-12-04). The order of work is at the end.

## Today

The gateway (`gateway/`, its own Go module, standard library only) is the one place outside APIs are called from (CLAUDE.md). It is about 5,700 lines.

- **A generic engine** (`engine.go`) for every upstream: a cache in memory and on disk, one request shared by everyone who asks for the same thing at once, a rate limit (requests a second, or a gap between requests for an API that allows fewer than one a second, as the DigiAPI does), a circuit breaker that opens after a 403 or 429 or three failures in a row and backs off from 30 seconds, a stale copy served when the upstream is down, and a forced refresh no sooner than every 2 seconds.
- **Keys with scopes** (`http.go`): a `full` key (the graphics server) and a `read` key (the Tips Portal), each upstream saying what a reader may ask. `/gateway/status` and `/metrics` report each upstream.
- **How fresh a caller wants it**: an answer comes from the cache however old (with a refresh started in the background), unless the caller asks for better: `x-max-age-ms: N` (no older than N ms; the server sends it for the races it is showing), `x-gateway-fresh: ttl` (within the data's own time to live) or `x-gateway-force: 1` (go to the API now; full keys only).
- **What it tells the caller** with every answer: `x-data-origin` (which host answered), `x-data-age-ms`, `x-data-stale`, `x-data-fetched` (this request went to the API) and `x-data-error`.
- **One adapter for each upstream**, implementing `Upstream` (`upstream.go`: name, rate, time to live, which paths are served, link rewriting): TAB (`tab.go`), the tips feed (`tipsfeed.go`), the Data-DigiAPI (`digiapi.go`), Sky's and TAB's silk pictures (`silks.go`), Racing and Sports (`ras.go`), BetMakers (`betmakers.go`) and Sky's track list (`skytracks.go`). Callers never send an API anything free-form: they ask named, allowlisted questions with checked parameters, and the gateway builds the real request.

What is starting to strain, as more APIs arrive:

1. **Copies of the same machinery.** `ras.go` and `betmakers.go` each carry their own OAuth client-credentials token code (`rasAuth`, `bmAuth`) and their own way of turning a named question into a GraphQL query.
2. **Racing knowledge inside the gateway.** The TAB and DigiAPI adapters read the answers' bodies to learn when races start and what state they are in, and set how long a copy is kept from that. The gateway therefore has to understand each API's schema and racing itself.
3. **Six places to touch for each API**: its file, `config.go` (38 settings already), `main.go`, the gateway's compose file, the README table and `.env.example`.
4. **Overlap handled feature by feature in the server.** About a dozen server files each read one API's raw format (`betmakers.go`, `ras.go`, `digiresults.go`, `silks.go`, `venues*.go` and others). The venue registry (`server/venues/README.md`) is the one systematic cross-reference of different sources' identifiers; elsewhere the choice between sources is an if-chain in the feature that needs it (Sky's silk, else TAB's; the DigiAPI's result, else TAB's).
5. **Request and answer only.** Every upstream is asked and answers. An API that pushes data over a connection it keeps open has no place in the model.

## What the gateway is, and is not

**It is** the system's single way out to the world. Everything about talking to an outside API belongs to it:

- credentials (and keeping them out of URLs, logs and errors), and whatever the API needs to let us in;
- what may be asked (the allowlist), and who may ask it (keys and scopes);
- rate limits, budgets and priorities: one place that knows how much of each API's allowance is used;
- caching, sharing identical requests, back-off and the breaker;
- keeping connections open, for APIs that push;
- saying where each answer came from and how old it is;
- recording answers, so a new API can be studied and tested without calling it again.

**It is not** where data is understood. It returns each API's own format, translated by no one. It does not merge sources, choose between them, or hold our model of a race. Once it translates, it becomes a program that has to understand every API in the system, and its cache stops being a record of what an API said. That work belongs to the layer above (see "The racing data layer").

**It does not receive.** An API that calls *us* (a webhook) is inbound traffic: a different job, with different security, and not this gateway's. If one arrives it gets its own small receiver.

## The upstream model

Every upstream is described by the same few parts. Most of an adapter becomes a choice from shared pieces plus a little code for what is truly its own.

| Part | Choices | Today |
| --- | --- | --- |
| **Kind** | *request* (asked, answers) or *stream* (a connection kept open, the API pushes) | all request |
| **Protocol** | request: REST with allowlisted paths and parameters, or GraphQL with named queries; stream: WebSocket or MQTT | REST (TAB, DigiAPI, tips feed, Sky track list, silks), GraphQL (RAS, BetMakers) |
| **Auth** | none; let in by our address (the API checks who is calling); a fixed token in a header; OAuth client credentials (a token fetched with an ID and secret, renewed before it expires); a client certificate | address: DigiAPI, Sky track list; token or OAuth: RAS, BetMakers; none: TAB, silks |
| **Limits** | requests a second or a gap between requests; a budget (calls an hour or a day, for an API that counts them); how many may wait | rate and gap only |
| **Freshness** | a default time to live for each kind of question; the caller may ask for fresher | the adapter works it out, partly from the answers |
| **Scopes** | which named questions a reader may ask | per adapter |

In Go the shared pieces are small interfaces the adapters compose, rather than code each adapter repeats:

```go
// Auth adds whatever the API needs to an outgoing request or connection, and renews it itself.
type Auth interface {
	Apply(ctx context.Context, req *http.Request) error // a header, a token it keeps fresh, nothing
	Mode() string                                      // for the start-up line and /gateway/status; never the secret
}

// Built once, chosen by settings: NoAuth, AddressAuth (nothing to add: the API checks our address), TokenAuth (a fixed
// header), OAuthClientCredentials (token URL, client ID and secret, renewed a minute before it expires), ClientCert.

// A request upstream keeps today's interface. Its protocol is one of two shared pieces:
//   RESTAllowlist   paths and checked parameters, as tab.go and digiapi.go have now
//   GraphQLNamed    named questions, each a fixed query document with checked variables, as ras.go and betmakers.go have now
// so a new GraphQL API is a file of named queries and its settings.
```

### One settings shape for every upstream

Each upstream reads the same names with its own prefix, so a new one adds settings without new code in `config.go`, and the compose test can check the pattern instead of a list kept by hand:

| Setting | Meaning |
| --- | --- |
| `<NAME>_URL` | the API's address (a REST root, a GraphQL endpoint, a `wss://` URL, an `mqtts://` broker); empty leaves the upstream out |
| `<NAME>_TOKEN` | a fixed token |
| `<NAME>_CLIENT_ID`, `<NAME>_CLIENT_SECRET`, `<NAME>_TOKEN_URL` | OAuth client credentials |
| `<NAME>_CERT`, `<NAME>_KEY` | a client certificate (files mounted into the container) |
| `<NAME>_RPS` or `<NAME>_INTERVAL_MS` | the rate, or the gap between requests |
| `<NAME>_BUDGET` | calls allowed per hour, if the API counts them |
| `<NAME>_SECONDS` | the default time to live |

Today's names (`DIGIAPI_URL`, `RAS_CLIENT_ID`, `BETMAKERS_TOKEN_URL`, `SKY_TRACKS_URL`) already mostly follow it; the few that do not would keep working, read as old names for the new ones.

### Freshness: asked for by the caller

The way for a caller to ask for fresher data already exists: `x-max-age-ms`, which the server sends for the races it is showing. What does not fit is the other half: the TAB and DigiAPI adapters also work out a time to live by reading the answers (a race about to start is kept for seconds, one hours away for minutes, a finished one for long), which puts racing and each API's schema in the gateway. The server already knows what matters, because it knows which races are on air and which are next. So:

- the gateway keeps a **default time to live for each kind of question** (a day's meetings, a race, a result), set by the adapter without reading bodies;
- the caller asks for fresher with `x-max-age-ms` when it needs it. **Done on the server's side (2026-11-12):** the freshness table (`server/config/README.md`) gives every race the server loads its own maximum age, from what the users are doing with it (on air, selected, warm) and how near its start is (far, soon, near, jump, closed, interim, final), and the poll runs as often as the freshest race needs. What is left is taking the race logic out of the gateway's adapters (step 7);
- the engine still never asks sooner than its rate allows, and still shares one request between callers.

The DigiAPI's one call every few seconds makes its race-aware time to live valuable today, so this moves one upstream at a time, each checked against its figures on `/gateway/status` before the next.

### Priorities and budgets

More APIs and more features mean more calls competing for each API's allowance. A request carries a priority, set by the caller:

| Priority | For | When the allowance is short |
| --- | --- | --- |
| `on-air` | data a graphic on air is showing | served first |
| `warm` | the next races, kept loaded so selecting one is instant | served after on-air |
| `background` | the venue registry, crawls, the read-now button | waits, and is refused if the queue is long |

The DigiAPI already has a special case of this (a reader may not join a long queue: `readBacklogMax` in `http.go`); this makes it general. A `<NAME>_BUDGET` lets an API that counts calls (a paid one, or one with a daily cap) be spent deliberately: background requests stop first as the budget runs low, and `/gateway/status` shows what is left.

### Saying where an answer came from

The `x-data-*` headers become the same for every upstream and every kind, with two more: `x-data-upstream` (the upstream's name, beside the host in `x-data-origin`) and `x-data-at` (the time the data was received from the API, as an RFC 3339 time, which survives being cached and passed on where an age does not). The layer above records them with every value it keeps, which is what lets a page say "price from BetMakers, 3 seconds ago".

### Recording

`GATEWAY_RECORD=<folder>` writes every answer (and, for a stream, every message) with its time, upstream and question, so a new API can be studied, fixtures can be made from real data, and a problem can be replayed. It replaces the per-API crawl scripts over time, and the simulator (`sim/`) can play recordings back.

**Built for the request upstreams (2026-11-13, `gateway/record.go`, `gateway/README.md` "Recording"):** every request the gateway sends and its answer, a gzip-block JSON line each, one file for each upstream and day, put in the object store under `archive/gateway/` (Brendan's rule that archived files live there), and summed up by `scripts/gateway-record.mjs`. It was built before step 7 so that step can be measured from a recorded day. Stream messages join it with the first stream; playback by the simulator is not built.

## APIs that push: streams

Some APIs do not wait to be asked: a price feed over a WebSocket, a broker that publishes timing or tote data over MQTT. For these the gateway's job is the same (one connection out, credentials, allowlist, limits, provenance), but the shape is different.

### How a stream upstream works

1. **One connection out**, however many callers want the data. The gateway opens it when the upstream is configured, keeps it open, and is the only thing in the system connected to that API.
2. **It keeps the connection healthy**: heartbeats (pings, or the protocol's keep-alive), reconnecting with back-off and jitter when it drops, subscribing again after a reconnect, and resuming from where it left off if the API allows (a resume token, a last sequence number, MQTT's persistent session).
3. **It holds the latest state**: for each *key* (a race, a pool, a topic) the last message, with the time it came. A caller that starts late, or comes back after a drop, reads the state first and then follows the changes. Without this every caller would need the API's own replay.
4. **It keeps a short history**: each message gets the gateway's own sequence number, and the last few minutes are kept in memory. A caller that was away briefly asks for everything after its last number; one that was away too long is told to read the state again.
5. **It passes messages on as they are**, in the API's own format, with the same provenance as any answer. It does not translate them.

**The breaker for a stream** is the connection's state: connected, reconnecting (with how long for), or refused (an authentication failure, which, like a 403 today, backs off longer instead of hammering the API). While it is not connected the state is still served, marked stale with its age.

### How callers get stream data

Callers reach the gateway by address and key, as for any other upstream. Two ways in, so a caller that only asks questions and one that follows changes both work:

| Path | What |
| --- | --- |
| `GET /<name>/state/<key>` | the latest message for that key, with `x-data-at`, `x-data-age-ms` and `x-data-stale`: an ordinary question, cached, keyed, scoped |
| `GET /<name>/stream?keys=a,b&since=<seq>` | **Server-Sent Events**: each message as it arrives, with its sequence number. On reconnect the caller sends its last number; if that is no longer in the history the first event says `reset`, and the caller reads the state again |

Server-Sent Events rather than a WebSocket of our own, because the traffic only goes one way (gateway to caller), it is plain HTTP (the same keys, scopes and logging as every other request), and a reconnect with `since` is built in. The allowlist applies as for questions: a caller may follow only the keys its scope allows, and only patterns the adapter lists.

**Why not publish into NATS from the gateway?** NATS belongs to the graphics server's deployment. If the gateway published into it, the gateway would depend on that deployment being up, and the Tips Portal or any other reader would need NATS to get the data. Instead the **graphics server** follows the gateway's stream and puts what it needs into NATS, as it already does with everything it reads. The deployments stay separate and keep reaching each other only by address.

**Back-pressure**: a caller that reads too slowly to keep up is disconnected with a `reset`, not allowed to grow the gateway's memory. The upstream's connection is never slowed down by a caller.

### A hypothetical WebSocket API: a live odds feed

Imagine a provider of live fixed odds that offers `wss://odds.example.com/v2/stream`. A client connects, sends `{"op":"auth","token":"..."}`, then `{"op":"subscribe","races":["..."]}`, and receives messages such as `{"type":"price","raceId":"...","runner":3,"win":4.6,"seq":88123,"ts":"..."}`, with a ping every 15 seconds and a `resumeFrom` sequence it accepts on reconnect.

In the gateway it is a stream upstream named, say, `oddsfeed`:

- **Settings:** `ODDSFEED_URL=wss://odds.example.com/v2/stream`, `ODDSFEED_TOKEN=...`.
- **Auth:** `TokenAuth`, but sent as the first message after connecting, not as a header: the adapter's one piece of its own code is "how this API wants to be authenticated and subscribed".
- **Keys:** the race identifier. Which races to subscribe to follows what callers ask for: the first caller to follow a race (or read its state) makes the gateway subscribe; the last one leaving starts a grace period after which it unsubscribes, so the gateway does not hold every race in the world open.
- **Resume:** on reconnect it sends `resumeFrom` with the provider's last `seq`, so nothing is missed in a short drop; if the provider cannot resume, the state is refreshed from its REST snapshot endpoint, if it has one (a request upstream beside the stream).
- **Limits:** a cap on subscribed races (`ODDSFEED_MAX_KEYS`), since providers usually limit them.
- **Callers:** the server follows `/oddsfeed/stream?keys=<the on-air and next races>` and turns the messages into prices in our model (see below).

### A hypothetical MQTT API: track timing from a broker

Imagine a timing provider that publishes sectional times and positions during a race to an MQTT broker at `mqtts://timing.example.com:8883`, on topics such as `timing/<venue>/<race>/sectionals` and `timing/<venue>/<race>/positions`, with a retained message on `timing/<venue>/<race>/status`, and requires a client certificate.

In the gateway it is a stream upstream named, say, `timing`:

- **Settings:** `TIMING_URL=mqtts://timing.example.com:8883`, `TIMING_CERT` and `TIMING_KEY` (files mounted into the container).
- **Auth:** `ClientCert` (TLS with our certificate); some brokers add a username and password, which would be `TIMING_TOKEN` or a username setting.
- **Subscriptions:** the adapter lists the topic filters it may subscribe to (`timing/+/+/sectionals`, `timing/+/+/positions`, `timing/+/+/status`), which is the allowlist; a caller cannot make it subscribe to anything else on the broker.
- **Quality of service:** QoS 1 (each message delivered at least once) with a persistent session, so the broker keeps what it publishes while the gateway is briefly disconnected. QoS 1 can deliver a message twice, so the gateway passes on the broker's message identity where there is one and the layer above ignores repeats.
- **Retained messages** become the state at once: on subscribing, the broker sends the last status of each race, which is exactly what `/timing/state/<key>` serves.
- **Keys:** the topic's venue and race (`<venue>/<race>`), so a caller follows a race and gets all three kinds of message for it.
- **Callers:** the server follows `/timing/stream?keys=<races being shown>` and turns sectionals and positions into our model.

### The first real stream: TAB's WIFT

**Decided (Brendan, 2026-12-04):** TAB's WIFT (*Wagering Information Feed – Transaction*) comes through the gateway, with the gateway holding the session and the long poll: "I still would like it to come through the gateway - even if it's the gateway handling the long polling". It will be the first stream upstream, named `wift`. Nothing is built in this repository yet. TAB's documents, our analysis, a standard-library test client and a fake WIFT server are in `carmacoma/apiCollection`, `apis/wift/` (private, as are the hosts and access details).

WIFT replicates everything on TAB's wagering hosts: meetings, races, runners, pools, odds, dividends, fixed odds and trackside. A client opens a session and receives a snapshot of everything its filter allows. It then keeps asking for the changes, each request acknowledging the last change received. When nothing has changed, WIFT holds the request for up to 15 seconds. It's plain HTTP (form-encoded POSTs), so it is a stream without a WebSocket or MQTT library, and it keeps the standard-library rule below. We use its JSON output only (Brendan, 2026-12-04).

It fits the five points of "How a stream upstream works":

1. **One connection out:** one WIFT session.
2. **Healthy:** if there is no answer within 60 seconds, send the same acknowledgement again, and WIFT resends what was lost. After a 410 (the session has gone, e.g. 15 minutes of silence), open a new session and take a new snapshot. A 503 (WIFT replaying its data) is retried after 5 to 15 seconds.
3. **Latest state:** the replica the snapshot and the changes build. It is keyed by WIFT's stable `UniqueMeetingId`, `UniqueEventId` and `UniqueContestantId`, never by its row `Id`s, which change with every session and every WIFT server.
4. **Short history:** the gateway's own sequence numbers, because WIFT's start again with each session. A new session, and so a new snapshot, is a `reset` for every caller.
5. **As they are:** WIFT's JSON rows, untranslated. Joining them to our races (the venue's `SkyTrackCode`, the cross-reference) belongs in the server's racing data layer, as for every API.

Still open, and to be decided once WIFT has been tried on site:

- what a key is (a meeting with everything under it, or each instance);
- which information types the filter takes;
- how much memory the replica needs at its largest, late in the day.

### The standard library rule

The gateway uses only Go's standard library, which keeps what runs at the boundary small and under our eye. Go's standard library has no WebSocket or MQTT client, so streams need a decision (Brendan's):

1. **Keep the rule and write small clients.** A WebSocket client (the opening handshake, framing, pings) is a few hundred lines; an MQTT 3.1.1 client limited to what is needed (connect, subscribe, QoS 0 and 1, keep-alive, persistent session) is somewhat more. They would be tested against recordings of the real APIs and against a real broker in CI.
2. **Allow one vetted library for each protocol**, pinned, taken through the same care as npm packages (nothing published in the last week, a review of what it pulls in).

**Decided (Brendan, 2026-11-12): option 2, to start with**: [Gorilla WebSocket](https://github.com/gorilla/websocket) for WebSocket upstreams and [Eclipse Paho](https://github.com/eclipse-paho) for MQTT, "but we can revisit when it comes to time to implement against a real api". So the gateway stays standard library only until the first push API is built, and those two are its only exceptions. Paho has two Go clients, `paho.mqtt.golang` (MQTT 3.1 and 3.1.1) and `paho.golang` (MQTT 5); which one follows the broker's MQTT version. Whichever is taken is pinned and reviewed when it is added, and checked again then (its maintenance, what it pulls in).

## The racing data layer: where overlap is merged

Several APIs describe the same things. Venues come from TAB, the DigiAPI, Racing and Sports, Sky's track list and BetMakers; prices from TAB and BetMakers (and, in the example above, the odds feed); results from the DigiAPI and TAB; silks from Sky, TAB and Racing and Sports; tips from the tips feed, TAB and the DigiAPI. Choosing and merging is the layer above the gateway: today, inside the graphics server.

### Four parts

1. **Source adapters**, one for each API: each turns that API's raw answers (or stream messages) into **observations** in our own model (`Meeting`, `Race`, `Runner`, `Price`, `Result`, `Tip`, `Silk`, `SpeedMap`, `Sectional`, `Position`), each tagged with its source, the time the data was received (`x-data-at`) and the source's own identifiers. An adapter knows one API's format and nothing about the others. Adding an API is adding an adapter; no other feature changes.
2. **A cross-reference of identifiers**, grown from the venue registry. It already maps a venue across TAB's code, the DigiAPI's Bravo and Sky codes, Racing and Sports' track and Sky's track list. The same idea extends to races (a day, a venue, a race number) and runners (a race and a saddle number, checked against the horse's name, because a late scratching can renumber). Every observation is attached to our key for the thing it describes.
3. **A precedence table**, written down once instead of in if-chains: for each kind of value, which sources are used, in what order, and how old each may be before the next one is used.
4. **Provenance and disagreement**: each value we publish carries the source it came from and its age; when sources disagree about something that matters (a scratching, a result, a finishing order), it is recorded as a monitoring event, not silently resolved.

### The precedence table (an example)

| Value | Sources in order | When to fall back |
| --- | --- | --- |
| Win and place price | odds feed (stream); BetMakers; TAB | the one before is older than 5 s, or disconnected |
| Scratching | TAB; the DigiAPI | disagreement is an event |
| Result (placings) | the DigiAPI (fastest); TAB (confirms) | the DigiAPI's stands until TAB's arrives; a difference is an event |
| Sectionals, positions | timing (stream); Racing and Sports | timing has nothing for the race |
| Silk picture | Sky; TAB | Sky has no picture for the runner |
| Speed map | Racing and Sports | (only source) |
| Tips | the Tips Portal (which already imports the tips feed and TAB's own tips); TAB's own tips | there is no portal (`PORTAL_URL` empty) |

The table lives in one file in the server, is read by the merge step, and is what an operator or a new developer reads to know where a number on screen comes from. A new API adds rows to it.

### Where this layer lives

**In the graphics server, for now**, reorganised into `server/sources/<api>` (the adapters), the cross-reference (the venue registry, grown) and the merge step with the table, publishing to NATS as today. A separate service would be one more deployment in a proof of concept, with nothing yet to gain.

**A separate racing data service later**, between the gateway and the server, if a second consumer of merged data appears. The likely one is the Tips Portal, which today reads TAB's raw answers through the gateway and parses them itself; with a data service it would read our merged model instead. The layer is built so it can be lifted out: its inputs are the gateway's answers and streams, by address, and its output is our model.

## Adding a new API, in the end state

1. **Look at it**: with recording on, call it (or connect to it) for a day; keep the recordings for fixtures.
2. **The gateway adapter**: kind, protocol, auth and limits chosen from the shared pieces; the named questions (or topic filters, or subscription messages) it allows; what a reader may ask. One file and its tests.
3. **Settings** with the standard prefix, in the gateway's compose file; the compose test checks the pattern and that every setting read is listed.
4. **The source adapter** in the server: raw format in, observations out, tested against the recordings.
5. **Cross-reference**: how its identifiers map to ours (often by venue code and race number; by name where it has no codes, as Racing and Sports).
6. **Precedence rows** for the values it gives.
7. **Status and monitoring**: it appears on `/gateway/status` (and, for a stream, its connection state) without further work.

Today step 2 alone touches six files and none of steps 4 to 6 exist as such; the work below is what closes that gap.

## Decisions (Brendan, 2026-11-12)

1. **Streams use libraries**: Gorilla WebSocket and Eclipse Paho for MQTT, the gateway's only exceptions to the standard library, taken when the first push API is built and revisited then against the real API (see "The standard library rule").
2. **The gateway does not publish to NATS**: streams reach the graphics server over Server-Sent Events, and the server puts them into NATS, so the deployments stay apart.
3. **The racing data layer stays in the server** until a second consumer of merged data exists.
4. **Three priorities**: `on-air`, `warm` and `background`, as above.

## Order of work

Each step is a small pull request and leaves the system working:

1. **Shared auth** in the gateway. **Done (2026-11-12, `gateway/auth.go`):** one `bearerAuth` gives a fixed token or an OAuth client-credentials token, with the client sent in the form body (Racing and Sports) or as HTTP Basic auth with a scope (BetMakers); both upstreams use it and their copies are gone. "No auth" and "by address" need no code: an upstream with neither simply has no `Authorizer`. A client certificate is added when an upstream needs one.
2. **A shared GraphQL named-query piece**. **Done (2026-11-12, `gateway/graphql.go`):** the question and variable types, how a question becomes a GET, the common checks (date, ID, cursor, list) and `gqlUpstream`, which an upstream embeds for its name, rate, bearer auth and the serving of its questions to full keys only. Racing and Sports and BetMakers are now their questions, their time to live and (for BetMakers) the next-to-go window filled in before the questions are checked. A new GraphQL API is its questions, a `TTL` and a constructor (`gateway/graphql_test.go` defines a made-up one to show it).
3. **Provenance and priorities**. **Done (2026-11-12, `gateway/priority.go`, `gateway/README.md` "Priorities"):** every answer says `x-data-upstream` and `x-data-at`, and the server's client keeps them on each result (`Result.Upstream`, `Result.At`) for the data layer to record. A request says `x-gateway-priority`; each limiter is a queue that lets the highest priority out first (the rate unchanged), and a shared request waits at its most important caller's priority. The server asks with its races' freshness states (a race on air is `on-air`, selected and warm races `warm`) and marks the venue registry, crawls, the BetMakers survey and futures `background`. The DigiAPI's special case is now the rule for readers on every upstream: a reader is always background, and is sent away when its wait would pass 10 seconds. One difference from "Priorities and budgets" above: a full key's background request waits at the back rather than being refused, because the venue registry is made to wait out the DigiAPI's gaps and refusing it would stop it. Budgets (`<NAME>_BUDGET`) wait for step 4's settings shape.
4. **The standard settings shape**, with the old names still read. **Done (2026-11-12, `gateway/settings.go`, `gateway/README.md` "Settings"):** every upstream reads `<NAME>_URL`, `_SECONDS`, `_RPS` or `_INTERVAL_MS` and `_BUDGET`, and RAS and BetMakers `_TOKEN`, `_CLIENT_ID`, `_CLIENT_SECRET` and `_TOKEN_URL`; a new upstream's settings are one line in `upstreamSpecs`. The old names (`TAB_API_ROOT`, `GATEWAY_RPS`, `GATEWAY_LISTING_SECONDS`, `SKY_TRACKS_HOURS`) still work, a new name wins, and the start-up log lists the old ones in use; the compose file passes both, since compose cannot turn hours into seconds. The budget is in the engine: with a fifth of the hour left background requests stop, with none left every request does, and `/gateway/status` shows what is left. A gateway test checks the compose file against the real list of names, and another that no name is one the graphics server reads too (they share the NUC's `.env`): Sky's silks host is therefore `SILKS_HOST`, because `SILKS_URL` is the server's. A client certificate (`_CERT`, `_KEY`) waits for an upstream that needs one.
5. **A pilot of the precedence table** in the server for one overlapping value (prices or results), with the source shown on the monitoring page. **Done (2026-11-13, results):** `server/precedence.go` holds the table, with one row: results, from TAB then the DigiAPI (TAB's is the confirmed one, the DigiAPI's stands until it arrives), and `choose`, which applies a row (the first source with a value young enough, and the others that differ). `server/results.go` is the merge step, run after every load whether or not the DigiAPI's results are on; it replaces the if-chain in `digiresults.go`. Each race says `resultSource` (`tab` or `digiapi`) and `resultAt` (when that source's result first reached the server; TAB's time is the gateway's `x-data-at` of the meetings answer, from step 3). Each source's result is a `result` event, on its own subject (`gfx.monitor.event.result`), and a difference is a `result_disagreement` warning, once a race, instead of a log line. The monitoring page's **Results** tab shows every race of the last day with its result, the source it came from first, each source's time and how far ahead the DigiAPI was, with the disagreements tinted. Prices, scratchings and silks join the table one row at a time.
6. **The cross-reference for races and runners**, grown from the venue registry. **Done (2026-11-13, `server/xref.go`):** one cross-reference finds our key for what a source describes. A venue by any source's identifier the registry has matched (TAB's code, the DigiAPI's Bravo and Sky codes, Sky's track number, Racing and Sports' track number; an identifier two venues share finds neither, a Sky-only venue has no meeting of ours); a race by its meeting, number and start (no further apart than the caller allows); a runner by its saddle number checked against the horse's name (the runner of that name when the field was renumbered, none when the number is another horse's). The registry hands it a copy of its venues after loading and after each change, so nothing reads its file. Racing and Sports is the first to use it: the RAS meeting of a chosen TAB meeting is found by RAS's track number (by name only for a venue the registry has not matched to RAS), its races by number and start in that meeting, and each pace goes to the horse of that name; the gateway's `/ras/meetingspeedmaps` now asks each runner's `publishedName` for that. `gfx_xref_total{source,kind,result}` counts what it found. The DigiAPI's results, Sky's silks and BetMakers move onto it next, one at a time.
7. **Freshness from the caller only**: the adapters stop reading answers to set their time to live and the server's `x-max-age-ms` covers the races that matter, one upstream at a time, starting with TAB and the DigiAPI last. **TAB drafted (2026-11-13), not merged until measured on the NUC:** a race's copy is kept `gwRaceTTL` (2 minutes) whatever the race says, instead of 10 minutes to 20 seconds by its start and status; the meetings list, the form, the dates and next-to-go already had one time to live each, from the question. Measured by recording a racing day before and after (`GATEWAY_RECORD=/data/record`, `GATEWAY_RECORD_UPSTREAMS=tab`, `scripts/gateway-record.mjs --upstream tab`): the race questions an hour, and that the server's own races are unchanged (they come by `x-max-age-ms`).
7a. **BetMakers onto the cross-reference** (Brendan, 2026-11-13: after step 7), with the first feature that puts BetMakers' data beside TAB's (a prices row in the precedence table, or BetMakers' results on the Results tab). Until then BetMakers is a feed of its own (the trigger controller, keyed by BetMakers' own IDs) and nothing joins it to TAB's races. The venue registry would read BetMakers' day of meetings and match each to a TAB venue (by race type and name, checked against the state, as RAS's tracks are, unless BetMakers gives a stable track identifier); races and runners then go through the cross-reference unchanged (number and start; `tabNo` checked against the name).
8. **Recording** (built 2026-11-13 for the request upstreams, ahead of step 7, see "Recording"), then **streams** (the state, history and Server-Sent Events parts), when the first push API is real, with Gorilla WebSocket or Eclipse Paho for its connection (decision 1). The first is TAB's WIFT (decided 2026-12-04, "The first real stream: TAB's WIFT"): plain HTTP long polling, so it needs neither library.
9. **A separate data service**, only if a second consumer of merged data appears.

## Not in this design

- **Translating in the gateway**: no merging, no common format at the boundary (above).
- **Inbound webhooks**: a receiver of its own, not this gateway.
- **gRPC to callers**: they use HTTP with JSON, and Server-Sent Events for streams ([GRPC.md](GRPC.md), 2026-12-05).
- **A query language over all the sources** (GraphQL federation and the like): the named questions stay; a merged view is the data layer's output, not a query engine's.
