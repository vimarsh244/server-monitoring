# syntax=docker/dockerfile:1

# ---------- build ----------
FROM golang:1.27-alpine AS build
ARG VERSION=0.1.0
WORKDIR /src

# Cache module downloads separately from source changes.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Cross-compile the agent for the machines Vitals targets, then embed those
# binaries into the hub. That is what lets /install.sh work without GitHub
# releases or any external download host.
RUN mkdir -p server/agentbin && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -buildid= -X main.version=${VERSION}" -o server/agentbin/vitals-agent-linux-amd64 ./agent && \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -buildid= -X main.version=${VERSION}" -o server/agentbin/vitals-agent-linux-arm64 ./agent && \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -ldflags "-s -w -buildid= -X main.version=${VERSION}" -o server/agentbin/vitals-agent-linux-armv7 ./agent && \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -buildid= -X main.version=${VERSION}" -o /out/vitals ./server

# ---------- runtime ----------
FROM alpine:3.23
# sqlite is included so the backup command documented in the README works
# inside the container. No su-exec is needed: the image runs as non-root.
RUN apk add --no-cache ca-certificates tzdata sqlite && \
    addgroup -S -g 10001 vitals && \
    adduser -S -D -H -u 10001 -G vitals vitals && \
    mkdir -p /data && chown vitals:vitals /data && chmod 0700 /data

WORKDIR /app
COPY --from=build /out/vitals /usr/local/bin/vitals
COPY --chmod=0755 docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh

ENV PORT=8080 \
    VITALS_DB=/data/vitals.db
VOLUME ["/data"]
EXPOSE 8080

# The hub runs as UID/GID 10001 from the first instruction. A named volume
# mounted at /data inherits this ownership; a host bind mount must be owned by
# 10001:10001 (see README).
USER 10001:10001

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -q -O /dev/null "http://127.0.0.1:${PORT}/healthz" || exit 1

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
