# The gateway's HTTP contract

What every caller of the gateway (the graphics server, the Tips Portal) may rely on: the paths, the keys and scopes, the request headers, the response headers, the errors. The
gateway owns it. It is a folder of **cases** (`cases/*.json`): one request and the response it must get. The gateway's own test (`../contract_test.go`) runs every case
against the real handler, so a change to a status, a header or an error text fails there until the case, `VERSION` and `DIGEST` are changed on purpose. The graphics server and
the Tips Portal keep a **pinned copy** of the cases and test their own clients against it. The published gateway image carries the folder at `/app/contract`, so a copy can be checked against the image it is pinned to.

## Version

`VERSION` is `major.minor.patch`. `DIGEST` is the hash of the case files (`digest.sh` makes it); the test fails if the cases and `DIGEST` disagree, so no case changes unnoticed.

- a **new case**, or a new header or field: minor.
- a **changed or removed** case (a status, a header's name or value, an error text, a path): major, and every consumer's copy has to be updated.
- a fix to a case's wording (`about`) that changes no request or response: patch.

## Requests

Every request is a `GET` (anything else is a 405). `GET /healthz` needs no key. Every other path needs `x-gateway-key`; the key says who the caller is and what it may ask for.

| Scope                        | Holder              | May ask for                                                                                                                              |
| ---------------------------- | ------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| `read`                       | the Tips Portal     | only the paths an upstream lists for readers; always background priority; `x-gateway-force` is ignored                                   |
| `full`                       | the graphics server | any path under the upstream's API with its own query; may set a priority and force a refresh (still shared, limited and under the breaker) |

For TAB, the paths a reader may ask for (covered by cases) are the list of dates, a day's meetings and one race of a day; the rest of TAB's API, a race's form for one, is for a `full` key.

A path is `/<upstream>/<the upstream's own path>` (`/tab/v1/tab-info-service/racing/dates/...`). `GET /gateway/status` and `GET /metrics` (Prometheus text) take any valid key.

| Request header                       | Meaning                                                                                                              |
| ------------------------------------ | -------------------------------------------------------------------------------------------------------------------- |
| `x-max-age-ms: N`                    | wait for a copy no older than N ms (never more often than the gateway's minimum gap, 2 s)                            |
| `x-gateway-fresh: ttl`               | wait for a copy within the data's own time to live                                                                   |
| `x-gateway-force: 1`                 | refresh even if the copy is fresh (full keys only)                                                                   |
| `x-gateway-priority: on-air\|warm\|background` | how much the request matters when an upstream's turns are short; a full key naming none is `warm`; a read key is always `background` |

A read with none of these is answered from the gateway's copy however old, and a refresh is started in the background.

## Responses

A successful answer is the upstream's JSON, with its links rewritten to point at the gateway, and:

| Response header   | Meaning                                                                                          |
| ----------------- | ------------------------------------------------------------------------------------------------ |
| `x-data-upstream` | which of the gateway's upstreams (`tab`)                                                         |
| `x-data-origin`   | which host answered, so a stand-in can be told from the real API                                 |
| `x-data-at`       | when the gateway received the data (RFC 3339, nanoseconds): true however long the answer is kept |
| `x-data-age-ms`   | how old the copy is                                                                              |
| `x-data-stale`    | `1` when the copy is past its time to live, or served because the upstream could not be asked    |
| `x-data-fetched`  | `1` when this request made an upstream call                                                      |
| `x-data-error`    | the reason, on one line, when what comes back is an older copy                                   |
| `Cache-Control`   | always `no-store`                                                                                |

An error is JSON, `{"error": "<text>"}`, with these statuses:

| Status | When                                                                                                                          |
| ------ | ----------------------------------------------------------------------------------------------------------------------------- |
| 403    | no key, or a key nobody holds (`Forbidden`, the same for both)                                                                |
| 405    | not a `GET` (`GET only`)                                                                                                      |
| 404    | no such upstream; not a path served here (including a reader asking for what is not listed for readers); not collected (cache-only mode); or the upstream has no such data |
| 401, 400, ... | the upstream's definite answer for a URL (a malformed query, a page that needs a login) passes through with the same code |
| 502    | the upstream failed and the gateway holds no copy                                                                             |
| 503    | the gateway will not call the upstream now: its budget for the hour is spent, or a reader's turn would wait too long. `Retry-After` says when to ask again |

## Reserved: upstreams that push

Today every upstream is request and answer. Two paths are reserved for an upstream that pushes (`docs/EGRESS-GATEWAY.md`, "APIs that push: streams"); there are no cases until one exists:

- `GET /<name>/state/<key>`: the latest message, an ordinary cached and scoped question.
- `GET /<name>/stream?keys=...&since=<seq>`: Server-Sent Events with the gateway's own sequence numbers, and a `reset` event when a caller has fallen too far behind.

## Not covered by the cases (so not promised yet)

The order in which waiting calls are let out by priority (it cannot be seen in one answer); the 503 for a spent budget or a busy queue and its `Retry-After`; the other upstreams' own paths (`ras`, `betmakers`, `digiapi`, the tips feed, the silks route, which needs no key); `GATEWAY_PUBLIC_BASE` and `X-Forwarded-Proto` for the links. Add a case before relying on one of these from another repository.

## Using a copy

A consumer keeps the whole folder (`cases/`, `VERSION`, `DIGEST`) at a pinned version and drives its own client against the cases: it sends the request headers a case lists and checks what its client makes of the response. The `client` block of a case (optional) says what the graphics server's client must make of it. A consumer's test also hashes its copy and compares it with `DIGEST`, and its CI compares the copy with the `/app/contract` of the gateway image it runs, so a copy that has gone stale, or been edited by hand, fails.
