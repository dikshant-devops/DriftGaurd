# AGENTS.md: DriftGuard design context

This is the durable context for anyone, human or agent, working on DriftGuard. Read it before changing code. Keep it accurate: when a decision, invariant, package or command changes, update this file in the same change.

## What DriftGuard is

DriftGuard is a local-first **IaC drift harness** for Terraform, OpenTofu and Terragrunt on Linux and macOS. It also detects drift for Pulumi and CloudFormation.

It works in four stages:
1. **`init`** parses the repo once into a context graph.
2. **`drift`** runs a normal `plan` under a verified read-only identity. It then writes each drifted attribute's **live** value where the graph says that value is defined, and repeats fmt + validate + lint + plan until the plan shows **0 changes**.
3. **`ci --pr`** puts that fix on a branch and opens a GitHub PR or GitLab MR.
4. **`lint`, `review` and `generate`** keep modules well written.

DriftGuard is **notify-only**. It never runs `apply`, `destroy`, `import`, `state *` or `refresh`. The user (or CI, after review) applies the merged code.

## Non-negotiable invariants

1. **Notify-only.**
   - `engine.Runner` has no mutating method.
   - `TestNotifyOnlyInvariant` scans engine source and forbids apply/destroy/import/refresh/state/taint/unlock/workspace tokens.
   - `TestToolAllowlistRejectsMutation` covers the lint tool runner. That runner only allows `init` with `-backend=false -lockfile=readonly` and `fmt -check`.
   - `vcs` never force-pushes, resets, rebases or deletes refs.
   - Imports are written as `import {}` blocks into files, never pushed into state.

2. **No credentials or network in build and test.** Tests run ONLY inside `scripts/sandbox-test.sh` (`make test`):
   - **Environment:** an empty environment, a temporary HOME/XDG/CLOUDSDK_CONFIG, and AWS config/credentials files set to `/dev/null`.
   - **Tools:** stub cloud and IaC binaries on PATH.
   - **Network:** a blackholed proxy, `GOPROXY=off`, and `-count=1`.
   - **Guard:** every test package's `TestMain` calls `sandbox.Main`, which refuses to run outside the sandbox. `TestEveryTestPackageIsSandboxed` enforces that and also forbids sockets in tests (`httptest.NewServer`, `net.Listen`). HTTP tests use `internal/sandbox/memhttp`.
   - **Offline gate:** every factory that reaches outside the process refuses when `DRIFTGUARD_OFFLINE` is set: `engine.NewRunner`, `engine.NewToolExec`, `pulumi`/`cfn` runners, `llm.NewProvider`, `cloudauth.NewExec`/`NewVerifier`, `forge.New`, `generate.NewRegistry`, and `cli.buildSinks`.
   - **Claude Code settings:** `.claude/settings.json` denies reading cloud credential dirs and running `aws`/`gcloud` or mutating IaC commands. Claude's Bash sandbox is enabled.

3. **A read-only identity is mandatory before any plan.**
   - `drift` and `ci` call `requireReadOnly` (`internal/cloudauth`):
     - AWS: `iam simulate-principal-policy` over sampled write actions.
     - GCP: `testIamPermissions` on the project.
     - Both also check writes to the state bucket.
   - **Refusal:** any write permission, or an identity that can't be verified, is refused.
   - **Isolation:** `Result.ApplyToProcess` then makes the verified identity the ONLY credentials terraform/terragrunt can see.
   - **Simulation:** `auth sim` is the simulation identity. It strips all credentials, config files and metadata endpoints. Its optional `--endpoint` must be loopback, for an emulator such as LocalStack.
   - **Storage:** profiles store references only (profile name, role ARN, key-file path) in `~/.config/driftguard/auth.json`, mode 0600.

4. **The codify safety gate.** An edit is automatic only when `repograph.Graph.Trace` returns a `Target`:
   - the value chain ends in a **literal**;
   - every hop has a single consumer, so editing it changes nothing else. Fan-out counts uses within one module instance; module instantiation counts only until the chain crosses a module argument;
   - the attribute is not sensitive and not unknown;
   - the resource is not indexed (`count`/`for_each`);
   - the module is local, never remote.

   Possible targets are a resource literal, a local, a tfvars entry (respecting load order), a module call argument (never the shared module body), a variable default, or a Terragrunt input/local. Everything else becomes a suggestion naming the provenance chain. Edits go through `hclsrc.ReplaceLiteral`, which rewrites one literal and leaves every other byte alone. Always write `Finding.Live()`, never `After`:
   - in a normal plan, Before is the live value and After is the code's value;
   - in refresh-only drift, After is live.

