# Local drift simulation

Exercise the full harness end to end with the **real** `terraform` (and
optionally `terragrunt`) binaries, but with no cloud, no credentials and no
network.

- **Resource type:** every resource is Terraform's built-in `terraform_data`,
  so `init` downloads nothing.
- **"Live infrastructure":** a state file (`live-state/`) that differs from the
  code. That is exactly what a normal `plan` reports as drift.

    scripts/simulate.sh            # or: make simulate

The script runs these steps on a throwaway copy:
1. `init` builds the repo graph.
2. `lint` checks the code.
3. `auth sim` sets up an identity that removes all cloud credentials.
4. `drift --preview` shows the edits, then `drift` pulls the live values into
   code.
5. `terraform plan -detailed-exitcode` must exit 0, meaning the code now
   matches "reality".

| Drifted resource | Code | Live (state) | Expected fix |
|---|---|---|---|
| `terraform_data.app` | `var.size` = `t3.micro` (tfvars) | `t3.large` | `terraform.tfvars` |
| `terraform_data.bucket` | literal `dev-logs` | `dev-logs-v2` | the literal |
| `terraform_data.tier` | `local.tier` = `standard` | `premium` | the local |
| `module.svc.terraform_data.this` | `replicas = 2` (call arg) | `3` | the module call argument, not `modules/svc` |

For AWS-API realism, run LocalStack (`docker run -p 4566:4566 localstack/localstack`).
Then point the provider at it, and use `driftguard auth sim --endpoint http://localhost:4566`,
which only accepts a loopback endpoint and LocalStack's throwaway `test` keys.
