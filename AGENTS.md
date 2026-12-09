# AGENTS.md — DriftGuard working memory

This file is the durable context for anyone (human or agent) working on DriftGuard.
Read it before making changes. Keep it accurate: when a decision or invariant
changes, update this file in the same change.

## What DriftGuard is

A local-first CLI that **detects** and **codifies** Infrastructure-as-Code drift
for Terraform and Terragrunt on Linux/macOS. It is **notify-only**: it never runs
`apply`/`destroy`. It edits local `.tf`/`.hcl` files so a subsequent plan becomes
a no-op ("accept drift into code"), verifies convergence with `fmt→validate→plan`,
and reports anything it cannot safely codify. The user reviews `git diff` and
applies changes themselves.

## Non-negotiable invariants

1. **Notify-only.** The `engine.Runner` interface exposes NO apply/destroy method.
   There must be no code path that mutates cloud infrastructure. Enforced by
   `internal/engine/notifyonly_test.go` (`TestNotifyOnlyInvariant`), which scans
   engine source for forbidden tokens. Do not add apply/destroy anywhere.
2. **No credentials or provider network during build or test.** Tests and builds
   must NEVER read local cloud credentials and must NEVER connect to any provider
   (AWS/GCP/Azure) or LLM API. Guardrails that enforce this:
   - All tests drive `engine.FakeRunner` and stub `llm.Provider` — zero real
     `terraform`/`terragrunt`/HTTP calls.
   - `DRIFTGUARD_OFFLINE=1` makes `engine.NewRunner` and `llm.NewProvider` refuse
     to construct any real cloud runner or LLM client (fail fast, no dial-out).
   - `make test` scrubs cloud/LLM credentials from the environment and sets
     `DRIFTGUARD_OFFLINE=1`. Always test via `make test` (or `go test` with those
     vars cleared). Never export real AWS_*/GOOGLE_*/ARM_*/ANTHROPIC_API_KEY/
     OPENAI_API_KEY when working on this repo.
   - When delegating build/test to a sub-agent, instruct it explicitly: offline,
     no cloud, no `terraform`/`terragrunt` invocation, no credentials.
3. **Codify de-risk gate.** Auto-editing an attribute is allowed IFF it is: a
   literal in source (not `var/local/module/each/count/data`/expression), not
   Terraform-sensitive, not unknown/computed, in a non-indexed resource
   (`count`/`for_each`), and the observed value is a simple scalar. Everything
   else becomes a suggestion, never a silent rewrite. Implemented in
   `internal/hclsrc/Evaluate`.
4. **LLM is advisory and opt-in.** Off by default; enabled with `resolve --llm`.
   `llm.Advisory.Assist` ALWAYS returns `applied=false`. Drift context is
   redacted (`internal/redact`) before anything is sent. API keys come from env
   at call time and are never persisted.
5. **Dependency governance.** Direct deps = Go stdlib + vendor-official SDKs only
   (`hashicorp/*`, `anthropics/*`, `openai/*`). New helper packages must stay
   stdlib-only. `scripts/deps-check.sh` enforces this in CI.

## Architecture map

- `cmd/driftguard` — entrypoint; wires signal-cancelable context.
- `internal/cli` — stdlib flag-based command router (no cobra). Exit codes:
  0 ok, 1 error, 2 drift (mirrors `plan -detailed-exitcode`).
- `internal/detect` — filesystem classification (terraform/terragrunt/mixed).
  Owns the canonical dir-exclude list (`DefaultExcludes`).
- `internal/inventory` — repo map (units, backends, terragrunt deps). Provides
  `OrderedUnits` (topological by `depends_on`) so dependencies are processed
  before dependents.
- `internal/engine` — the ONLY place external IaC tools run. `Runner` interface;
  `Terraform` (terraform-exec) / `Terragrunt` (os/exec) / `FakeRunner` (tests).
  `Preflight` runs a read-only init and returns an actionable error. Per-unit
  `-var-file`/`-backend-config` inputs are carried in `RunnerOpts` (fixed at
  construction, so the `Runner` interface and `FakeRunner` stay clean). Binary
  plan files go to a temp `engine.Scratch` dir (cleaned up), never the unit dir.
