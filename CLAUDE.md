# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

`AGENTS.md` is the design document (invariants, layered architecture, package map, key flows, on-disk state, status) and is imported below. When a decision, invariant, package or command changes, update `AGENTS.md` in the same change, plus `README.md`/`ROADMAP.md` if it's user-facing. This file only covers how Claude should work here.

@AGENTS.md

## Working rules for Claude

- **Build, test and simulate through a sub-agent** with a clear goal. Tell it explicitly:
  - stay inside the Claude Code sandbox and never set `dangerouslyDisableSandbox`; if the sandbox blocks something, report the exact error rather than working around it;
  - no cloud, no credentials, no LLM calls;
  - never run `terraform`/`terragrunt`/`tofu` `apply`/`destroy`/`import`/`state`/`refresh`, or `aws`/`gcloud` (`.claude/settings.json` denies these).
- **Never read** `~/.aws`, `~/.config/gcloud` or `~/.config/driftguard`.
- **Commits and PRs carry no Claude/AI attribution:** no `Co-Authored-By`, no "Generated with" footer. The repo identity is `dikshant-devops`, pushed to `git@github.com:dikshant-devops/DriftGaurd.git` (the spelling is intentional), branch `master`.
- **Don't weaken a guardrail to make a test pass.** That covers the sandbox guard, offline gates, allowlists, the read-only check, the lint gate and the codify fan-out rules. Fix the code or the test.

## Commands

```sh
source .toolchain/env        # isolated Go (GOROOT/GOCACHE under ./.toolchain, GOFLAGS=-mod=mod, CGO_ENABLED=0)
make check                   # CI gate: vet + fmt-check + deps-check + test
make test                    # = scripts/sandbox-test.sh — the ONLY way tests run
make simulate                # = scripts/simulate.sh — real terraform end-to-end, no cloud
make build                   # static ./driftguard + compile every package
make dist                    # 4-platform cross-build into dist/ + checksums.txt
```

Single package or test (a plain `go test` is refused by design):

```sh
scripts/sandbox-test.sh ./internal/repograph -run TestTraceThroughModuleToTFVars -v
scripts/sandbox-test.sh ./internal/cli -run 'TestDrift|TestCI' -v
KEEP=1 scripts/simulate.sh   # keep the simulation work dir for inspection
```

CLI help is grouped by workflow (`driftguard -h`). The typical flow is `init → lint → auth aws|gcp|sim → drift --preview → drift → ci --pr`, with `review`, `generate`, `context --trace`, `models` and `doctor` alongside.

## Writing tests

- **Guard:** every new test package needs `func TestMain(m *testing.M) { sandbox.Main(m) }`, enforced by `TestEveryTestPackageIsSandboxed`.
- **No sockets:** use `internal/sandbox/memhttp` and swap the package's HTTP client or factory (`notify.httpClient`, `llm.newHTTPClient`, `forge.GitHub{HTTP:…}`, `generate.Registry{HTTP:…}`).
- **Fakes:** `engine.FakeRunner` (scripted `PlanQueue`, `Plans` keyed by plan path), `engine.FakeToolExec`, `cloudauth.FakeExec`, and stub `llm.Provider`/`Completer` types.
- **CLI tests:** use `copyFixture`, `captureOutput`, `useFakeRunner` and `ciRepo` in `internal/cli/*_test.go`.
- **Fixtures:** `testdata/repos/{tf-multienv,tg-live}`, `testdata/plans/*.json`. In plan fixtures for normal-plan drift, `Before` is live and `After` is code.
- **Git:** tests that need git create throwaway repos with a local bare remote; the sandbox gives git no global config.
- **Clocks:** inject them (`now`); never read wall-clock time in assertions.

## Where to make common changes

- **New command:**
  1. add `internal/cli/<name>_cmd.go` with `register(&Command{...})`;
  2. add it to `commandGroups` in `cli.go`;
  3. make `-h` exit 0 (use `parseFlags` or `parseInterleaved`);
  4. document it in `README.md` and in the AGENTS.md package map.
- **Anything that reaches outside the process:** it must refuse under `DRIFTGUARD_OFFLINE`, go through an allowlist where it shells out, and come with a test proving both.
- **New lint rule:** add it to `lint.Rules` and `checker`; add the explanation to `review.why`; add a test in `internal/lint`.
- **New codify target kind:** add the hop in `repograph/trace.go` (with `Consumers`/`Instances`), map it in `resolve.targetLocation` to an `hclsrc.ExprPath`, and test the fan-out refusal.
- **New model provider kind:** add it to `llm/keys.go` (`Kinds`, `envKey`, defaults) and `build()` in `provider.go`; it must implement `Completer`.
- **Tool error hints:** change only `internal/tferr`.

## Environment quirks

- **Never use `./...` locally.** macOS TCC blocks listing the module root under `~/Documents`. Use `./cmd/... ./internal/...` (the Makefile's `$(PKGS)`). `go mod tidy` can fail for the same reason.
- **`getcwd` errors:** if `make` dies with `getcwd: Operation not permitted`, run the scripts directly.
- **Dependencies:** CI uses `GOFLAGS=-mod=readonly`, and `scripts/deps-check.sh` rejects any direct dependency outside `hashicorp/*`, `anthropics/*`, `openai/*`. Importing `go-cty` directly would trip it.
- **Sandbox writes:** the Claude Bash sandbox blocks writes under `~/.claude`; use the Edit/Write tools for memory files.
