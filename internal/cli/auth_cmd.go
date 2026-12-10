package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"driftguard/internal/cloudauth"
)

func init() {
	register(&Command{
		Name:    "auth",
		Summary: "Configure and verify the read-only cloud identity (aws|gcp|sim|status|check|use|logout)",
		Run:     runAuth,
	})
}

// newVerifier builds the real verifier; tests swap in fakes.
var newVerifier = cloudauth.NewVerifier

// requireReadOnly verifies the active identity and isolates it in this
// process's environment so terraform/terragrunt see only it. Tests swap it.
var requireReadOnly = func(ctx context.Context) (cloudauth.Result, error) {
	v := &cloudauth.Verifier{}
	if st, err := cloudauth.Load(); err == nil {
		if p, ok := st.ActiveProfile(); !ok || p.Cloud != "sim" {
			if v, err = newVerifier(); err != nil {
				return cloudauth.Result{}, err
			}
		}
	}
	res, _, err := cloudauth.RequireReadOnly(ctx, v)
	if err != nil {
		return res, err
	}
	if err := res.ApplyToProcess(); err != nil {
		return res, err
	}
	return res, nil
}

func runAuth(ctx context.Context, args []string) error {
	sub := "status"
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(defaultApp.errOut, authUsage)
		return nil
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "aws", "gcp", "sim":
		return runAuthAdd(ctx, sub, args)
	case "status":
		return runAuthStatus()
	case "check":
		res, err := requireReadOnly(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(defaultApp.out, "OK: %s identity %s is read-only\n", res.Cloud, res.Principal)
		for _, w := range res.Warnings {
			fmt.Fprintf(defaultApp.out, "warning: %s\n", w)
		}
		return nil
	case "use":
		if len(args) != 1 {
			return fmt.Errorf("usage: driftguard auth use NAME")
		}
		st, err := cloudauth.Load()
		if err != nil {
			return err
		}
		if _, ok := st.Profiles[args[0]]; !ok {
			return fmt.Errorf("no auth profile %q (have: %s)", args[0], strings.Join(st.Names(), ", "))
		}
		st.Active = args[0]
		return st.Save()
	case "logout":
		st, err := cloudauth.Load()
		if err != nil {
			return err
		}
		name := st.Active
		if len(args) == 1 {
			name = args[0]
		}
		delete(st.Profiles, name)
		if st.Active == name {
			st.Active = ""
		}
		if err := st.Save(); err != nil {
			return err
		}
		fmt.Fprintf(defaultApp.out, "removed auth profile %q (no credentials were stored; nothing else to revoke)\n", name)
		return nil
	case "-h", "--help", "help":
		fmt.Fprint(defaultApp.errOut, authUsage)
		return nil
	default:
		return fmt.Errorf("unknown auth subcommand %q\n\n%s", sub, authUsage)
	}
}

const authUsage = `Usage:
  driftguard auth aws [--name N] (--profile P | --role-arn ARN [--external-id X] [--profile SOURCE] | --web-identity [--role-arn ARN]) [--region R] [--state-bucket B]
  driftguard auth gcp [--name N] (--key-file /abs/sa.json | --impersonate SA_EMAIL | --wif-config /abs/cfg.json) --project P [--state-bucket B]
  driftguard auth sim [--name N] [--endpoint http://localhost:4566]
  driftguard auth status | check | use NAME | logout [NAME]

'auth sim' is for local simulation (examples/simulation, scripts/simulate.sh):
no cloud credentials at all — every credential variable, config file and
metadata endpoint is removed, optionally pointing AWS at a loopback emulator
such as LocalStack with its throwaway test keys.

DriftGuard only ever READS: it refuses to plan unless the identity is proven
read-only (AWS IAM policy simulation / GCP testIamPermissions over a sample of
write permissions, including writes to the state bucket). Only references
(profile name, role ARN, key-file path) are stored, in
~/.config/driftguard/auth.json (0600) — never secrets.
`

