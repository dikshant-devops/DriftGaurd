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
   - **Tests run only inside the hermetic sandbox** (`scripts/sandbox-test.sh`,
     which `make test` calls). The sandbox:
     - starts from an empty environment (`env -i`)
     - uses a temp HOME/XDG_CONFIG_HOME/CLOUDSDK_CONFIG, so `~/.aws` and
       `~/.config/gcloud` are never read
     - sets `AWS_CONFIG_FILE`/`AWS_SHARED_CREDENTIALS_FILE=/dev/null` and
       disables instance metadata
     - puts stub `aws`/`gcloud`/`terraform`/`terragrunt`/`tofu`/... on PATH,
       with no Homebrew dirs on PATH
     - blackholes the HTTP proxy, sets `GOPROXY=off`, and runs git without
       global config
   - Every test package's `TestMain` calls `sandbox.Main` (`internal/sandbox`).
     It refuses to run when started any other way, or when any credential-like
     variable or real cloud binary is visible. `TestEveryTestPackageIsSandboxed`
     fails if a new test package skips it. Plain `go test` is therefore
     expected to fail.
   - When delegating build/test to a sub-agent, instruct it explicitly: run
     inside the Claude Code sandbox (never `dangerouslyDisableSandbox`), and use
     no cloud, no `terraform`/`terragrunt` invocation, and no credentials.
     `.claude/settings.json` denies reading cloud credential dirs and running
     cloud CLIs or mutating IaC commands.
3. **Codify de-risk gate.** Auto-editing an attribute is allowed IFF it is: a
   literal in source (not `var/local/module/each/count/data`/expression), not
   Terraform-sensitive, not unknown/computed, in a non-indexed resource
   (`count`/`for_each`), and the observed value is a simple scalar. Everything
   else becomes a suggestion, never a silent rewrite. Implemented in
   `internal/hclsrc/Evaluate`.
4. **The LLM is opt-in and gated.** It is off by default and enabled with
   `--llm` on `drift`, `review` and `generate module`.
   - **What it does:** it may only PROPOSE structured find/replace edits
     (`internal/assist`). An edit is kept only if all of these hold:
     - it targets `.tf`/`.tfvars`/`.hcl` files inside the repo, never
       `.terraform`, `.driftguard`, state or lock files;
     - each `find` matches exactly once;
     - the lint gate shows no new errors;
     - the configuration stays valid;
     - the remaining drift strictly shrinks.

     Otherwise the edit is rolled back byte-for-byte. It never touches cloud
     infrastructure.
   - **What it sees:** context is a compact pack, redacted via `internal/redact`.
   - **Limits:** a worst-case token budget (`--token-budget`) is enforced
     before sending, and answers are cached under `.driftguard/cache/llm`.
   - **API keys:** they come from the environment or from
     `~/.config/driftguard/credentials.json`. That file is written by
     `models add`, mode 0600, and refused if it is readable by others. Keys
     are never stored in project config.
6. **Read-only identity is mandatory.** `drift`/`ci` refuse to plan unless
   `internal/cloudauth` proves the active identity is read-only:
   - AWS: IAM policy simulation; GCP: `testIamPermissions`. Both include writes
     to the state bucket.
   - The verified identity is then the only credential set visible to
     terraform/terragrunt.
   - Imports are written as `import {}` blocks into files, never into state.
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
- `internal/repograph`: the repository context graph that `init` saves to
  `.driftguard/graph.json`.
  - **Contents:** an hcl/v2 parse of every unit and local module: env/region/
    component, variables, outputs, locals, resources, module calls, tfvars
    (with load order), and Terragrunt includes/inputs/locals/dependencies/
    mock_outputs.
  - **Trace:** `Graph.Trace(unit, address, attr)` follows a value through
    locals, variables, module args, tfvars and TG inputs to its defining
    literal. It returns a `Target` only when nothing else reads that value.
    Fan-out counts uses within one instance; module instantiation counts only
    until the chain crosses a module argument.
  - **Staleness:** `Stale()` compares content hashes.
  - **Context:** the `context` command renders the graph (tree/json/mermaid)
    and `--trace`.
- `internal/lint`: the validation gate.
  - **Built-in rules:** offline DG001–DG012 checks over the graph.
  - **External tools:** `Gate()` also runs installed tools through
    `engine.ToolExec`: fmt -check, opt-in validate, tflint, terragrunt hcl
    format/validate, and checkov or trivy.
  - Used by the `lint` command, and later by drift/ci/generate/LLM edits.
- `internal/findings`: the generic rule-at-location result type with table/json/
  markdown/sarif/junit renderers. Kept separate from `drift.Finding`, which is a
  resource differing from reality.
- `internal/engine/tools.go` (`ToolExec`): the allowlisted, read-only runner for
  lint tools.
  - **Allowed:** `init` only with `-backend=false -lockfile=readonly`, `fmt`
    only with `-check`, no apply/state/import.
  - **Isolation:** each dir gets a scratch `TF_DATA_DIR`, and cloud env vars
    are stripped.
  - **Tests:** refused offline; tests use `FakeToolExec`.
- `internal/sandbox` (+ `memhttp`): the test-only sandbox guard and the
  socket-free in-memory HTTP server.
- **Codify direction:** `drift.Finding.Live()`/`Desired()`. For a normal plan,
  Before is the live (refreshed) value and After is the code's value. For
  refresh-only drift, After is live. Codify always writes `Live()`.
- `internal/scaffold` — `build` command templates: cloud-aware (`--cloud`)
  providers/backends + a generate-only `bootstrap/` state-backend module. `build`
  emits an authoritative `.driftguard/{config,inventory}.json`.

## Build & test

- Toolchain: `source .toolchain/env` (isolated Go under `./.toolchain`) or use
  system Go ≥ 1.25.
- `make test`: hermetic tests in the sandbox (`scripts/sandbox-test.sh`).
  For a single test, run `scripts/sandbox-test.sh ./internal/engine -run TestX -v`.
- `make check` — vet + fmt-check + deps-check + test (the CI gate).
- `make build` — static binary. `go build ./cmd/... ./internal/...` to compile all.
- Per project convention, run build/test through a sub-agent with a clear goal.
- macOS TCC quirk: GNU Make 3.81 may fail at startup with `make: getcwd:
  Operation not permitted`. If so, run `./scripts/sandbox-test.sh` directly,
  which gives the same sandbox guarantees.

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
