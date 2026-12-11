# DriftGuard — Product Completion Roadmap

This roadmap turns the current well-built CLI into a shippable product across its
two named pillars — **resolve drift** and **scaffold Terraform/Terragrunt from
scratch** — while preserving the non-negotiable invariants (notify-only, governed
deps, no cloud in build/test). Read alongside `AGENTS.md`.

> **Status (2026-08-22): Track 0 + A + B + C are done and offline-verified**
> across 24 verified change sets (build + vet + gofmt + full hermetic tests +
> deps-check green each round; zero new direct deps) plus a clean end-to-end
> smoke of the built binary. Both pillars are shippable. What remains is
> deliberately-scoped depth/polish (see the per-track "Remaining (minor)" notes
> and the A5 agentic-LLM decision) — none of it blocks use.

> **Update (2026-12-12): Harness track (H) — DriftGuard is now an IaC harness.**
> See the section below. The A5 decision changed: the LLM may now propose edits,
> but only behind the validation gate (`internal/assist`). It is still never
> applied to cloud infrastructure.

## Track H — IaC harness (2026-12)

Done, verified by the sandboxed suite and the real-terraform simulation
(`make simulate`):
- [x] **H0 — Sandboxed testing:**
  - `scripts/sandbox-test.sh` plus a `sandbox.Main` guard in every test package
    (socket-free `memhttp`)
  - Claude settings deny credential reads and mutating commands
- [x] **H1 — Correctness:**
  - normal-plan codify writes the LIVE value
  - module-scoped findings never edit root blocks
  - verify is ordered and records errors per unit
- [x] **H2 — Context graph:**
  - `init` → `graph.json`, `context` (tree/json/mermaid, `--trace`)
  - `--env`/`--component` selectors and `--changed-since`
- [x] **H3 — Lint gate:**
  - DG001–DG012 built-in rules
  - tflint, terragrunt hcl, checkov/trivy, fmt -check and opt-in validate through the
    allowlisted `ToolExec`
- [x] **H4 — Read-only identity:**
  - `auth aws|gcp|sim` with IAM simulation / testIamPermissions (including the state
    bucket)
  - process credential isolation
- [x] **H5 — Drift codify:**
  - `drift`: graph-traced edits to a literal, local, tfvars entry, module argument,
    variable default or Terragrunt input/local, with fan-out safety
  - `import {}` blocks, lint-gate rollback, preview, revert
- [x] **H6 — CI PRs:**
  - `ci --pr` for GitHub and GitLab, opened only on a plan with 0 changes
  - the Action's `mode: fix` and a GitLab template
- [x] **H7 — Models:**
  - `models add|use|remove`: anthropic, openai, gemini, openai-compatible, ollama
  - keys stored 0600 in the user config dir
- [x] **H8 — Gated model edits:**
  - `--llm`: structured edits kept only if lint, validate and plan pass and drift shrinks
  - token budget, response cache, stronger redaction
- [x] **H9 — `review`:** a prioritized best-practice report (graph checks RV001–RV007).
- [x] **H10 — `generate module|add`:**
  - registry-referenced module wrappers and environment wiring
  - output is linted before it is kept
- [x] **H11 — Polish:**
  - `doctor`, mandatory installer checksums
  - grouped help, with every `<cmd> -h` exiting 0
  - LCS diffs
  - `make simulate` plus its CI job

Remaining:
- **Spacelift-inspired additions:**
  - policy-as-code DSL (deny/warn over plan JSON)
  - per-unit PR status checks and sticky PR comments
  - infracost cost delta
  - notification routing rules
  - resource provenance report (git blame)
  - `driftguard test` (terraform/tofu test wrapper)
  - environment profiles
  - schedule templates
  - OIDC trust-scope check
- **Other:**
  - `self-update`
  - a Terragrunt simulation
  - an end-to-end CLI test of `drift --llm`
  - a real-cloud manual end-to-end run on a sandbox account

## Snapshot (2026-08)

The core is strong and honest: notify-only is test-enforced, governed-deps is
CI-gated, and the detect → classify → codify → verify → loop pipeline is
well-factored and tested. But it is an on-demand CLI, not yet a product, and both
pillars are the thinnest parts of the tree:

