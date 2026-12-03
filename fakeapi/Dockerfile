# The fake TAB API. The build context is the REPOSITORY ROOT (docker build -f fakeapi/Dockerfile .), because the checked-in TAB fixtures (fixtures/) are baked into the image.
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY fakeapi/go.mod ./
COPY fakeapi/*.go ./
COPY fakeapi/recording ./recording
RUN CGO_ENABLED=0 go build -o /out/fakeapi .

FROM alpine:3.22
WORKDIR /app
COPY --from=build /out/fakeapi /app/fakeapi
# The checked-in fixtures. A recording to replay instead is mounted over /app/fixtures, read-only (gateway/docker-compose.recording.yml).
COPY fixtures /app/fixtures
USER 65534:65534
ENV FAKE_DATA=/app/fixtures/live FAKE_FIXTURES=/app/fixtures
EXPOSE 8090
ENTRYPOINT ["/app/fakeapi"]
