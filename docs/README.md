# Design documents

| | |
| --- | --- |
| [EGRESS-GATEWAY.md](EGRESS-GATEWAY.md) | the gateway's design for many outside APIs: the upstream model, settings, freshness, priorities and budgets, recording, APIs that push, where overlapping data is merged |
| [GRPC.md](GRPC.md) | why the gateway and its callers use HTTP with JSON and Server-Sent Events, not gRPC (decided 2026-12-05) |
| [data-sources.md](data-sources.md) | combining data from more than one API, and simulating the sources (the reasons for `sim/`) |

**Each outside API's own documentation** (what it is, access, limits, endpoints, our findings from crawling it) is in `carmacoma/apiCollection` (private), one folder per API: `apis/tab`, `apis/digiapi`, `apis/ras`, `apis/betmakers`, `apis/silks` and so on. Code comments here that name `docs/DIGIAPI.md`, `docs/RAS.md`, `docs/BETMAKERS.md` or `docs/betmakers` mean those pages, now at `apis/<name>/NOTES.md` (and BetMakers' own docs at `apis/betmakers/vendor-docs/`) in that repository.
