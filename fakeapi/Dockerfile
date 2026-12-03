# The fake TAB API. The build context is this folder.
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY recording ./recording
RUN CGO_ENABLED=0 go build -o /out/fakeapi .

FROM alpine:3.22
WORKDIR /app
COPY --from=build /out/fakeapi /app/fakeapi
USER 65534:65534
EXPOSE 8090
ENTRYPOINT ["/app/fakeapi"]
