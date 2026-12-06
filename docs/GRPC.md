# gRPC between the gateway and its callers: not used

**Decided 2026-12-05 (Brendan).** The gateway and its callers (the graphics server, the Tips Portal) keep talking over HTTP with JSON, as the contract in `gateway/contract/` describes. For push data they use Server-Sent Events. gRPC was considered and not taken. Look at this again only if one of the conditions under "When to look again" comes true.

## The question

Should the graphics server (`server/gwclient.go` in `carmacoma/2026-graphics-system-poc`) and the Tips Portal talk to the gateway over gRPC instead of HTTP and JSON?

## Why not

1. **The gateway does not translate.** It returns each upstream's own JSON, changing only the links ([EGRESS-GATEWAY.md](EGRESS-GATEWAY.md), "What the gateway is, and is not"). gRPC's value comes from protobuf types, which leaves two choices. One is to wrap the upstream's JSON in a `bytes` field: all of gRPC's cost and none of its typing. The other is to write `.proto` messages for TAB, BetMakers, RAS, the DigiAPI and the rest. That turns the gateway into the translator the design rules out, and makes every change in an upstream's format a proto change in three repositories.
2. **Standard library only.** Both modules use only Go's standard library. The only planned exceptions are Gorilla WebSocket and Paho, for push upstreams (EGRESS-GATEWAY.md, "The standard library rule"). gRPC would add `google.golang.org/grpc`, `google.golang.org/protobuf` and the `protoc` code generator to the gateway and to the graphics server, and `@grpc/grpc-js` to the Tips Portal, through its package rules (`scripts/safe-npm.sh`).
3. **The contract is HTTP.** `gateway/contract/` holds request and response cases, guarded by `VERSION` and `DIGEST`. Each caller keeps a pinned copy (`server/contract/` in the graphics repository, checked against the image by `scripts/contract-check.sh`, and the Tips Portal's copy). What the contract means lives in HTTP headers:
   - sent by callers: `x-max-age-ms`, `x-gateway-fresh`, `x-gateway-force`, `x-gateway-priority`;
   - sent back by the gateway: `x-data-stale`, `x-data-age-ms`, `x-data-origin`, `x-data-at`, `x-data-error`.

   Moving to gRPC means rewriting all of it as gRPC metadata and status codes in every repository, with nothing gained in behaviour.
4. **Speed is not the limit.** The server polls, the gateway's shortest gap between requests to an upstream is 2 s, and each upstream's own rate limit and round trip are much bigger than a hop on the LAN. Fast messages inside the graphics system, such as the 200 ms heartbeat and the CasparCG bridge, already go over NATS.
5. **Plain HTTP is easy to work with.** Any path can be fetched with `curl` and a key. This matters when debugging, and for the edge reference numbers quoted to Tabcorp. `/metrics` is Prometheus text, `/healthz` is what compose checks, and the graphics repository's Caddy proxy passes it through unchanged. gRPC needs HTTP/2 end to end, `grpcurl` and server reflection, and its own health protocol. The aim in the graphics repository is that the systems know each other only by REST.
6. **Streaming is already decided.** gRPC's server streaming is the strongest case for it, as a way to deliver WIFT. Push data goes over Server-Sent Events instead (`GET /<name>/stream?since=<seq>`, EGRESS-GATEWAY.md, "How callers get stream data"; decision 2 of 2026-11-12). SSE is in the standard library, works the same in Node, and uses the same keys, scopes and logging as every request. gRPC streams do not replay missed messages, so the gateway would still need its own `since` and `reset` handling.

## When to look again

- **The racing data layer leaves the graphics server** to become a typed service with more than one consumer (EGRESS-GATEWAY.md, step 9). Then a schema-first API between that service and its consumers is worth weighing, gRPC among the options. Typed JSON (OpenAPI or JSON Schema next to the contract cases) would fit the existing tooling better.
- **A caller needs high-volume, low-latency calls** that NATS or HTTP cannot carry. Nothing does today.

## What to do instead

- **Typed answers:** callers decode the upstream JSON into their own types, which is the right place for it. If more checking is wanted, add JSON Schemas for the paths readers may ask for to the contract cases. No change of protocol is needed.
- **Contract drift:** already covered by the versioned cases and `contract-check.sh`.
- **Push data:** build the SSE stream as designed when WIFT arrives.
