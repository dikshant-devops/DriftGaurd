package cli

import (
	"context"
	"strings"
	"testing"

	"driftguard/internal/cloudauth"
)

func fakeVerifier(t *testing.T, sim string) {
	t.Helper()
	prev := newVerifier
	newVerifier = func() (*cloudauth.Verifier, error) {
		return &cloudauth.Verifier{Exec: &cloudauth.FakeExec{Out: map[string]string{
			"aws sts get-caller-identity":       `{"Arn":"arn:aws:iam::111122223333:user/drift-ro"}`,
			"aws iam simulate-principal-policy": sim,
		}}}, nil
	}
	t.Cleanup(func() { newVerifier = prev })
}

func TestAuthAWSVerifiesAndSaves(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out, _ := captureOutput(t)
	fakeVerifier(t, `{"EvaluationResults":[{"EvalActionName":"ec2:RunInstances","EvalDecision":"implicitDeny"}]}`)
	if err := runAuth(context.Background(), []string{"aws", "--profile", "drift-ro", "--state-bucket", "tfstate"}); err != nil {
		t.Fatalf("auth aws: %v", err)
	}
	if !strings.Contains(out.String(), "is read-only") {
		t.Errorf("output:\n%s", out.String())
	}
	out.Reset()
	if err := runAuth(context.Background(), []string{"status"}); err != nil || !strings.Contains(out.String(), "* default") {
		t.Fatalf("status: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := runAuth(context.Background(), []string{"check"}); err != nil || !strings.Contains(out.String(), "OK:") {
		t.Fatalf("check: %v\n%s", err, out.String())
	}
}

func TestAuthRefusesWritableIdentity(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	captureOutput(t)
	fakeVerifier(t, `{"EvaluationResults":[{"EvalActionName":"iam:CreateUser","EvalDecision":"allowed"}]}`)
	err := runAuth(context.Background(), []string{"aws", "--profile", "admin"})
	if err == nil || !strings.Contains(err.Error(), "NOT read-only") {
		t.Fatalf("admin identity must be refused: %v", err)
	}
	if st, _ := cloudauth.Load(); len(st.Profiles) != 0 {
		t.Error("a non-read-only profile must not be saved")
	}
}
