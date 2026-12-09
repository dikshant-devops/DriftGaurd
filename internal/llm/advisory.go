package llm

import (
	"context"

	"driftguard/internal/drift"
)

// Annotated pairs a finding with the LLM's suggestion.
type Annotated struct {
	Unit       string        `json:"unit"`
	Finding    drift.Finding `json:"finding"`
	Suggestion Suggestion    `json:"suggestion"`
}

// defaultMaxCalls bounds how many provider calls a single run may make. The loop
// can invoke Assist once per attempt, so without a cap a many-finding unit over
// several attempts could fan out into hundreds of sequential API calls.
const defaultMaxCalls = 20

// Advisory adapts a Provider to the loop's Assist hook. It is deliberately
// advisory-only: it records suggestions and ALWAYS returns applied=false, so
// the loop never treats an LLM response as an applied fix. The resolve command
// surfaces the collected suggestions to the user afterward.
//
// It is bounded: each distinct finding (by unit+address) is queried at most
// once across all attempts, and the total number of provider calls is capped.
type Advisory struct {
	p        Provider
	maxCalls int
	calls    int
	seen     map[string]bool
	skipped  int
	items    []Annotated
}

// NewAdvisory wraps a provider with the default call cap.
func NewAdvisory(p Provider) *Advisory {
	return &Advisory{p: p, maxCalls: defaultMaxCalls, seen: map[string]bool{}}
}

// Assist satisfies loop.Assist. It asks the provider about each not-yet-seen
// finding (up to the call cap) and records the reply, but never reports a change
// as applied.
func (a *Advisory) Assist(ctx context.Context, unitDir string, findings []drift.Finding, diagnostics []string) (bool, error) {
	for _, f := range findings {
		key := unitDir + "\x00" + f.Address
		if a.seen[key] {
			continue
		}
		if a.calls >= a.maxCalls {
			a.skipped++
			continue
		}
		a.seen[key] = true
		a.calls++
		s, err := a.p.Suggest(ctx, BuildRequest(f, diagnostics))
		if err != nil {
			continue // advisory: ignore provider errors, keep the loop deterministic
		}
		a.items = append(a.items, Annotated{Unit: unitDir, Finding: f, Suggestion: s})
	}
	return false, nil
}

// Suggestions returns everything collected during the run.
func (a *Advisory) Suggestions() []Annotated { return a.items }

// Skipped reports how many findings were not sent to the provider because the
// per-run call cap was reached.
func (a *Advisory) Skipped() int { return a.skipped }
