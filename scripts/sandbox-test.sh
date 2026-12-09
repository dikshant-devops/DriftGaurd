#!/usr/bin/env bash
# Hermetic test sandbox for DriftGuard.
#
# Runs `go test` inside a throwaway sandbox where NO real cloud credentials,
# cloud CLIs, IaC binaries, or outbound network are reachable. This is the
# only supported way to run the test suite (make test uses it, and every test
# package's TestMain refuses to run outside it via internal/sandbox).
#
# Guarantees inside the sandbox:
#   - empty environment (env -i) plus a small allowlist; no AWS_*/GOOGLE_*/
#     ARM_*/API-key/token variables can leak in from your shell
#   - HOME, XDG_CONFIG_HOME, CLOUDSDK_CONFIG point at empty temp dirs, so
#     ~/.aws, ~/.config/gcloud and ~/.config/driftguard are never read
#   - AWS_CONFIG_FILE / AWS_SHARED_CREDENTIALS_FILE = /dev/null; instance
#     metadata disabled
#   - PATH = stub dir + Go toolchain + /usr/bin:/bin only; aws, gcloud,
#     terraform, terragrunt, tofu, pulumi, tflint, ... resolve to stubs that
#     fail loudly instead of the real binaries
#   - HTTP(S) proxies point at a closed port (localhost/httptest still works)
#     and GOPROXY=off, so nothing dials out
#   - git ignores your global/system config (no signing, no credential helper)
#   - test results are never cached (-count=1). The sandbox guard runs in
#     TestMain before Go's test log starts tracking env reads, so a cached
#     sandboxed pass could otherwise be replayed for a plain, un-sandboxed
#     `go test`. With no cached passes, every run re-executes the guard.
#
# Usage:
#   scripts/sandbox-test.sh                       # all packages
#   scripts/sandbox-test.sh ./internal/engine -run TestNotifyOnlyInvariant -v
set -euo pipefail

GO="${GO:-go}"
if ! command -v "$GO" >/dev/null 2>&1 && [ -x "$(dirname "$0")/../.toolchain/go/bin/go" ]; then
	# Fresh shell without `source .toolchain/env`: use the isolated toolchain.
	GO="$(cd "$(dirname "$0")/.." && pwd)/.toolchain/go/bin/go"
	export GOROOT="${GO%/bin/go}"
	export GOCACHE="${GOCACHE:-${GOROOT%/go}/gocache}" GOPATH="${GOPATH:-${GOROOT%/go}/gopath}"
fi
GO_BIN="$(command -v "$GO")" || { echo "sandbox: go not found (GO=$GO); run 'source .toolchain/env'" >&2; exit 1; }

# Resolve Go's own dirs BEFORE switching HOME, so the build/module caches keep
# working inside the sandbox.
GOROOT_V="$("$GO_BIN" env GOROOT)"
GOCACHE_V="$("$GO_BIN" env GOCACHE)"
GOMODCACHE_V="$("$GO_BIN" env GOMODCACHE)"
GOPATH_V="$("$GO_BIN" env GOPATH)"
GOFLAGS_V="$("$GO_BIN" env GOFLAGS)"
CGO_V="$("$GO_BIN" env CGO_ENABLED)"

# Module downloads (Go module proxy only — never a cloud provider) happen
# before entering the sandbox; inside it GOPROXY=off.
if [ "${DRIFTGUARD_SANDBOX_SKIP_DOWNLOAD:-}" = "" ]; then
	"$GO_BIN" mod download >/dev/null 2>&1 || echo "sandbox: go mod download failed (offline?); relying on the module cache" >&2
fi

SANDBOX="$(mktemp -d "${TMPDIR:-/tmp}/driftguard-sandbox.XXXXXX")"
cleanup() { chmod -R u+w "$SANDBOX" 2>/dev/null || true; rm -rf "$SANDBOX"; }
trap cleanup EXIT

mkdir -p "$SANDBOX/home" "$SANDBOX/xdg" "$SANDBOX/gcloud" "$SANDBOX/bin" "$SANDBOX/tmp"
: >"$SANDBOX/home/.driftguard-sandbox"

# Stubs: any accidental invocation of a cloud CLI / IaC tool fails loudly.
for tool in aws gcloud gsutil bq az terraform terragrunt tofu pulumi tflint checkov trivy infracost gh glab kubectl; do
	cat >"$SANDBOX/bin/$tool" <<EOF
#!/bin/sh
echo "driftguard sandbox: '$tool' is blocked during tests (use fakes/httptest)" >&2
exit 97
EOF
	chmod +x "$SANDBOX/bin/$tool"
done

if [ "$#" -eq 0 ]; then
	set -- ./cmd/... ./internal/...
fi

blackhole="http://127.0.0.1:9"

exec env -i \
	PATH="$SANDBOX/bin:$GOROOT_V/bin:/usr/bin:/bin" \
	HOME="$SANDBOX/home" \
	TMPDIR="$SANDBOX/tmp" \
	XDG_CONFIG_HOME="$SANDBOX/xdg" \
	XDG_CACHE_HOME="$SANDBOX/xdg/cache" \
	LANG=C LC_ALL=C \
	GOROOT="$GOROOT_V" GOCACHE="$GOCACHE_V" GOMODCACHE="$GOMODCACHE_V" GOPATH="$GOPATH_V" \
	GOFLAGS="$GOFLAGS_V -count=1" CGO_ENABLED="$CGO_V" GOTOOLCHAIN=local GOPROXY=off GONOSUMDB='*' GOSUMDB=off \
	DRIFTGUARD_OFFLINE=1 DRIFTGUARD_SANDBOX=1 DRIFTGUARD_SANDBOX_DIR="$SANDBOX" \
	AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true \
	CLOUDSDK_CONFIG="$SANDBOX/gcloud" CLOUDSDK_CORE_DISABLE_PROMPTS=1 \
	GCE_METADATA_HOST=127.0.0.1:9 GCE_METADATA_IP=127.0.0.1:9 \
	KUBECONFIG=/dev/null TF_CLI_CONFIG_FILE=/dev/null CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1 \
	HTTP_PROXY="$blackhole" HTTPS_PROXY="$blackhole" ALL_PROXY="$blackhole" \
	http_proxy="$blackhole" https_proxy="$blackhole" all_proxy="$blackhole" \
	NO_PROXY=127.0.0.1,localhost,::1 no_proxy=127.0.0.1,localhost,::1 \
	GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 \
	"$GO_BIN" test "$@"