5. **Every edit passes the gate.**
   - **Drift fixes:** `drift`/`ci` run the lint gate before and after. Any NEW error-level finding rolls the whole run back from `internal/backup`.
   - **Model edits:** they also need the configuration to stay valid and the remaining drift to strictly shrink, or they are rolled back byte-for-byte.
   - **Generated code:** it must parse and lint clean, or its files are removed.

6. **The LLM is opt-in and gated.** It is off by default and enabled with `--llm` on `drift`, `review` and `generate module`.
   - **What it can do:** only PROPOSE structured find/replace edits (`internal/assist`), limited to `.tf`/`.tfvars`/`.hcl` files inside the repo. Never `.terraform`, `.driftguard`, state or lock files. Each `find` must match exactly once.
   - **What it sees:** a compact context pack, redacted through `internal/redact`, never whole files or sensitive values.
   - **Limits:** a worst-case `--token-budget` is enforced before sending, and answers are cached in `.driftguard/cache/llm`.
   - **API keys:** they come from the environment, or from `~/.config/driftguard/credentials.json`, which `models add` writes at mode 0600 and which is refused if readable by others. Keys are never stored in project config, and never accepted as argv.

7. **Dependency governance.** Direct dependencies are the Go stdlib plus vendor-official SDKs only (`hashicorp/*`, `anthropics/*`, `openai/*`), enforced by `scripts/deps-check.sh` in CI.
   - Cloud and git access shells out to `aws`, `gcloud` and `git` through allowlists.
   - GitHub, GitLab, the Terraform Registry and GCP IAM use stdlib HTTP.
   - Don't import `go-cty` directly: it's an indirect dependency, and a direct import would fail the check. Use `Value.Type().FriendlyName()` instead.

## Architecture

### Layers

```
cmd/driftguard           entrypoint (signal-cancelable ctx) -> cli.Default().Run
internal/cli             command router + one file per command (register() in init())
├─ context layer         detect -> inventory -> repograph (graph.json)
├─ quality layer         lint (rules + external tools) -> findings (renderers); review
├─ drift layer           engine (Runner, ToolExec) -> drift (Detect/Classify) -> resolve (graph codify)
│                        -> loop (codify/verify retries) -> verify; assist (gated LLM edits)
├─ identity layer        cloudauth (read-only verification, isolation, sim)
├─ delivery layer        vcs (git) -> forge (GitHub/GitLab PR/MR)
├─ authoring layer       generate (module/add, registry), scaffold (build)
└─ support               backup, diffutil, hclsrc, redact, llm, tferr, notify, baseline, report, config
```

### Packages

**CLI**
- `internal/cli`:
  - **Router:** a stdlib-`flag` command router. Each `*_cmd.go` file registers itself in `init()`.
  - **Help:** `commandGroups` in `cli.go` orders the top-level help. A new command MUST be added there; `TestEveryCommandHasHelpAndGroup` also requires `<cmd> -h` to exit 0.
  - **Exit codes:** 0 ok, 1 error, 2 drift, in precedence error > drift > ok.
  - **Test seams:** swappable factories `newRunner`, `newToolExec`, `newVerifier`, `requireReadOnly`, `newForge`, `newLLMProvider`, `newRegistry`, `now`.

**Context**
- `internal/detect`:
  - **Tool detection:** terraform/opentofu/terragrunt/mixed/pulumi/cloudformation, plus `DefaultExcludes`.
  - **Placement:** `ClassifyUnitPath` and `EnvOverride` derive env/region/component from the path layout and Terragrunt `env.hcl`.
- `internal/inventory`: units with their placement, backend, dependencies and var files.
  - **Ordering:** `OrderedUnits` is a topological sort, and `Selector` handles `--unit`/`--env`/`--component` (globs).
- `internal/repograph`: the hcl/v2 parse of units and local modules into `.driftguard/graph.json`.
  - **Contents:** variables, outputs, locals, resources (with indexed flag and attribute provenance), module calls, providers and required_version, tfvars (with Loaded and load order), and Terragrunt includes/inputs/locals/dependencies/mock_outputs.
  - **Queries:** `Trace` (provenance + fan-out), `Instances`, `Stale` (content hashes), `Affected(changedFiles)` (own files, transitive local modules, shared Terragrunt config, downstream dependents), and `ParseModule`.
  - **Rendering:** tree and mermaid.

