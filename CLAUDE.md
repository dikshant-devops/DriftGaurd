# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

`AGENTS.md` is the main design document for this repo. It covers the invariants, the package map, error-handling rules and roadmap status. It is imported below. Keep it accurate: when a decision or invariant changes, update `AGENTS.md` (and `README.md`/`ROADMAP.md` if the change is user-facing) in the same change, rather than this file.

@AGENTS.md

## Commands

Run all build/test work through a sub-agent with a clear goal. Tell the sub-agent explicitly:
- **run inside the Claude Code sandbox; never set `dangerouslyDisableSandbox`. If the sandbox blocks something, report it.**
- offline: no cloud, no `terraform`/`terragrunt`/`tofu`/`pulumi`/`aws`/`gcloud` invocation, no credentials, no LLM/network calls

```sh
source .toolchain/env        # isolated Go under ./.toolchain (sets GOROOT/GOCACHE, GOFLAGS=-mod=mod, CGO_ENABLED=0)
make check                   # CI gate: vet + fmt-check + deps-check + test
make test                    # = scripts/sandbox-test.sh: the ONLY way tests run (see below)
make build                   # static ./driftguard binary + compiles every package
make dist                    # 4-platform cross-build into dist/ + checksums.txt
```

Run a single package or test with the sandbox script. Plain `go test` is refused by design:

```sh
scripts/sandbox-test.sh ./internal/engine -run TestNotifyOnlyInvariant -v
scripts/sandbox-test.sh ./internal/cli -run 'TestDetect' -v
```

How the test sandbox works:
- **Script:** `scripts/sandbox-test.sh` runs `go test` in an empty environment:
  - temp HOME/XDG/CLOUDSDK_CONFIG; AWS config/credentials files set to `/dev/null`
  - stub `aws`/`gcloud`/`terraform`/`terragrunt`/... binaries, and no `/opt/homebrew` on PATH
  - a blackholed proxy, `GOPROXY=off`, and `-count=1`
- **Guard:** every test package has `func TestMain(m *testing.M) { sandbox.Main(m) }`, which refuses to run otherwise. New test packages must add it; `TestEveryTestPackageIsSandboxed` enforces this.
- **No sockets:** tests must not open sockets (no `httptest.NewServer`). Use `internal/sandbox/memhttp` plus the package's swappable HTTP client constructor (`notify.httpClient`, `llm.newHTTPClient`).

End-to-end check with the real binaries (no cloud), using `make simulate` (`scripts/simulate.sh`):
- **What it does:** runs `init → lint → auth sim → drift --preview → drift`, then requires a real `terraform plan -detailed-exitcode` to exit 0. It runs on a temp copy of `examples/simulation/terraform`.
- **Why it needs no cloud:** the example uses Terraform's built-in `terraform_data`, so no provider is downloaded. "Live infra" is a seeded state file that differs from the code.
- **Isolation:** it runs under `env -i` with a temp HOME.
- **`auth sim`:** a simulation identity that removes all cloud credentials, config files and metadata endpoints. An optional `--endpoint` is allowed only for a loopback emulator such as LocalStack.
- **CI:** the `simulate` job in `ci.yml` runs this on every push.

Environment quirks:
- **Never use `./...`.** The repo lives under `~/Documents`, where macOS TCC blocks listing the module root. Use explicit paths (`./cmd/... ./internal/...`, which is the Makefile's `$(PKGS)`). `go mod tidy` can fail for the same reason.
- If `make` dies with `getcwd: Operation not permitted`, run the `test` recipe from the Makefile verbatim (see AGENTS.md).
- Locally `GOFLAGS=-mod=mod` lets builds update `go.mod`. CI uses `-mod=readonly`, and `scripts/deps-check.sh` rejects any direct dependency outside `hashicorp/*`, `anthropics/*`, `openai/*`.

## How a run flows (cross-package)

1. `cmd/driftguard/main.go` calls `cli.Default().Run(ctx, args)`. Each `internal/cli/*_cmd.go` file registers its command with `register(&Command{...})` in `init()`, so a new command only needs a new file. Commands return `cli.Exit(code, err)` to set the exit code (0 ok / 1 error / 2 drift).
2. `detect` / `inventory` find the tool and the units. `inventory.OrderedUnits` orders them by dependency.
3. Per unit, `newDetector` in `internal/cli/detect_cmd.go` dispatches on the tool. Terraform/OpenTofu/Terragrunt use `engine.NewRunner` plus `drift.NewTerraformDetector`. Pulumi uses `internal/pulumi` and CloudFormation uses `internal/cfn`; both shell out and are read-only. Every detector implements `drift.Detector` (`Preflight` + `Detect` → `drift.Result`).
4. `baseline` labels each finding new/known/acked/ignored. `report` renders the results (table/json/markdown/sarif/junit/html). `notify` sinks are built by `buildSinks` in `internal/cli/notify.go`.
5. `resolve` runs `loop` (codify via `resolve`/`hclsrc` → `verify`), with `backup` snapshots so `revert` can undo. `--preview` uses `diffutil` and writes nothing. `--llm` goes through `redact` → `llm.Advisory`, which is always advisory.

## Where to make common changes

- **Anything that reaches outside the process** (a new runner, LLM provider, notification sink) must refuse to construct when `DRIFTGUARD_OFFLINE` is set. The check is repeated in several places: `engine.NewRunner`, `pulumi.NewRunner`, `cfn.NewRunner`, `llm.NewProvider`, `cli.buildSinks`. Add the same check to a new factory, and add a test that proves it refuses.
- **A new IaC tool**: add an adapter package with its own `notifyonly_test.go` (see `internal/pulumi`, `internal/cfn`). Implement `drift.Detector` and add a case to `newDetector`. Its runner must expose no mutating operation.
- **Tool error messages / hints**: change only `internal/tferr`.
- **CLI flags**: the stdlib `flag` package stops parsing at the first positional argument, so flags must come before positionals. `config`/`models` strip the leading subcommand so that both orderings work.
- **Tests**: use `engine.FakeRunner`, stub `llm.Provider`, `httptest` servers, and plan-JSON fixtures in `testdata/plans/`. Inject clocks instead of reading wall-clock time.
