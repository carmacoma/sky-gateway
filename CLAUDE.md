# sky-gateway

The gateway and its stand-ins for the Sky racing systems. Owner: Brendan (GitHub carmacoma). Read `README.md` for the layout and how to run it, `gateway/README.md` for the settings and what each upstream serves, and `gateway/contract/README.md` before you change any status, header or error the gateway sends. The split from the graphics repository (why, the steps, what is still to do) is `docs/SKY-GATEWAY-SPLIT.md` in `carmacoma/2026-graphics-system-poc`; the gateway's design documents are in `docs/` here (`EGRESS-GATEWAY.md`, `data-sources.md`, moved 2026-12-03), and each outside API's own documentation is in `carmacoma/apiCollection` (`apis/<name>/`), where new findings about an API go. **Before working on an API, or asking it anything, read its folder there and use its skill in apiCollection's `.claude/skills/<name>/` if it has one (BetMakers: `.claude/skills/betmakers/`)**: much is already found and recorded, including what production has answered.

## Shape of it

- `gateway/` is the only thing that calls the outside APIs: cache, shared requests, rate limit, hourly budget, circuit breaker, a keyed HTTP contract with a `read` scope (the Tips Portal) and a `full` scope (the graphics server). A new upstream is one more file (`Upstream` in `upstream.go`; `tab.go` is the example).
- `sim/` answers like the APIs when they cannot be reached, at their real paths, so a caller changes only its base address. `fixtures/` is their dummy data.
- Each of `gateway` and `sim` is its own Go module, standard library only, with nothing shared between them or with the callers. The callers (graphics server, Tips Portal) reach the gateway by HTTP at an address, never by a compose service name or by reading its data.
- The images are `ghcr.io/carmacoma/sky-gateway/{gateway,sim}`, built from this repository by CI.

## Rules Brendan has set

- **Dummy data lives here, not in the graphics repository** (2026-12-03). The recordings and fixtures are only stand-in data for when the API is down, not reachable or not permitted; the graphics system gets them by asking the `sim` image. The checked-in fixtures are baked into it; a local recording is mounted with `gateway/docker-compose.recording.yml`.
- **The contract is changed on purpose.** A change to a status, header, error text or path fails `contract_test.go` until the case, `gateway/contract/VERSION` and `DIGEST` (`gateway/contract/digest.sh > gateway/contract/DIGEST`) are changed together: a new case or header is a minor version, a changed or removed one is a major version and every caller's copy must be updated. Add a case before any other repository relies on behaviour the cases do not cover.
- **Images are pinned by the callers, never `latest`.** CI publishes `sha-<7>` on every merge to `main` and `X.Y.Z` on a `v*` tag. A new package needs the `org.opencontainers.image.source` label (the publish job sets it), or the workflow's token is refused.
- **Standard library only** in both modules; the pinned Go version is in each `go.mod` and CI reads it from there. The linter is golangci-lint v2, pinned in the workflow, configured in `.golangci.yml`. Engineering practice follows the Go skills in the graphics repository's `.kiro/skills/` (`go-best-practices`, `go-rest-api-clients`).
- TAB has given Sky access to its API (Sky Racing is wholly owned by TAB; Brendan, 2026-12-03): it is open from the Sky facility where the NUC and the Testbox are, whose exit IP TAB allows. `api.beta.tab.com.au` is TAB's official production API despite the name. Elsewhere (a cloud session, CI) the bot protection still applies: don't spoof a browser to get past it; use the stand-ins. Details: `apis/tab/` in `carmacoma/apiCollection`.
- Credentials are never committed: keys come from `GATEWAY_CLIENTS` and each upstream's `<NAME>_TOKEN` or client settings. The development keys written in the compose file make the gateway log a warning; real ones are made with `openssl rand -hex 16`.
- Work in small PRs off `main`; CI runs everything. Run `gofmt -l`, `go vet` and `go test ./...` in each module you touched before a PR, and `scripts/compose.test.sh` for a compose change.
- A change that a caller must follow (a contract change, a new image tag it should take) gets a matching pull request in that caller's repository: say so in this one.
- Check what is already done before you start: `git log`, open PRs, and the plan in the graphics repository.

## Open

- A recording switch for the gateway that replaces the graphics server's own recorder (stage 2 of the plan), and the removal of `gateway/`, `sim/` and `server/fakeapi/` from the graphics repository (step 5). `fakeapi/` is gone (step 2, 2026-12-04): `sim` is the only stand-in.
- The Tips Portal's half of the contract (step 6).
- An upstream that pushes (a WebSocket feed, an MQTT broker) is designed but not built: the paths `/<name>/state/<key>` and `/<name>/stream` are reserved (`gateway/contract/README.md`) and the design is `docs/EGRESS-GATEWAY.md`, "APIs that push: streams". The first will be TAB's WIFT feed (Brendan, 2026-12-04), through the gateway, which holds the session and the long poll; JSON only. Its notes and a test client are in `carmacoma/apiCollection`, `apis/wift/`.
