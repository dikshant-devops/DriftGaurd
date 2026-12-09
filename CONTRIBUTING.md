# Contributing to DriftGuard

Thanks for your interest! A few conventions keep this project consistent and safe.

## Development

    source .toolchain/env   # isolated Go toolchain (or use your own Go >= 1.25)
    make check              # vet + fmt-check + deps-check + test (the CI gate)
    make build              # static binary
    make dist               # cross-compiled release binaries

Everything must pass `make check` before a PR. Format with `gofmt`.

## Non-negotiable invariants

Read `AGENTS.md` first — it is the durable design context. In particular:

1. **Notify-only.** Never add an `apply`/`destroy` path. The `engine.Runner`
   interface must expose no mutating operation.
2. **No cloud/LLM/notification egress in build or test.** Tests must run under
   `DRIFTGUARD_OFFLINE=1` with credentials scrubbed, using fakes / `httptest`.
   New egress factories must honor the offline gate.
3. **Dependency governance.** Direct dependencies are limited to the Go standard
   library and vendor-official SDKs under `hashicorp/*`, `anthropics/*`,
   `openai/*`. `scripts/deps-check.sh` enforces this. If a general-purpose helper
   is attractive, reimplement the minimal slice in-house instead of adding it.
4. **Redaction before egress; secrets from env only.** Never persist secrets;
   never send attribute values to a notification sink.

## Tests

- Drive the engine via `engine.FakeRunner`; drive providers/sinks via stub
  implementations or `net/http/httptest`. Never call a real provider, terraform,
  terragrunt, or network endpoint from a test.
- Add tests alongside behavior changes; keep them hermetic and deterministic
  (inject clocks/timestamps rather than using wall-clock time).

## Commit / PR

- Keep changes focused; update `AGENTS.md`/`README.md`/`ROADMAP.md` when a
  decision, invariant, or user-facing surface changes.