func runAuthAdd(ctx context.Context, cloud string, args []string) error {
	fs := defaultApp.flagSet("auth " + cloud)
	p := cloudauth.Profile{Cloud: cloud}
	defName := "default"
	if cloud == "sim" {
		defName = "sim"
	}
	fs.StringVar(&p.Name, "name", defName, "profile name")
	fs.StringVar(&p.StateBucket, "state-bucket", "", "state bucket to verify (no write, can read)")
	var skipVerify bool
	if cloud == "sim" {
		fs.StringVar(&p.Endpoint, "endpoint", "", "optional loopback emulator endpoint (e.g. LocalStack http://localhost:4566)")
	} else if cloud == "aws" {
		fs.StringVar(&p.AWSProfile, "profile", "", "named AWS CLI profile (or the source profile for --role-arn)")
		fs.StringVar(&p.RoleARN, "role-arn", "", "read-only IAM role to assume")
		fs.StringVar(&p.ExternalID, "external-id", "", "external ID for --role-arn")
		fs.BoolVar(&p.WebIdentity, "web-identity", false, "CI OIDC: use AWS_ROLE_ARN + AWS_WEB_IDENTITY_TOKEN_FILE")
		fs.StringVar(&p.Region, "region", "", "AWS region")
	} else {
		fs.StringVar(&p.KeyFile, "key-file", "", "absolute path to a service-account key JSON (path stored, contents never copied)")
		fs.StringVar(&p.Impersonate, "impersonate", "", "read-only service account to impersonate")
		fs.StringVar(&p.WIFConfig, "wif-config", "", "absolute path to a workload identity federation config")
		fs.StringVar(&p.Project, "project", "", "GCP project to verify against")
	}
	fs.BoolVar(&skipVerify, "no-verify", false, "save without verifying now (drift/ci still verify before every run)")
	fs.Usage = func() { fmt.Fprint(defaultApp.errOut, authUsage+"\nFlags:\n"); fs.PrintDefaults() }
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := p.Validate(); err != nil {
		return err
	}
	st, err := cloudauth.Load()
	if err != nil {
		return err
	}
	st.Profiles[p.Name] = p
	st.Active = p.Name
	if !skipVerify {
		v := &cloudauth.Verifier{}
		if cloud != "sim" {
			var err error
			if v, err = newVerifier(); err != nil {
				return err
			}
		}
		res, err := v.Verify(ctx, p)
		if err != nil {
			return fmt.Errorf("verification failed (profile not saved): %w", err)
		}
		if !res.ReadOnly {
			return fmt.Errorf("profile not saved: %w", cloudauth.NotReadOnlyError(res))
		}
		p.Principal = res.Principal
		st.Profiles[p.Name] = p
		fmt.Fprintf(defaultApp.out, "verified: %s identity %s is read-only\n", cloud, res.Principal)
		for _, w := range res.Warnings {
			fmt.Fprintf(defaultApp.out, "warning: %s\n", w)
		}
	}
	if err := st.Save(); err != nil {
		return err
	}
	path, _ := cloudauth.Path()
	fmt.Fprintf(defaultApp.out, "saved auth profile %q (active) to %s\n", p.Name, path)
	return nil
}

func runAuthStatus() error {
	st, err := cloudauth.Load()
	if err != nil {
		return err
	}
	if len(st.Profiles) == 0 {
		return errors.New("no auth profiles; run 'driftguard auth aws ...' or 'driftguard auth gcp ...'")
	}
	for _, n := range st.Names() {
		p := st.Profiles[n]
		mark := " "
		if n == st.Active {
			mark = "*"
		}
		verified := "never verified"
		if !p.VerifiedAt.IsZero() {
			verified = "verified read-only " + p.VerifiedAt.Format("2006-01-02 15:04Z")
		}
		fmt.Fprintf(defaultApp.out, "%s %-12s %-4s %-40s %s\n", mark, n, p.Cloud, orDash(p.Principal), verified)
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
