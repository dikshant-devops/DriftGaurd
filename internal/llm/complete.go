package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Completer is implemented by every provider: one raw text completion.
type Completer interface {
	Complete(ctx context.Context, req Request) (string, error)
}

// ErrBudget is returned when a request would exceed the run's token budget.
var ErrBudget = errors.New("token budget exhausted for this run")

// Budget caps the (estimated) tokens a run may spend: input ≈ chars/4 plus
// the requested output cap. It is deliberately conservative — it bounds the
// worst case before any request is sent.
type Budget struct {
	Limit int
	Used  int
}

// Estimate returns the worst-case token cost of req.
func Estimate(req Request) int { return (len(req.System)+len(req.Prompt))/4 + req.maxTokens() }

// Reserve charges req against the budget, or returns ErrBudget.
func (b *Budget) Reserve(req Request) error {
	if b == nil || b.Limit <= 0 {
		return nil
	}
	est := Estimate(req)
	if b.Used+est > b.Limit {
		return fmt.Errorf("%w (need ~%d, %d of %d used)", ErrBudget, est, b.Used, b.Limit)
	}
	b.Used += est
	return nil
}

// Client wraps a provider with a token budget and an on-disk response cache
// (.driftguard/cache/llm), so re-running drift on an unchanged situation costs
// zero tokens.
type Client struct {
	P        Provider
	Budget   *Budget
	CacheDir string // "" disables caching
	Hits     int
	Calls    int
}

// Complete returns the model's raw text for req.
func (c *Client) Complete(ctx context.Context, req Request) (string, error) {
	cp, ok := c.P.(Completer)
	if !ok {
		return "", fmt.Errorf("provider %s does not support raw completions", c.P.Name())
	}
	key := cacheKey(c.P.Name(), req)
	if c.CacheDir != "" {
		if b, err := os.ReadFile(filepath.Join(c.CacheDir, key+".txt")); err == nil {
			c.Hits++
			return string(b), nil
		}
	}
	if err := c.Budget.Reserve(req); err != nil {
		return "", err
	}
	c.Calls++
	text, err := cp.Complete(ctx, req)
	if err != nil {
		return "", err
	}
	if c.CacheDir != "" {
		if err := os.MkdirAll(c.CacheDir, 0o700); err == nil {
			_ = os.WriteFile(filepath.Join(c.CacheDir, key+".txt"), []byte(text), 0o600)
		}
	}
	return text, nil
}

func cacheKey(provider string, req Request) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00%s\x00%s", provider, req.maxTokens(), req.System, req.Prompt)
	return hex.EncodeToString(h.Sum(nil))[:32]
}
