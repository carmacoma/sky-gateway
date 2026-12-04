# sky-gateway

The one place the Sky racing systems call outside APIs from. The graphics server (`carmacoma/2026-graphics-system-poc`) and the Tips Portal (`carmacoma/tips-portal`) ask the gateway for an API's data instead of calling the API themselves; the gateway caches, shares, rate limits, backs off and says in headers where each answer came from. It was extracted from the graphics repository on 2026-12-03 with its history (`git blame` still works); the plan and its reasons are in `docs/SKY-GATEWAY-SPLIT.md` in that repository.

| Folder | What | Image |
| --- | --- | --- |
| [`gateway/`](gateway/README.md) | the gateway service (Go, standard library only, port 8081) | `ghcr.io/carmacoma/sky-gateway/gateway` |
| [`sim/`](sim/README.md) | stand-ins for the outside APIs (TAB, the tips feed, the Data-DigiAPI) with a clock and failure switches, port 8095 | `.../sim` |
| `fakeapi/` | the older, smaller fake TAB API, port 8090 | `.../fakeapi` |
| `fixtures/` | the checked-in dummy data (a real Randwick race 1, the day's meetings, made-up fields elsewhere), baked into the `sim` and `fakeapi` images | |
| [`gateway/contract/`](gateway/contract/README.md) | the HTTP contract every caller may rely on: cases, `VERSION`, `DIGEST` | in the gateway image at `/app/contract` |
| `scripts/` | `compose.test.sh` (the compose files), `docker-smoke.sh` (build and start the three images), `no-outside.sh` (the offline world: every upstream answered by `sim`, with no route out) | |

Each of `gateway`, `sim` and `fakeapi` is its own Go module. There is no shared code between them and none with the callers: the only link is HTTP.

## Run it

Without Docker (each from its own folder):

```sh
cd gateway && GATEWAY_CLIENTS='graphics:<16+ character key>:full,portal:<another>' go run .   # :8081; it refuses to start with no client
cd sim && go run .                                                                            # :8095, serves the baked-in fixtures
```

With Docker, from the repository's folder (the published images are used; `--build` builds this checkout's):

```sh
docker compose -f gateway/docker-compose.yml up --build -d                  # the gateway
docker compose -f gateway/docker-compose.yml --profile sim up --build -d    # and the simulator; point the gateway at it with TAB_URL=http://sim:8095/v1/tab-info-service/racing/dates/
docker compose -f gateway/docker-compose.yml -f gateway/docker-compose.recording.yml --profile sim up -d   # the simulator replaying a recording put in fixtures/live
```

Settings, scopes, headers and what each upstream serves: [`gateway/README.md`](gateway/README.md). Ports: 8081 gateway, 8090 fakeapi, 8095 sim.

## Test

```sh
cd gateway && go test ./...    # also sim and fakeapi
scripts/compose.test.sh        # the compose files render and are separate deployments (needs docker)
scripts/docker-smoke.sh        # builds and starts all three images, checks each answers (needs docker, curl, ports 8081, 8090, 8095)
scripts/no-outside.sh          # the gateway and sim in a network namespace with no route out: every upstream answers from sim, through SIM_WINDOW=60m (needs go, curl, python3, unshare; no docker)
```

CI (`.github/workflows/ci.yml`) runs `go vet`, `go test -race` and `golangci-lint` for each module, the compose test, the Docker smoke test and the no-outside test on every pull request, and publishes the images on every push to `main`.

## Images and versions

Every merge to `main` publishes the three images to the GitHub container registry (public, no login to pull) tagged `sha-<first seven of the commit>`. A `v*` tag also publishes `X.Y.Z`. There is no `latest`: the graphics repository and the Tips Portal pin an exact tag (`SKY_GATEWAY_TAG`) and change it on purpose, in a pull request of their own.

## The contract

`gateway/contract/` is the gateway's promise to its callers: one request and the response it must get, for each case. The gateway tests itself against it; each caller keeps a pinned copy and tests its own client against it, and its CI compares the copy with `/app/contract` of the image it runs. Changing a case is a deliberate act: see [`gateway/contract/README.md`](gateway/contract/README.md) for `VERSION` and `DIGEST`.

## Design documents

[`docs/`](docs/README.md): [EGRESS-GATEWAY.md](docs/EGRESS-GATEWAY.md) (priorities, budgets, upstreams that push, where overlap is merged) and [data-sources.md](docs/data-sources.md) (combining sources, and why the simulator). Each outside API's own documentation (DigiAPI, RAS, BetMakers, ...) is in `carmacoma/apiCollection`.

## Still in the graphics repository

The graphics server's recorder still writes its own recordings; moving recording into the gateway is stage 2 of the plan.
