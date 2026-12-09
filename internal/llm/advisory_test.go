package llm

import (
	"context"
	"strconv"
	"testing"

	"driftguard/internal/drift"
)

// countingProvider is a stub Provider that records how many times it was asked.
// It performs NO network I/O — advisory tests stay fully offline.
type countingProvider struct{ calls int }

func (c *countingProvider) Name() string { return "counting" }
func (c *countingProvider) Suggest(_ context.Context, _ Request) (Suggestion, error) {
	c.calls++
	return Suggestion{Diagnosis: "ok"}, nil
}

func findingsN(n int) []drift.Finding {
	fs := make([]drift.Finding, n)
	for i := range fs {
		fs[i] = drift.Finding{Address: "aws_instance.web" + strconv.Itoa(i), Kind: drift.KindUpdate}
	}
	return fs
}

func TestAdvisoryNeverReportsApplied(t *testing.T) {
	a := NewAdvisory(&countingProvider{})
	applied, err := a.Assist(context.Background(), ".", findingsN(1), nil)
	if err != nil || applied {
		t.Fatalf("advisory must return applied=false, err=nil; got applied=%v err=%v", applied, err)
	}
}

func TestAdvisoryDedupesAcrossAttempts(t *testing.T) {
	cp := &countingProvider{}
	a := NewAdvisory(cp)
	fs := findingsN(2)
	// Same findings queried twice (as the loop would across attempts).
	_, _ = a.Assist(context.Background(), ".", fs, nil)
	_, _ = a.Assist(context.Background(), ".", fs, nil)
	if cp.calls != 2 {
		t.Errorf("expected 2 provider calls (deduped), got %d", cp.calls)
	}
	if len(a.Suggestions()) != 2 {
		t.Errorf("expected 2 suggestions, got %d", len(a.Suggestions()))
	}
}

func TestAdvisoryCapsCalls(t *testing.T) {
	cp := &countingProvider{}
	a := NewAdvisory(cp)
	a.maxCalls = 3
	_, _ = a.Assist(context.Background(), ".", findingsN(10), nil)
	if cp.calls != 3 {
		t.Errorf("expected calls capped at 3, got %d", cp.calls)
	}
	if a.Skipped() != 7 {
		t.Errorf("expected 7 skipped, got %d", a.Skipped())
	}
}
