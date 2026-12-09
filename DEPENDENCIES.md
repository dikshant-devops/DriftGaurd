# Dependency governance

DriftGuard holds cloud credentials, invokes Terraform/Terragrunt, and can send
data to an LLM. The largest realistic security risk is a supply-chain
compromise of a dependency running with those privileges. We therefore
restrict dependencies to sources with strong, accountable governance.

## Policy

**Allowed direct dependencies:**
1. The **Go standard library** (Go team; Go 1 compatibility promise; security-patched).
2. **Vendor-official SDKs published under the vendor's own GitHub org**, for a
   product we integrate with:
   - `github.com/hashicorp/*` — Terraform tooling
   - `github.com/anthropics/anthropic-sdk-go`
   - `github.com/openai/openai-go`

**Disallowed:** general-purpose utilities maintained by individuals/small
groups without company or foundation backing (e.g. `spf13/cobra`,
`spf13/viper`, `charmbracelet/*`). Where such a library is attractive, we read
its source and reimplement the minimal slice we need in the standard library.

**Transitive dependencies** pulled in by the allowed vendor SDKs are accepted
as vendor-managed, but are scanned (`govulncheck`) and pinned (`go.sum`).

**Enforcement:** `scripts/deps-check.sh` (run in CI and via `make deps-check`)
fails the build if any *direct* require in `go.mod` falls outside the
allow-list. `GOFLAGS=-mod=readonly` in CI prevents silent additions.

## ADRs (one per decision)

- **CLI framework → stdlib `flag` + `internal/cli` router.** cobra/viper are
  individually maintained. We reimplemented subcommand dispatch and help
  (~150 LOC). No auto-generated shell completions in v1 (acceptable trade-off).
- **Config → stdlib `encoding/json`.** JSON instead of YAML to avoid a
  third-party YAML parser.
- **Terminal output → stdlib `text/tabwriter` + ANSI.** charmbracelet libs
  avoided; color auto-disabled when stdout is not a TTY.
- **Terraform execution → `github.com/hashicorp/terraform-exec` (allowed).**
  Official HashiCorp; typed, no-shell invocation.
- **Plan/state parsing → `github.com/hashicorp/terraform-json` (allowed).**
- **HCL read/edit → `github.com/hashicorp/hcl/v2` + `hclwrite` (allowed).**
- **Tool version detect → `github.com/hashicorp/go-version` (allowed).**
- **Anthropic / OpenAI → official SDKs (allowed).**
- **Ollama → stdlib `net/http`.** The local `/api/chat` endpoint is trivial;
  no dependency warranted.
