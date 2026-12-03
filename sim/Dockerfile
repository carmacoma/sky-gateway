# The simulator (sim/). The build context is the REPOSITORY ROOT (docker build -f sim/Dockerfile .), because the checked-in TAB fixtures (fixtures/) are baked into the image.
# Not started by default: see the sim profile in gateway/docker-compose.yml.
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY sim/go.mod ./
COPY sim/*.go ./
RUN CGO_ENABLED=0 go build -o /out/sim .

FROM alpine:3.22
WORKDIR /app
COPY --from=build /out/sim /app/sim
# The checked-in fixtures (a real Randwick race 1 and the day's meetings, the rest made up). A recording or crawl to replay instead is mounted over /fixtures, read-only
# (gateway/docker-compose.recording.yml). Not run as root.
COPY fixtures /fixtures
USER 65534:65534
ENV LISTEN=:8095 SIM_DATA=/fixtures/live SIM_FIXTURES=/fixtures
EXPOSE 8095
HEALTHCHECK --interval=30s --timeout=3s CMD wget -q -O /dev/null http://localhost:8095/__sim/info || exit 1
ENTRYPOINT ["/app/sim"]
