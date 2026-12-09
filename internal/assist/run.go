package assist

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"driftguard/internal/backup"
	"driftguard/internal/diffutil"
	"driftguard/internal/drift"
	"driftguard/internal/llm"
	"driftguard/internal/repograph"
)

// RunOptions wires one gated assist attempt for a unit.
type RunOptions struct {
	Client   *llm.Client
	Graph    *repograph.Graph
	Root     string
	Unit     string
	Findings []drift.Finding // drift the deterministic codifier left behind
	Backup   *backup.Set
	// Gate returns the number of NEW lint errors after the edit (0 = pass).
	Gate func(ctx context.Context) (int, error)
	// Replan returns how many findings remain after the edit and whether the
	// configuration is still valid (fmt + validate + plan).
	Replan    func(ctx context.Context) (remaining int, valid bool, err error)
	PackChars int
	MaxTokens int
}

// Result is the outcome of one attempt.
type Result struct {
	Applied     bool
	Converged   bool // remaining == 0 after the edit
	Files       []string
	Explanation string
	Reason      string // why nothing was kept
	Diff        string
}

// Run asks the model once, and keeps its edit only if it stages cleanly,
// passes the lint gate, keeps the configuration valid, and strictly reduces
// the remaining drift. Otherwise every file is restored byte-for-byte.
func Run(ctx context.Context, o RunOptions) Result {
	before := len(o.Findings)
	if before == 0 {
		return Result{Reason: "nothing left to fix"}
	}
	maxTok := o.MaxTokens
	if maxTok <= 0 {
		maxTok = 4000
	}
	prompt := Pack(o.Graph, o.Root, o.Unit, o.Findings, PackOptions{MaxChars: o.PackChars})
	text, err := o.Client.Complete(ctx, llm.Request{System: SystemPrompt, Prompt: prompt, MaxTokens: maxTok})
	if err != nil {
		return Result{Reason: "model request: " + err.Error()}
	}
	p, err := ParseProposal(text)
	if err != nil {
		return Result{Reason: err.Error()}
	}
	if len(p.Edits) == 0 {
		return Result{Explanation: p.Explanation, Reason: "model found no safe edit: " + p.Explanation}
	}
	ch, err := Stage(o.Root, p)
	if err != nil {
		return Result{Explanation: p.Explanation, Reason: "rejected proposal: " + err.Error()}
	}
	if o.Backup != nil {
		for _, rel := range ch.Files() {
			if err := o.Backup.Save(filepath.Join(o.Root, filepath.FromSlash(rel))); err != nil {
				return Result{Reason: "backup: " + err.Error()}
			}
		}
	}
	if err := ch.Write(); err != nil {
		_ = ch.Rollback()
		return Result{Reason: "writing edits: " + err.Error()}
	}
	fail := func(reason string) Result {
		if err := ch.Rollback(); err != nil {
			reason += " (ROLLBACK FAILED: " + err.Error() + "; run 'driftguard revert')"
		}
		return Result{Explanation: p.Explanation, Reason: reason}
	}
	if o.Gate != nil {
		n, err := o.Gate(ctx)
		if err != nil {
			return fail("lint gate error: " + err.Error())
		}
		if n > 0 {
			return fail(fmt.Sprintf("model edit introduced %d new lint error(s); rolled back", n))
		}
	}
	remaining, valid, err := o.Replan(ctx)
	switch {
	case err != nil:
		return fail("re-plan after model edit failed: " + err.Error())
	case !valid:
		return fail("model edit produced invalid configuration; rolled back")
	case remaining >= before:
		return fail(fmt.Sprintf("model edit did not reduce drift (%d -> %d findings); rolled back", before, remaining))
	}
	var diff strings.Builder
	for _, rel := range ch.Files() {
		diff.WriteString(diffutil.Unified(rel, rel, ch.Original[rel], ch.Updated[rel]))
	}
	return Result{Applied: true, Converged: remaining == 0, Files: ch.Files(), Explanation: p.Explanation, Diff: diff.String()}
}