**Quality**
- `internal/lint`:
  - **Built-in rules:** `Check` runs DG001–DG012, offline and zero-token; `CheckModule` covers one module.
  - **Gate:** `Gate` adds external tools through `engine.ToolExec`: fmt -check, opt-in validate (`-backend=false -lockfile=readonly`, scratch `TF_DATA_DIR`), tflint, terragrunt hcl format/validate, and checkov or trivy.
- `internal/findings`: the generic rule-at-location result type, rendered as table/json/markdown/sarif/junit. It is separate from `drift.Finding`, which is a resource that differs from reality.
- `internal/review`: lint rules plus graph checks (RV001 env parity, RV002 module version skew, RV003 copy-paste, RV004 lock file, RV005 .tflint.hcl, RV006 Terragrunt root include, RV007 literal-heavy roots).
  - **Output:** a score and a Critical / Should fix / Consider report.
  - **Model:** optional advice from a compact summary only.

**Drift**
- `internal/engine`: the ONLY place IaC tools run.
  - **Runner:** the `Runner` interface (Init/Plan/Show/Validate/Fmt) with Terraform/OpenTofu (terraform-exec) and Terragrunt (os/exec) implementations, plus `FakeRunner`. Also `Preflight` and `Scratch` (temp plan files).
  - **ToolExec:** the allowlisted lint runner, plus `FakeToolExec`.
- `internal/drift`: `Detect` runs init → plan -refresh-only → normal plan and dedupes. `Classify` maps plan JSON to `Finding`.
  - **Values:** `Live()`/`Desired()`, plus sensitivity helpers.
  - **Detectors:** `Detector` is implemented by Terraform/Terragrunt, `internal/pulumi` and `internal/cfn`.
- `internal/resolve`:
  - **Graph codify:** `ResolveGraph` edits files in memory, backs up, then writes each file once, or returns diffs in preview.
  - **Classic codify:** `ResolveUnitOpts` handles literal resource attributes and Pulumi.
  - **Imports:** `GenerateImportsWithIDs` writes `dg-imports.tf`, idempotently.
  - **Suggestions:** suggestion patches state "code X → live Y" and mask nested secrets.
- `internal/loop`: codify → verify → re-plan retries with max-attempts, no-progress detection, and escalation via `tferr`. `Options.Resolve` plugs in the graph resolver.
- `internal/verify`: the fmt → validate → plan convergence check.
- `internal/assist`: model-proposed edits.
  - **Flow:** `Pack` builds the redacted context. `Stage` validates the paths (symlink-safe) and that each find matches exactly once. `Run` writes, gates, re-plans, and keeps or rolls back.
- `internal/llm`: providers for anthropic (default `claude-opus-5-5`, cached system prompt), openai, gemini (OpenAI-compatible), openai-compatible and ollama.
  - **Keys:** `KeyStore` holds the stored keys; environment keys take precedence.
  - **Client:** `Client` adds the token budget and the response cache.
  - **Legacy:** `Advisory` is the older suggestion-only path used by `resolve --llm`.

**Identity**
- `internal/cloudauth`: profiles, the `Verifier` (AWS/GCP/sim), `RequireReadOnly`, `ApplyToProcess`, and the allowlisted `aws`/`gcloud` calls (`CheckArgs`).

**Delivery**
- `internal/vcs`: allowlisted git (branch / stage exact files / commit / push, never forced). It also provides `Changed`, `ChangedSince`, and `ConfigGet`.
- `internal/forge`: GitHub and GitLab PR/MR create-or-update over stdlib HTTP, plus `ParseRemote` (handles SSH aliases) and `Detect`.

**Authoring**
- `internal/generate`:
  - **`Module`:** a pinned registry wrapper from real inputs/outputs, or a skeleton. With `--llm` it drafts `main.tf`, kept only if it parses.
  - **`Add`:** a Terragrunt unit or a Terraform module block, reusing sibling-environment inputs.
  - **Shared:** a `Registry` client; `Write` never overwrites.
- `internal/scaffold`: `build`, which generates a new platform from templates.

**Support**
- `backup`/`revert`, `diffutil` (an LCS diff with separate hunks), `hclsrc` (`ClassifyExpr`, `Evaluate`, `ReplaceLiteral`, `SetResourceAttr`), `redact` (sensitivity trees and provider key patterns), `tferr`, `notify`, `baseline`, `report`, `config`.
- `internal/sandbox` (+ `memhttp`): test-only.

### Key flows

