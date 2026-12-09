package tferr

import (
	"errors"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		msg  string
		want Class
	}{
		{"Error acquiring the state lock", ClassLock},
		{"ConditionalCheckFailedException: lock is held", ClassLock},
		{"NoCredentialProviders: no valid providers in chain", ClassAuth},
		{"AccessDenied: not authorized", ClassAuth},
		{"error initializing the backend: bucket does not exist", ClassBackend},
		{`Error: Backend initialization required, please run "terraform init"`, ClassBackend},
		{"dial tcp 10.0.0.1:443: i/o timeout", ClassNetwork},
		{"some totally different problem", ClassUnknown},
	}
	for _, c := range cases {
		if got := Classify(errors.New(c.msg)); got != c.want {
			t.Errorf("Classify(%q) = %q, want %q", c.msg, got, c.want)
		}
	}
}

// TestLockSubstringNotOverbroad is the regression guard for the original bug:
// the bare word "lock" must not classify unrelated messages.
func TestLockSubstringNotOverbroad(t *testing.T) {
	for _, msg := range []string{
		"deadlock detected in database",
		"resource aws_lb.block created",
		"clock skew between client and server",
	} {
		if got := Classify(errors.New(msg)); got == ClassLock {
			t.Errorf("Classify(%q) = lock, expected non-lock", msg)
		}
	}
}

func TestShouldEscalateAndHint(t *testing.T) {
	if !ShouldEscalate(errors.New("Error acquiring the state lock")) {
		t.Error("state lock should escalate")
	}
	if ShouldEscalate(errors.New("mystery failure")) {
		t.Error("unknown error should NOT escalate (propagate as a possible bug)")
	}
	if Hint(errors.New("AccessDenied")) == "" {
		t.Error("auth error should have a hint")
	}
	if Hint(errors.New("mystery failure")) != "" {
		t.Error("unknown error should have no hint")
	}
	if Hint(nil) != "" {
		t.Error("nil error should have no hint")
	}
}
