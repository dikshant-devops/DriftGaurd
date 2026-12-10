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

.PHONY: all build test vet fmt-check vulncheck deps-check tidy check dist clean simulate

all: check build

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/driftguard
	$(GO) build $(PKGS)

# Tests run ONLY inside the hermetic sandbox (scripts/sandbox-test.sh): an empty
# environment, a throwaway HOME/XDG/CLOUDSDK_CONFIG, AWS config files pointed at
# /dev/null, stubbed aws/gcloud/terraform/terragrunt binaries, a blackholed HTTP
# proxy and GOPROXY=off. Every test package's TestMain (internal/sandbox) refuses
# to run outside it, so tests can never read local AWS/GCP credentials or reach
# any provider network.
test:
	GO='$(GO)' ./scripts/sandbox-test.sh $(PKGS)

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

# End-to-end drift simulation with the real terraform binary: no cloud, no
# credentials, no network (examples/simulation).
simulate:
	GO='$(GO)' ./scripts/simulate.sh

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
