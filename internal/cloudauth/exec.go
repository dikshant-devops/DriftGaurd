// Package cloudauth configures and VERIFIES the cloud identity DriftGuard uses
// to read state and run plans. DriftGuard mandates a read-only identity: before
// any drift run it proves (via IAM policy simulation on AWS, testIamPermissions
// on GCP) that the identity cannot write infrastructure or the state backend,
// and refuses to run otherwise.
//
// Only references are persisted (profile name, role ARN, key-file path) in
// ~/.config/driftguard/auth.json (0600); secret material is never copied. All
// cloud calls shell out to the official `aws` / `gcloud` CLIs through an
// allowlist (or stdlib HTTPS for GCP IAM checks), and every entry point refuses
// to run under DRIFTGUARD_OFFLINE, so tests can only use fakes.
package cloudauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Exec runs an allowlisted cloud CLI command with an explicit environment.
type Exec interface {
	Run(ctx context.Context, env []string, name string, args ...string) (stdout []byte, err error)
}

// allowed lists the only cloud CLI invocations DriftGuard may make — all
// read-only identity/permission queries, plus obtaining short-lived read creds.
var allowed = [][]string{
	{"aws", "sts", "get-caller-identity"},
	{"aws", "sts", "assume-role"},
	{"aws", "iam", "simulate-principal-policy"},
	{"aws", "iam", "get-role"},
	{"aws", "iam", "list-attached-role-policies"},
	{"aws", "iam", "list-attached-user-policies"},
	{"gcloud", "auth", "print-access-token"},
	{"gcloud", "config", "get-value"},
}

// CheckArgs validates an invocation against the allowlist.
func CheckArgs(name string, args []string) error {
	for _, a := range allowed {
		if a[0] != name || len(args) < len(a)-1 {
			continue
		}
		ok := true
		for i, want := range a[1:] {
			if args[i] != want {
				ok = false
				break
			}
		}
		if ok {
			return nil
		}
	}
	return fmt.Errorf("%s %s is not an allowlisted read-only auth command", name, strings.Join(firstN(args, 2), " "))
}

func firstN(ss []string, n int) []string {
	if len(ss) < n {
		return ss
	}
	return ss[:n]
}

// Offline reports whether DRIFTGUARD_OFFLINE is set.
func Offline() bool { return os.Getenv("DRIFTGUARD_OFFLINE") != "" }

// ErrOffline is returned by every real cloud entry point in offline mode.
var ErrOffline = errors.New("DRIFTGUARD_OFFLINE is set: refusing to contact a cloud provider")

type osExec struct{}

// NewExec returns the real CLI runner (refused offline).
func NewExec() (Exec, error) {
	if Offline() {
		return nil, ErrOffline
	}
	return osExec{}, nil
}

func (osExec) Run(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	if err := CheckArgs(name, args); err != nil {
		return nil, err
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("%s CLI not found on PATH: %w", name, err)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s %s: %s", name, strings.Join(firstN(args, 2), " "), msg)
	}
	return stdout.Bytes(), nil
}

// FakeExec scripts CLI responses for tests: key is "name arg0 arg1".
type FakeExec struct {
	Out   map[string]string
	Err   map[string]error
	Calls []string
	Envs  [][]string
}

func (f *FakeExec) Run(_ context.Context, env []string, name string, args ...string) ([]byte, error) {
	if err := CheckArgs(name, args); err != nil {
		return nil, err
	}
	key := name + " " + strings.Join(firstN(args, 2), " ")
	f.Calls = append(f.Calls, name+" "+strings.Join(args, " "))
	f.Envs = append(f.Envs, env)
	if err := f.Err[key]; err != nil {
		return nil, err
	}
	return []byte(f.Out[key]), nil
}
