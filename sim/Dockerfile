# The simulator (sim/). The build context is this folder. Not started by default: see the sim profile in docker-compose.yml.
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 go build -o /out/sim .

FROM alpine:3.22
WORKDIR /app
COPY --from=build /out/sim /app/sim
# Not run as root. The recording or crawl it replays is mounted read-only under /fixtures.
USER 65534:65534
ENV LISTEN=:8095 SIM_DATA=/fixtures/live SIM_FIXTURES=/fixtures
EXPOSE 8095
HEALTHCHECK --interval=30s --timeout=3s CMD wget -q -O /dev/null http://localhost:8095/__sim/info || exit 1
ENTRYPOINT ["/app/sim"]
