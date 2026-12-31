VERSION ?= 0.1.0
LDFLAGS := -s -w -buildid= -X main.version=$(VERSION)
GO ?= go

.PHONY: all agents hub build test fmt vet run clean

all: build

# Build the three Linux agent binaries and embed them into the hub.
agents:
	mkdir -p server/agentbin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o server/agentbin/vitals-agent-linux-amd64 ./agent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o server/agentbin/vitals-agent-linux-arm64 ./agent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o server/agentbin/vitals-agent-linux-armv7 ./agent

hub:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/vitals ./server

build: agents hub
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/vitals-agent ./agent

test:
	$(GO) test ./...

fmt:
	gofmt -w server agent

vet:
	$(GO) vet ./...

# Local development hub. Override the defaults with your own environment.
run:
	@mkdir -p data
	ADMIN_PASSWORD="$${ADMIN_PASSWORD:-dev-admin-password}" \
	AGENT_KEY="$${AGENT_KEY:-dev-agent-key-0123456789}" \
	SESSION_SECRET="$${SESSION_SECRET:-dev-session-secret-0123456789}" \
	COOKIE_SECURE="$${COOKIE_SECURE:-false}" \
	VITALS_DB="$${VITALS_DB:-./data/vitals.db}" \
	./bin/vitals

clean:
	rm -rf bin data
	rm -f server/agentbin/vitals-agent-linux-*
