# DriftGuard

A local-first CLI that detects and resolves Infrastructure-as-Code drift for
**Terraform**, **OpenTofu**, **Terragrunt**, and **Pulumi** on Linux and macOS.

OpenTofu is CLI-, plan-JSON- and HCL-compatible with Terraform, so it gets the
same full capability (detect + codify + verify); DriftGuard runs it via the
`tofu` binary. A repo is treated as OpenTofu when it contains `.tofu` override
files, or when you pass `--tool opentofu` / set `tool: opentofu` in config.

**Capability by tool** (the codify differentiator only fully applies to HCL):

| Tool | Detect | Codify | Notes |
|------|:------:|:------:|-------|
| Terraform | ✅ | ✅ | full |
| OpenTofu | ✅ | ✅ | full; runs via `tofu` |
| Terragrunt | ✅ | ✅ | codified into `inputs`/`locals` for local modules; remote modules get suggestions |
| Pulumi | ✅ | ⚠️ | `pulumi preview --refresh --json` (read-only, never `up`); codify attempts a **conservative literal-scalar edit** of the program and otherwise suggests |
| CloudFormation | ✅ | ➖ | drift via the AWS API (`aws cloudformation detect-stack-drift`, read-only); suggestions only. Stack name comes from a `driftguard:stack=NAME` template marker or the directory name |

## Safety posture: notify-only

DriftGuard **never** runs `apply` or `destroy` against your cloud. It:

1. **Detects** drift (read-only `plan -refresh-only` + `plan`).
2. **Codifies** observed values into your **local** `.tf`/`.hcl` files so the
   plan becomes a no-op — accepting drift into code.
3. **Verifies** with a self-correcting `fmt → validate → plan` loop until the
   plan converges.
4. **Reports** anything it can't safely codify, with an optional LLM suggestion.

You review the changes with `git diff` and apply them yourself. The engine
exposes no apply/destroy operation at all — this is enforced by a test
(`TestNotifyOnlyInvariant`).

## Harness workflow (Terraform / OpenTofu / Terragrunt)

    driftguard init                       # parse the repo once -> .driftguard/graph.json
    driftguard context --env prod         # tree / json / mermaid view of the graph
    driftguard lint                       # built-in rules + fmt/tflint/terragrunt/checkov|trivy
    driftguard auth aws --role-arn arn:aws:iam::123:role/drift-ro --state-bucket tfstate
    driftguard drift --env prod --component network/vpc --preview   # show the exact edits
    driftguard drift --env prod --component network/vpc             # pull live values into code
    driftguard ci --env prod --component network/vpc --pr           # same, then open a PR/MR
    driftguard review                     # prioritized best-practice report (opt. --llm)
    driftguard generate module network --from registry:terraform-aws-modules/vpc/aws@5.8.1
    driftguard generate add network --env prod --component vpc
    driftguard models add anthropic < key.txt   # optional model for --llm (key stored 0600)
    driftguard doctor                     # what is installed / configured

What each step does:
- **`init`** parses every unit and local module with `hcl/v2`: envs, regions,
  components, variables, tfvars load order, module calls, and Terragrunt
  inputs/locals/dependencies. For every resource attribute it traces where the
  value is really defined (`context --unit U --trace ADDR.ATTR`).
- **`drift`** loops until the plan shows 0 changes:
  1. It runs a normal `plan` (refresh on, `-lock=false`, read-only identity
     only).
  2. It writes each drifted attribute's **live** value where the graph says it
     is defined: a resource literal, a local, a tfvars entry, a module call
     argument, or a Terragrunt input/local. It does this only when nothing else
     reads that value.
  3. It runs fmt + validate + lint + plan again.

  Resources that exist but aren't in state get `import {}` blocks
  (`--import-id ADDR=ID`). The lint gate rolls back any edit that introduces an
  error, and `driftguard revert` undoes a run.
- **`auth`** refuses identities that can write. It checks with AWS IAM policy
  simulation or GCP `testIamPermissions`, including writes to the state bucket.
  Only references (profile, role ARN, key-file path) are stored.
- **`ci --pr`** commits exactly the edited files to a new branch (never
  force-pushed). It opens a GitHub PR or GitLab MR only when the plan reaches
  0 changes, so merging it makes code match reality. See `packaging/action`
  (`mode: fix`) and `packaging/gitlab`.
- **`--changed-since REF`** on `lint`/`drift`/`ci`/`review` limits work to the
  units a git diff affects: their own files, local modules they use, shared
  Terragrunt config, and downstream dependents.
- **`--llm`** is optional and gated. The model only proposes find/replace
  edits, kept only if lint, validate and plan pass and drift shrinks. It sees a
  compact, redacted context pack under a token budget, and answers are cached.

