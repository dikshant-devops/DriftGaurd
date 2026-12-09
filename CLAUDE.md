# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

`AGENTS.md` is the main design document for this repo. It covers the invariants, the package map, error-handling rules and roadmap status. It is imported below. Keep it accurate: when a decision or invariant changes, update `AGENTS.md` (and `README.md`/`ROADMAP.md` if the change is user-facing) in the same change, rather than this file.

@AGENTS.md

## Commands

Run all build/test work through a sub-agent with a clear goal. Tell the sub-agent explicitly: **offline, no cloud, no `terraform`/`terragrunt`/`tofu`/`pulumi`/`aws` invocation, no credentials, no LLM/network calls.**

```sh
source .toolchain/env        # isolated Go under ./.toolchain (sets GOROOT/GOCACHE, GOFLAGS=-mod=mod, CGO_ENABLED=0)
make check                   # CI gate: vet + fmt-check + deps-check + test
make test                    # hermetic: scrubs cloud/LLM/notify env vars, sets DRIFTGUARD_OFFLINE=1
make build                   # static ./driftguard binary + compiles every package
make dist                    # 4-platform cross-build into dist/ + checksums.txt
```

Run a single package or test. Always keep the offline gate on. For full parity with `make test`, also unset the credential vars it lists:

```sh
DRIFTGUARD_OFFLINE=1 go test ./internal/engine -run TestNotifyOnlyInvariant -v
DRIFTGUARD_OFFLINE=1 go test ./internal/cli -run 'TestDetect' -v
```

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
