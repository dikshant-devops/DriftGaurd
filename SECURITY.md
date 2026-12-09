# Security Policy

## Reporting a vulnerability

Please report suspected vulnerabilities privately via GitHub Security Advisories
("Report a vulnerability" on the repository's Security tab), or by email to the
maintainers. Do not open a public issue for security reports. We aim to
acknowledge within a few business days.

## Security posture

DriftGuard is designed to be safe by construction:

- **Notify-only.** The engine exposes no `apply`/`destroy` operation — there is
  no code path that mutates cloud infrastructure. Enforced by
  `internal/engine/notifyonly_test.go`.
- **No cloud/LLM/notification egress during build or test.** `DRIFTGUARD_OFFLINE=1`
  makes the cloud runner, LLM provider, and notification sink factories refuse to
  construct real clients; `make test` sets it and scrubs cloud/LLM/notification
  credentials from the environment. Tests use in-memory fakes and `httptest`.
- **Redaction before egress.** LLM prompts and notifications carry redacted,
  structural summaries — Terraform-sensitive values (including nested and
  before-only) are masked, and notification payloads contain no attribute values.
- **Secrets are env-only.** API keys, webhook URLs, and HMAC/SMTP secrets are read
  from the environment at call time and are never written to config or state.
- **Dependency governance.** Direct dependencies are limited to the Go standard
  library and vendor-official SDKs (`hashicorp/*`, `anthropics/*`, `openai/*`),
  enforced in CI by `scripts/deps-check.sh` and scanned with `govulncheck`.

## Local artifacts

`.driftguard/backups/` (written by `resolve`) contains copies of your source
files and is created `0600`; `.driftguard/` is gitignored by the scaffolder.
Plan artifacts are written to a temporary directory and cleaned up, never left in
your working tree.
