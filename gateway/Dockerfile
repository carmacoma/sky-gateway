# The gateway service. The build context is this folder.
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 go build -o /out/gateway .

FROM alpine:3.22
WORKDIR /app
# CA certificates for HTTPS calls to the upstream APIs.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/gateway /app/gateway
# The HTTP contract (contract/README.md): carried in the image so a consumer's pinned copy can be checked against the image it runs.
COPY contract /app/contract
# The cache lives in /data, which a volume keeps between runs. Not run as root.
RUN mkdir /data && chown 65534:65534 /data
ENV GATEWAY_DATA_DIR=/data GATEWAY_ADDR=:8081
VOLUME /data
USER 65534:65534
EXPOSE 8081
HEALTHCHECK --interval=30s --timeout=3s CMD wget -q -O /dev/null http://localhost:8081/healthz || exit 1
ENTRYPOINT ["/app/gateway"]