- **Resolve** codifies only a single top-level **scalar literal** on non-indexed
  resources. No baseline/state, no notifications, no guard mode, no true
  edit-preview/undo. `import{}`/`moved{}` are advertised in docs + an
  `ActionImportBlock` constant but are **dead code**. Detection is silently wrong
  on common real repos: no `-var-file`/`-var`, no `-backend-config`, no workspace
  enumeration, and the plan-to-file→Show flow errors against TFC/HCP.
- **Scaffold** is a v0.1 skeleton: `local` backend only, commented-out providers,
  empty `modules/`, a fictional module source. Three live defects: HCL injection,
  path traversal, partial-write-on-failure.
- **Distribution** is placeholder: no `LICENSE`, `example.com` URLs, zero-sha
  Homebrew formula, no release automation, no signing.

**Guiding principle:** alerting on wrong detection, or emitting a project that
fails `terraform validate`, destroys trust faster than shipping nothing. A shared
**trust gate (Track 0)** lands before either pillar's headline features.

## Decisions (locked)

- **Sequencing:** Track 0 first, then drive the **resolve-drift pillar to v1
  before the scaffolder**.
- **Scaffolder cloud model:** `--cloud` selection **drives the backend** as a
  coupled unit — aws→S3+DynamoDB, gcp→GCS, azure→azurerm. Provider and remote
  state are chosen together, never independently. Concrete first-cloud target is
  settled when Track B begins.
- **Notification/scaffolder deps:** reimplement Slack/GitHub/SMTP/SARIF in-house
  over `net/http`/`net/smtp`/stdlib — keep the governed-deps rule.
- **Backend bootstrap:** generate-code-only, forever. DriftGuard emits reviewable
  bootstrap code; the user runs the one-time `apply`. Preserves notify-only.
- **Module catalog:** thin wrappers over pinned upstream registry modules.
- **Agentic LLM:** preview+approve by default; `--agentic --yes` only behind an
  explicit CI opt-in with backup+audit; never a cloud apply.
- **Baseline storage:** local `.driftguard/state.json` behind a pluggable `Store`
  interface (a shared remote store can be added later without a schema break).

---

## Track 0 — Trust & correctness gate (blocks both pillars) — ✅ COMPLETE (2026-08-15)

- [x] **Plan-artifact hygiene:** `dg-*.tfplan` now go to an `os.MkdirTemp`
  scratch dir (`engine.Scratch`) with deferred cleanup — no repo pollution or
  collisions. *(verified)*
- [x] **Redaction hardening:** deep tree-based masking of nested +
  `BeforeSensitive` values; diagnostics/address/replace-paths scrubbed before
  egress; end-to-end egress-payload byte test. *(verified)*
- [x] **Scaffold safety core (security slice):** `Name`/`Env`/`Region`
  validation (closes HCL-injection + path-traversal); render-all-in-memory
  before writing (no partial write on a render/validation failure). *(verified.
  Full atomic-rename + `embed.FS` refactor deferred to Track B1.)*
- [x] **CLI honesty + tests:** `-h` exits 0; `--output` validated + honored on
  detect/resolve/verify; dead `--verbose` removed; `--version`; `llm.provider`
  validated; corrupt-inventory errors surfaced; first `internal/cli` tests.
  *(verified)*
- [x] **`inventory` schema `Version` field** with `Load` rejecting a
  newer-than-supported schema. *(verified)*
- [x] **Detection fidelity (var-files + backend-config):** `-var-file` /
  `-backend-config` via per-unit inventory `var_files`/`backend_config` + run-wide
  `--var-file`/`--backend-config` flags on detect/resolve/verify, carried in
  `engine.RunnerOpts` (Runner interface + FakeRunner untouched). *(verified.
  **Deferred:** workspace enumeration + `cloud{}`/TFC detect-and-degrade → Track A4.)*

**Gate acceptance:** correct plan on a `*.tfvars` repo; no `dg-*.tfplan` survives
any run; redaction byte-test passes; `<cmd> -h` exits 0; `internal/cli` >70%
covered; `make check` green.

## Track A — Resolve-drift pillar (priority)

