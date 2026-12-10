#!/usr/bin/env bash
# End-to-end drift simulation with the REAL terraform binary — no cloud, no
# credentials, no network. See examples/simulation/README.md.
#
#   scripts/simulate.sh            # run, clean up afterwards
#   KEEP=1 scripts/simulate.sh     # keep the work dir for inspection
#
# Safety: the run uses an empty environment (env -i) plus a minimal allowlist,
# a throwaway HOME/XDG dir, and DriftGuard's `auth sim` identity, which strips
# every cloud credential, config file and metadata endpoint. The example uses
# only Terraform's built-in terraform_data resource, so nothing is downloaded.
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
GO="${GO:-go}"
if ! command -v "$GO" >/dev/null 2>&1 && [ -x "$here/.toolchain/go/bin/go" ]; then
	GO="$here/.toolchain/go/bin/go"
	export GOROOT="$here/.toolchain/go" GOCACHE="$here/.toolchain/gocache" GOPATH="$here/.toolchain/gopath"
fi
TF="$(command -v terraform || command -v tofu || true)"
if [ -z "$TF" ]; then
	echo "simulate: terraform (or tofu) is required on PATH" >&2
	exit 1
fi

work="$(mktemp -d "${TMPDIR:-/tmp}/driftguard-sim.XXXXXX")"
cleanup() { if [ "${KEEP:-}" = "1" ]; then echo "work dir kept: $work"; else rm -rf "$work"; fi; }
trap cleanup EXIT

echo "==> building driftguard"
(cd "$here" && CGO_ENABLED=0 "$GO" build -o "$work/bin/driftguard" ./cmd/driftguard)
ln -s "$TF" "$work/bin/$(basename "$TF")"

repo="$work/repo"
cp -R "$here/examples/simulation/terraform" "$repo"
# Seed "live infrastructure": the drifted state files.
(cd "$repo/live-state" && find . -name '*.tfstate' | while read -r f; do cp "$f" "$repo/$f"; done)
rm -rf "$repo/live-state"

mkdir -p "$work/home" "$work/xdg"
run() {
	env -i PATH="$work/bin:/usr/bin:/bin" HOME="$work/home" XDG_CONFIG_HOME="$work/xdg" \
		TMPDIR="$work" CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1 TF_INPUT=0 \
		AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true \
		CLOUDSDK_CONFIG="$work/xdg/gcloud" "$@"
}
dg() { (cd "$repo" && run driftguard "$@"); }

step() { printf '\n==> %s\n' "$*"; }

step "init: build the repo graph"
dg init

step "context: where is module.svc's replica count defined?"
dg context --unit envs/dev --trace module.svc.terraform_data.this.input

step "lint (built-in rules)"
dg lint --builtin-only || true

step "auth sim: identity with NO cloud credentials"
dg auth sim

step "drift --preview: exact edits, nothing written"
set +e
dg drift --preview
code=$?
set -e
[ "$code" -eq 2 ] || { echo "simulate: expected drift (exit 2) in preview, got $code" >&2; exit 1; }

step "drift: pull live values into code until plan shows 0 changes"
dg drift

step "git-style diff of what changed"
for f in envs/dev/main.tf envs/dev/terraform.tfvars; do
	diff -u "$here/examples/simulation/terraform/$f" "$repo/$f" || true
done

step "verify with the real binary: terraform plan -detailed-exitcode must exit 0"
set +e
(cd "$repo/envs/dev" && run "$(basename "$TF")" plan -detailed-exitcode -lock=false -input=false -no-color >"$work/plan.txt" 2>&1)
code=$?
set -e
tail -n 5 "$work/plan.txt"
if [ "$code" -ne 0 ]; then
	echo "SIMULATION FAILED: plan exit code $code (0 = no changes expected)" >&2
	cat "$work/plan.txt" >&2
	exit 1
fi

for want in 'size = "t3.large"' 'input = "dev-logs-v2"' 'tier = "premium"' 'replicas = 3'; do
	grep -rqF "$want" "$repo/envs/dev" || { echo "SIMULATION FAILED: expected '$want' in envs/dev" >&2; exit 1; }
done
grep -qF 'input = var.replicas' "$repo/modules/svc/main.tf" || { echo "SIMULATION FAILED: shared module body was edited" >&2; exit 1; }

printf '\nSIMULATION PASSED: code now matches live state; plan shows 0 changes; nothing was applied.\n'