## Install

    # Download a static binary from GitHub Releases and put it on PATH
    # (the installer refuses to install if the sha256 checksum cannot be verified)
    curl -fsSL https://raw.githubusercontent.com/dikshant-devops/DriftGaurd/master/scripts/install.sh | bash

    # Or build from source with the Homebrew formula in packaging/

DriftGuard shells out to your existing `terraform`/`terragrunt` binaries.

## Prerequisites for detection

Detecting drift queries real cloud state via `terraform plan -refresh-only`, so
it needs the **same credentials Terraform itself uses** (e.g. `AWS_PROFILE`,
`GOOGLE_APPLICATION_CREDENTIALS`) and access to the state backend. Before
detecting a unit DriftGuard runs a read-only preflight (`init`) and, on failure,
reports an actionable message (credentials / backend / lock / network) instead
of a raw tool dump. A per-unit failure does not abort the whole run — the other
units are still checked and the failing unit is reported. Exit-code precedence:
error (1) > drift (2) > clean (0).

## Commands

    driftguard init      # scan a folder, detect the tool, build the inventory
    driftguard detect    # report drift (exit 0 clean, 2 drift, 1 error)
    driftguard resolve   # codify drift locally and verify (never applies)
    driftguard verify    # fmt + validate + plan; is the tree clean?
    driftguard baseline  # record current drift as the accepted baseline
    driftguard status    # show the baseline (tracked / acked / ignored)
    driftguard ack       # acknowledge a resource's drift until it changes
    driftguard ignore    # add an ignore rule (whole resource, or an attribute)
    driftguard build     # scaffold a new Terraform/Terragrunt platform
    driftguard models    # list/test/set the advisory LLM provider
    driftguard config    # show/set configuration
    driftguard version

Run `driftguard <command> -h` for details.

### Baseline: alert only on *new* drift

DriftGuard remembers drift across runs in `.driftguard/state.json` so you're not
re-paged for drift you already know about:

    driftguard baseline          # accept everything currently drifting as "known"
    driftguard detect            # exit 2 on any drift (new OR known)
    driftguard detect --new-only # exit 2 only on drift that is NEW vs the baseline
    driftguard ack aws_db.main   # stop a resource counting until it changes materially
    driftguard ignore 'aws_*' --attr tags   # suppress noisy attributes/resources by glob

`detect` annotates every finding as **new / known / acked / ignored** (a STATUS
column) and never mutates the baseline itself — only `baseline`, `ack`, and
`ignore` do. The state file stores hashes, never your values.

### Passing variables and backend config

`detect`, `resolve`, and `verify` accept repeatable `--var-file` and
`--backend-config` flags, and each unit in `.driftguard/inventory.json` may carry
its own `var_files` / `backend_config` (merged with the flags). Terraform still
auto-loads `terraform.tfvars` and `*.auto.tfvars`, so you only need to list files
it does **not** auto-load — e.g. an environment-specific `prod.tfvars`, or a
partial backend's `backend.hcl`.

## Codify safety rules

DriftGuard only auto-edits an attribute when it is **all** of: written as a
literal in source (not `var.*`/`local.*`/`module.*`/an expression), **not**
Terraform-sensitive, **not** computed/unknown, in a resource that is **not**
indexed (`count`/`for_each`), and the observed value is a simple scalar.
Everything else becomes a **suggested patch** — never a silent rewrite. This
keeps hand-written HCL and abstractions intact.

Terragrunt auto-codify is intentionally conservative in v1 (modules are usually
remote): DriftGuard emits precise suggestions for adjusting a unit's `inputs`.

## LLM assistance (opt-in)

Advisory only; **off by default**. Enable with `resolve --llm`. Supported
providers: Anthropic, OpenAI (official SDKs), and local Ollama (`net/http`,
offline). API keys are read from `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` and are
**never** written to disk. Drift context is **redacted** (sensitive values and
secret-shaped strings stripped) before anything is sent. LLM output is never
auto-applied.

## Dependency governance

Direct dependencies are restricted to the Go standard library and
vendor-official SDKs (`hashicorp/*`, `anthropics/*`, `openai/*`). A CI check
(`scripts/deps-check.sh`) fails the build on anything else. See
[DEPENDENCIES.md](DEPENDENCIES.md).

## Development

    source .toolchain/env   # isolated Go toolchain (or use your own Go >= 1.25)
    make check              # vet + fmt-check + deps-check + test
    make build              # static binary
    make dist               # cross-compiled release binaries

### Test/build safety

Tests never touch cloud credentials or a network. They run only inside the
hermetic sandbox `scripts/sandbox-test.sh` (which `make test` uses):
- an empty environment, with a temporary HOME and gcloud config
- AWS config files set to `/dev/null`
- stub `aws`/`gcloud`/`terraform`/`terragrunt` binaries on PATH
- a blackholed proxy and `GOPROXY=off`

Every test package refuses to run outside it, so a plain `go test` fails on
purpose. Tests use fake runners, stub models and an in-memory HTTP server.