- `internal/drift` — plan JSON → classified findings; `Detect` runs the
  read-only sequence init → plan -refresh-only → plan. Wraps tool errors with
  friendly hints. `Result.Error` carries per-unit failures.
- `internal/hclsrc` — provenance analysis + formatting-preserving scalar edits.
- `internal/resolve` — findings → local edits or suggestions. Terragrunt is
  conservative (suggestions only) in v1.
- `internal/verify` — fmt→validate→plan convergence check.
- `internal/loop` — self-correcting codify/verify loop with guardrails
  (max-attempts, no-progress detection, error escalation via `tferr`).
- `internal/tferr` — single source of truth for classifying tool errors
  (auth/backend/lock/network) and mapping them to user-facing hints. Replaces
  scattered substring matching.
- `internal/redact` — scrubs secrets/sensitive values before LLM calls. Deep
  masking walks Terraform's before/after sensitivity trees, so nested and
  before-only sensitive values are masked (not just top-level keys); validate
  diagnostics/addresses/replace-paths are scrubbed before egress too.
- `internal/llm` — advisory providers (Anthropic, OpenAI, Ollama). Bounded:
  dedupes findings by address and caps calls per run.
- `internal/report` — table/json/markdown rendering, including errored units and
  a baseline STATUS column when findings are classified.
- `internal/baseline` — schema-versioned `.driftguard/state.json`; classifies
  findings new/known/acked/ignored via a dual fingerprint (identity
  `unit|address|kind` + value-hash over material drifted attributes), with
  ack/ignore rules. `detect` reads it (annotate + `--new-only` gate); only
  `baseline`/`ack`/`ignore` mutate it. Stores hashes, never values.
- `internal/notify` — stdlib-only notification sinks (Slack, HMAC webhook, SMTP,
  GitHub issue comment). Offline-gated via the CLI's `buildSinks`; payloads are
  structural only (no attribute values). Drives `detect --notify` and `guard`.
- `internal/backup` — snapshots source before `resolve` edits it (0600, per-run,
  first-write-wins); `driftguard revert` restores. Threaded via `loop.Options`.
- `internal/diffutil` — compact stdlib unified diff, used by `resolve --preview`.
- `internal/scaffold` — `build` command templates: cloud-aware (`--cloud`)
  providers/backends + a generate-only `bootstrap/` state-backend module. `build`
  emits an authoritative `.driftguard/{config,inventory}.json`.

## Build & test

- Toolchain: `source .toolchain/env` (isolated Go under `./.toolchain`) or use
  system Go ≥ 1.25.
- `make test` — hermetic tests with credentials scrubbed + `DRIFTGUARD_OFFLINE=1`.
- `make check` — vet + fmt-check + deps-check + test (the CI gate).
- `make build` — static binary. `go build ./cmd/... ./internal/...` to compile all.
- Per project convention, run build/test through a sub-agent with a clear goal.
- macOS TCC quirk: GNU Make 3.81 may fail at startup with `make: getcwd:
  Operation not permitted`. If so, run the `test` recipe verbatim instead — the
  full `env -u AWS_* ... -u ANTHROPIC_API_KEY -u OPENAI_API_KEY DRIFTGUARD_OFFLINE=1
  go test ./cmd/... ./internal/...` command — which preserves the same
  credential-scrub + offline guarantees.

## Error-handling conventions

- Tool errors are classified once, in `internal/tferr`. Do not re-implement
  substring matching elsewhere. Never match the bare word "lock" (matches
  "block"/"deadlock"/"clock"); match "state lock"/"acquiring the state lock".
- A per-unit failure is recorded in `drift.Result.Error` and reported; it does
  NOT abort the whole run. Exit-code precedence: error (1) > drift (2) > ok (0).

## Multi-tool roadmap (in progress)

Goal: support Terraform, OpenTofu, Terragrunt, Pulumi, and at least one more IaC
tool, plus make it a real "guard" (notifications + drift state) with richer
reports and an edit preview.

