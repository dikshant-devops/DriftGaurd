# DriftGuard GitHub Action

A composite action that installs DriftGuard and runs read-only drift detection.
It is **notify-only** — it never applies changes.

## Exit-code contract

`detect` (and this action) use `terraform plan -detailed-exitcode` semantics:

| Code | Meaning |
|------|---------|
| 0 | no drift |
| 2 | drift detected |
| 1 | error |

## Example: drift as code-scanning alerts on a schedule

```yaml
name: drift
on:
  schedule: [{ cron: "0 6 * * *" }]  # daily
  workflow_dispatch:

permissions:
  contents: read
  security-events: write  # to upload SARIF

jobs:
  detect:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      # (configure cloud credentials here, e.g. aws-actions/configure-aws-credentials)
      - id: drift
        uses: dikshant-devops/DriftGaurd/packaging/action@master
        with:
          path: environments/prod
          output: sarif
          report-file: driftguard.sarif
          fail-on-drift: "false"   # report via SARIF instead of failing
      - uses: github/codeql-action/upload-sarif@v3
        with:
          sarif_file: driftguard.sarif
```

## Example: fail a PR check on new drift

```yaml
      - uses: dikshant-devops/DriftGaurd/packaging/action@master
        with:
          path: .
          output: table
          new-only: "true"
          fail-on-drift: "true"
```

Credentials are your responsibility to configure in the workflow (DriftGuard uses
the same ambient cloud auth Terraform does). DriftGuard sends nothing anywhere
unless you enable notifications; SARIF/JUnit reports contain no attribute values.
