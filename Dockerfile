FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY internal ./internal
COPY cmd ./cmd
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/muse-bridge-relay ./cmd/relay

FROM alpine:3.21
RUN apk add --no-cache ca-certificates wget
COPY --from=builder /out/muse-bridge-relay /usr/local/bin/muse-bridge-relay
ENV PORT=8080
ENV BRIDGE_HEARTBEAT_SECS=25
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD wget -qO- http://127.0.0.1:${PORT}/health || exit 1
ENTRYPOINT ["/usr/local/bin/muse-bridge-relay"]
