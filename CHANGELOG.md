# Changelog

All notable changes to DriftGuard are documented here. The format is loosely
based on [Keep a Changelog](https://keepachangelog.com/); versions follow semver.

## [Unreleased]

### Added
- **Drift baseline / new-vs-known** (`internal/baseline`): schema-versioned
  `.driftguard/state.json`, plus `baseline`, `status`, `ack`, and `ignore`
  commands. `detect` annotates findings new/known/acked/ignored and supports
  `--new-only`.
- **Notifications + guard** (`internal/notify`, stdlib-only): Slack, HMAC-signed
  webhook, SMTP, and GitHub issue-comment sinks; `detect --notify`; and a
  `guard` command (one-shot or `--interval` daemon) that alerts only on NEW
  drift. Offline-gated; payloads carry no attribute values.
- **`resolve --preview`**: shows the exact codify edits as a unified diff without
  writing (new `internal/diffutil`).
- **Automatic backups + `revert`** (`internal/backup`): `resolve` snapshots
  source before editing so a run can be undone byte-for-byte.
- **Cloud-aware scaffolder** (`build --cloud aws|gcp|azure`): pinned providers,
  the matching remote-state backend, naming/tagging locals, governance files,
  and a reviewable state-backend **bootstrap** module. `build` writes an
  authoritative `.driftguard/{config,inventory}.json` so `detect` runs zero-touch.
- **Real-repo detection fidelity**: `-var-file` / `-backend-config` via per-unit
  inventory fields and repeatable `--var-file` / `--backend-config` flags.
- Distribution: `LICENSE` (Apache-2.0), tag-triggered release workflow,
  `SECURITY.md`, `CONTRIBUTING.md`, and a working installer/formula.

### Changed
- Plan artifacts (`dg-*.tfplan`) now go to a temp scratch dir and are cleaned up.
- Redaction masks nested and before-only sensitive values and scrubs diagnostics
  before any egress.
- CLI hardening: `-h` exits 0; `--output` validated and honored on
  detect/resolve/verify; added `--version`; validated `llm.provider`; corrupt
  inventories are surfaced rather than silently re-scanned.
- `inventory.json` is schema-versioned.

### Security
- Notification and LLM egress are opt-in, offline-gated, and redacted; secrets
  are read from the environment and never persisted.