**Full-product completion plan lives in `ROADMAP.md`** (Track 0 trust/correctness
gate → Track A resolve-drift pillar → Track B scaffolder → Track C distribution).
**Track 0 is COMPLETE** as of 2026-08-15 (plan-artifact hygiene, CLI honesty +
first `internal/cli` tests, redaction hardening, scaffold safety, inventory
schema version, and `-var-file`/`-backend-config` detection fidelity — each
verified offline). As of 2026-08-22 the following are also COMPLETE and
offline-verified: **A1** (baseline/new-vs-known), **A2** (notifications + `guard`),
**A3a** (`resolve --preview` + backups/`revert`), **A3b import blocks**
(`resolve --import`), **A4a** (SARIF + JUnit + GitHub Action), **B1** (cloud-aware
Terraform scaffold), **B2** (backend bootstrap + close-the-loop), and **C**
(distribution: LICENSE / release workflow / installer / OSS docs). See `ROADMAP.md`
for the tracked remainder. UPDATE 2026-08-22: Tracks A, B, and C are now
essentially complete and offline-verified (24 change sets + a clean end-to-end
binary smoke): resolve gained `--preview`/backups/`revert`/`import{}`/map+list
codify; reports do table/json/markdown/sarif/junit/html; scaffold is cloud-aware
for Terraform AND Terragrunt with a bootstrap module, `--modules`, and
`--spec`/`--dry-run`/`--add`; remote/TFC backends detect-and-degrade. The one
deliberate non-goal is **agentic LLM auto-apply** — the LLM stays advisory-only
because a useful auto-apply would edit source the deterministic codifier
refuses, breaking the notify-only + abstraction-preservation invariants; enable
it (preview+approve) only as an explicit product decision. Remaining polish is
listed per-track in `ROADMAP.md`.

Capability tiers (the codify differentiator only fully applies to HCL tools):
- Terraform / OpenTofu: full (detect + codify + verify). OpenTofu is Terraform-
  CLI/plan-JSON/HCL compatible — the runner just points terraform-exec at `tofu`.
- Terragrunt: detect + suggest-only codify.
- Pulumi: NO HCL. Detect via `pulumi preview --json` (notify-only — never
  `pulumi up`); report + suggest; code-edit codify is attempted ONLY for literal
  scalar assignments, gated like the HCL path, else a suggestion.

Architecture note: `engine.Runner` currently leaks `*tfjson.Plan`. Real multi-
tool support introduces a normalized `drift.Detector` so non-HCL tools produce
`[]drift.Finding` without the tfjson dependency. Terraform/OpenTofu/Terragrunt
share the tfjson-backed detector; Pulumi has its own.

Delivery is incremental and each increment is built+tested offline before the
next:
1. ✅ OpenTofu (full) + richer before→after report diffs.
2. ✅ Normalized `drift.Detector` + Pulumi adapter (detect via
   `pulumi preview --refresh --json`, notify-only; report/suggest + conservative
   literal-scalar code-edit codify in `resolve/pulumi.go`). Pulumi lives in
   `internal/pulumi` (its own notify-only test).
3. ✅ CloudFormation adapter (`internal/cfn`): drift via the AWS API, shelling
   out to the `aws` CLI (no new Go dep). Read-only (`detect-stack-drift` +
   `describe-*`), notify-only test, detect + suggest-only. Stack name from a
   `driftguard:stack=NAME` template marker or the unit dir name.
4. Notifications + drift state/baseline + `resolve` edit preview.  ← next

## Known v1 limitations (intentional, documented)

- Terragrunt auto-codify is suggestions-only (remote modules).
- Auto-codify covers top-level scalar literals; nested blocks/maps (e.g. `tags`)
  become suggestions.
- No Terraform workspaces selection; assumes default workspace. (deferred)
- Remote-execution backends (TFC/Enterprise) not specially handled. (deferred)
- `-var-file` and `-backend-config` ARE supported: set per-unit `var_files` /
  `backend_config` in `.driftguard/inventory.json`, or pass run-wide
  `--var-file` / `--backend-config` (repeatable) to detect/resolve/verify.
  Terraform still auto-loads `terraform.tfvars` and `*.auto.tfvars` itself, so
  only files it does NOT auto-load need listing.
