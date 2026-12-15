FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY internal ./internal
COPY cmd ./cmd
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/muse-bridge-relay ./cmd/relay && \
    mkdir -p /out/downloads && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/downloads/muse-bridge-listener-linux-amd64 ./cmd/listener && \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o /out/downloads/muse-bridge-listener-linux-arm64 ./cmd/listener

FROM alpine:3.21
RUN apk add --no-cache ca-certificates wget
COPY --from=builder /out/muse-bridge-relay /usr/local/bin/muse-bridge-relay
COPY --from=builder /out/downloads /usr/local/share/muse-bridge-downloads
ENV PORT=8080
ENV BRIDGE_HEARTBEAT_SECS=25
ENV BRIDGE_DOWNLOADS_DIR=/usr/local/share/muse-bridge-downloads
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD wget -qO- http://127.0.0.1:${PORT}/health || exit 1
ENTRYPOINT ["/usr/local/bin/muse-bridge-relay"]