- **`init`:** `detect.Detect` → `inventory.Build` (with placement) → `repograph.Build` → write `.driftguard/{config,inventory,graph}.json`.
- **`drift`** (`executeDrift` in `internal/cli/drift_cmd.go`, shared with `ci`):
  1. Require the graph and refuse if it is stale; select units with the selector and `--changed-since`.
  2. `requireReadOnly`, then run lint (`Gate`) to record pre-existing problems.
  3. For each unit in dependency order:
     1. `newRunner` → `Preflight` → `drift.Detect`.
     2. Write import blocks if `--import-id` was given.
     3. Run `loop.Run`, which uses `ResolveGraph` and `verify` until the plan is clean.
     4. If the unit still hasn't converged and `--llm` is set, run `assistUnit`.
  4. Lint again; any new error rolls back via backup.
  5. Rebuild and save the graph, then `printDrift`.
  - `--preview` computes diffs only.
- **`ci --pr`:**
  1. Refuse a dirty tree, then run `executeDrift`.
  2. Only if the plan converged (or `--draft-on-partial` is set): `vcs` branch `driftguard/<env>/<component>/<ts>`, commit exactly the changed files, push.
  3. `forge.Open` creates or updates the PR. The PR body names attributes and locations, never values.
- **`lint` / `review`:** load the graph, select units, run `lint.Gate` / `review.Run`, then render.
- **`generate`:** plan the files in memory, format them, `Write` (no overwrite), rebuild the graph, lint (new modules directly). Any new error removes the files.

### On-disk state

- **`.driftguard/`** (per repo; gitignored):
  - `config.json`, `inventory.json`, `graph.json`
  - `state.json` (the baseline)
  - `backups/` (for revert)
  - `cache/llm/`
- **`~/.config/driftguard/`** (per user):
  - `auth.json` (references only, 0600)
  - `credentials.json` (model keys, 0600)
  - optional `config.json`

## Build, test, simulate

- **Toolchain:** `source .toolchain/env` (isolated Go), or system Go ≥ 1.25.
- **Tests:** `make test` = `scripts/sandbox-test.sh`. For one test: `scripts/sandbox-test.sh ./internal/<pkg> -run TestX -v`.
- **CI gate:** `make check` = vet + fmt-check + deps-check + test.
- **Simulation:** `make simulate` = `scripts/simulate.sh`. It runs real terraform end to end on `examples/simulation/terraform`:
  - **No cloud needed:** it uses built-in `terraform_data`, and "live infra" is a seeded state file that differs from the code.
  - **Flow:** `init → lint → auth sim → drift --preview → drift`, then a real `terraform plan -detailed-exitcode` must exit 0.
  - **CI:** the `simulate` job runs it.
- **Delegation:** run build/test/simulate through a sub-agent that stays inside the Claude Code sandbox.
- **macOS TCC quirk:** if `make` fails with `getcwd: Operation not permitted`, run the scripts directly. Never use `./...` locally; use `./cmd/... ./internal/...`.

## Conventions

- **Tool errors** are classified only in `internal/tferr`. Never match the bare word "lock"; match "state lock".
- **Per-unit failures** are recorded and reported; they don't abort the run.
- **Flags:** stdlib `flag` stops at the first positional. Commands with positionals (`models`, `generate`) use `parseInterleaved`.
- **Determinism:** inject clocks (`now`) and sort map iteration in output. Provenance packs and PR bodies must be deterministic, so caches hit.
- **No values in egress:** notifications, PR bodies and review prompts carry no attribute values. Model context packs carry only redacted live/code values for the drifted attributes.

## Status (2026-12-12)

- **Shipped and verified in the sandbox and the simulation:** sandbox guardrail; codify-direction and module-address fixes; `init`/graph/`context`; `lint`; `auth` (aws/gcp/sim); `drift`; `ci` + GitHub Action `mode: fix` + GitLab template; `models`; gated `--llm`; `review`; `generate`; `doctor`; `--changed-since`; mandatory installer checksums; grouped help.
- **Remaining (`ROADMAP.md` → Harness track):**
  - policy-as-code DSL
  - per-unit PR status checks and sticky comments
  - infracost cost delta
  - notification routing rules
  - resource provenance report
  - `driftguard test` (terraform test wrapper)
  - environment profiles
  - schedule templates
  - OIDC trust-scope check
  - `self-update`
  - a Terragrunt simulation
  - a real-cloud manual end-to-end run
- **Known limitations:**
  - `for_each`/`count` instances, remote modules and shared values become suggestions.
  - Terraform workspaces aren't selectable (default only).
  - TFC/remote-execution backends are skipped with a note.
  - Nested-block drift becomes a suggestion unless the whole value is a literal collection.
