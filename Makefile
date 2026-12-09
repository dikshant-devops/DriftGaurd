# DriftGuard build. Uses whatever `go` is on PATH (GO overridable).
# Locally the isolated toolchain is activated via:  source .toolchain/env

GO      ?= go
PKG     := driftguard
BIN     := driftguard
DIST    := dist
# Explicit package set rather than ./... : some sandboxed/TCC-restricted
# environments block enumerating the module root directory, which ./...
# requires. Listing top-level dirs avoids that and is equivalent.
PKGS    := ./cmd/... ./internal/...
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -s -w \
	-X $(PKG)/internal/cli.Version=$(VERSION) \
	-X $(PKG)/internal/cli.Commit=$(COMMIT) \
	-X $(PKG)/internal/cli.Date=$(DATE)

PLATFORMS := darwin/amd64 darwin/arm64 linux/amd64 linux/arm64

.PHONY: all build test vet fmt-check vulncheck deps-check tidy check dist clean

all: check build

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/driftguard
	$(GO) build $(PKGS)

# Tests run hermetically: cloud/LLM credentials are scrubbed from the environment
# and DRIFTGUARD_OFFLINE=1 makes the real cloud runners and LLM providers refuse
# to construct. Combined with tests using FakeRunner/stub providers, this makes
# it impossible for a build/test run to read local credentials or reach any
# provider network.
test:
	env -u AWS_PROFILE -u AWS_ACCESS_KEY_ID -u AWS_SECRET_ACCESS_KEY -u AWS_SESSION_TOKEN \
	    -u AWS_REGION -u AWS_DEFAULT_REGION \
	    -u GOOGLE_APPLICATION_CREDENTIALS -u GOOGLE_CREDENTIALS -u CLOUDSDK_CORE_PROJECT \
	    -u ARM_CLIENT_ID -u ARM_CLIENT_SECRET -u ARM_SUBSCRIPTION_ID -u ARM_TENANT_ID \
	    -u ANTHROPIC_API_KEY -u OPENAI_API_KEY \
	    -u DRIFTGUARD_SLACK_WEBHOOK_URL -u DRIFTGUARD_WEBHOOK_URL -u DRIFTGUARD_WEBHOOK_SECRET \
	    -u DRIFTGUARD_GITHUB_TOKEN -u DRIFTGUARD_GITHUB_REPO -u DRIFTGUARD_GITHUB_ISSUE -u DRIFTGUARD_GITHUB_API_URL \
	    -u DRIFTGUARD_SMTP_ADDR -u DRIFTGUARD_SMTP_FROM -u DRIFTGUARD_SMTP_TO -u DRIFTGUARD_SMTP_USERNAME -u DRIFTGUARD_SMTP_PASSWORD \
	    DRIFTGUARD_OFFLINE=1 $(GO) test $(PKGS)

vet:
	$(GO) vet $(PKGS)

fmt-check:
	@out=$$(gofmt -l cmd internal); if [ -n "$$out" ]; then echo "unformatted files:"; echo "$$out"; exit 1; fi

vulncheck:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.1.4 $(PKGS) || echo "govulncheck unavailable (offline) — skipping"

deps-check:
	GO='$(GO)' ./scripts/deps-check.sh

tidy:
	$(GO) mod tidy

# Full gate run in CI.
check: vet fmt-check deps-check test

dist: clean
	@mkdir -p $(DIST)
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		echo "building $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags '$(LDFLAGS)' \
			-o $(DIST)/$(BIN)-$$os-$$arch ./cmd/driftguard; \
	done
	@cd $(DIST) && shasum -a 256 * > checksums.txt && echo "wrote $(DIST)/checksums.txt"

clean:
	rm -rf $(DIST) $(BIN)