- [x] **A1 — Stateful drift:** ✅ `internal/baseline`, schema-versioned
  `.driftguard/state.json`, dual fingerprint (identity `unit|address|kind` +
  value-hash over material drifted attrs), ignore rules (resource/attribute
  globs), `baseline`/`ack`/`ignore`/`status` subcommands, `detect --new-only`
  + a STATUS column. *(verified 2026-08-16. detect is read-only wrt state;
  only baseline/ack/ignore mutate it.)*
- [x] **A2 — Notifications + guard mode:** ✅ `internal/notify` (Slack / HMAC
  webhook / SMTP / GitHub, stdlib-only, offline-gated, no-value payloads);
  `driftguard guard` (`--interval` daemon + one-shot), SIGTERM-clean; `detect
  --notify`; fires only on NEW drift. *(verified 2026-08-22)*
- [x] **A3 — Deep resolve:** ✅ true `--preview` (unified diff, no write);
  backups + `driftguard revert` (incl. Pulumi); real `import{}` blocks
  (`resolve --import` → `dg-imports.tf`); **map/list literal codify** (tags &
  collections). *(verified)* **Remaining (minor):** per-key minimal-diff for
  maps; nested-block codify; `moved{}` blocks; attribute-level convergence
  signature; `--interactive`.
- [x] **A4 — Reporting & CI:** ✅ SARIF + JUnit + **HTML** renderers (sensitive
  masking verified across all); GitHub composite Action (`packaging/action`);
  CI shellcheck; workspaces/TFC **detect-and-degrade** (skip remote/cloud
  backends with a clear note). *(verified)* **Remaining (minor):** masked
  before/after in JSON, run metadata, sticky PR comments, typed error classes,
  workspace *enumeration*.
- **A5 — Advanced:** Pulumi/CFN detection honesty refinements (IsDrift subtleties,
  CFN pagination) — *minor refinement, adapters work today.* **Agentic LLM
  auto-apply: intentionally NOT enabled** — it conflicts with the notify-only +
  abstraction-preservation invariants (a useful version must apply edits the
  deterministic codifier deliberately refuses). The LLM stays **advisory-only**;
  enabling an agentic (preview+approve) loop should be an explicit product
  decision. *(see the wrap note.)*

## Track B — Scaffold-from-scratch pillar

(Track-0 scaffold safety core is B's Phase 0.)

- [x] **B1 — Cloud-aware runnable output:** ✅ `--cloud aws|gcp|azure` drives
  pinned providers + provider blocks + the matching backend; naming/tagging
  locals; governance files (`.gitignore` incl. `dg-*.tfplan`, `.tflint.hcl`);
  every generated file parse-valid, matrix-tested offline. *(verified)*
- [x] **B2 — Backend bootstrap + close the loop:** ✅ reviewable `bootstrap/`
  module (generate-only) per cloud; per-env state keys; `build` emits
  authoritative `.driftguard/{config,inventory}.json` so `build → detect` is
  zero-touch. *(verified)*
- [x] **B3 — Cloud-aware Terragrunt + module catalog:** ✅ `tgRoot(cloud)` emits
  real `remote_state` (s3/gcs/azurerm) + a provider `generate` block per cloud;
  `--modules network` generates a thin pinned upstream-wrapper module per cloud.
  *(verified)* **Remaining (minor):** deeper `_envcommon` + `dependency{}` edges;
  more catalog modules.
- [x] **B4 — UX & extensibility:** ✅ `build --spec file.json` (reproducible),
  `--dry-run` (print tree, no write), `--add` (idempotent skip-existing);
  interactive prompts for tool/name/cloud. *(verified)* **Remaining (minor):**
  `--templates` overlay + `embed.FS` refactor; a fuller multi-step wizard.

## Track C — Distribution & launch (gates public release) — ✅ MOSTLY DONE

- [x] `LICENSE` (Apache-2.0); tag-triggered `release.yml` (`make dist` →
  checksums → GitHub release); real installer + formula URLs; pinned
  `govulncheck`; CI shellcheck; `CHANGELOG`/`CONTRIBUTING`/`SECURITY.md`.
  *(verified)*
- **Remaining:** real Homebrew tap repo; binary signing / macOS notarization;
  macOS CI runner + `make dist` verification in CI.

## Sequence

Track 0 → interleave A1–A2 with B1–B2 → A3 & B3 → A4/B4 → C throughout → A5 last.
Per the locked decision, resolve-drift (A) leads the scaffolder (B) to v1.
