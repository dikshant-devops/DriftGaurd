package engine

import (
	"context"
	"fmt"

	tfjson "github.com/hashicorp/terraform-json"
)

// FakeRunner is a scripted Runner for tests. It records every call so tests can
// assert exactly which operations ran (and, importantly, that only read/plan
// operations exist — there is no apply to record).
type FakeRunner struct {
	Dir string

	InitErr     error
	PlanQueue   []PlanResult            // consumed in order by successive Plan calls
	PlanErr     error                   // returned by Plan if set
	Plans       map[string]*tfjson.Plan // keyed by PlanResult.PlanPath, returned by Show
	ValidateOut *tfjson.ValidateOutput  // returned by Validate
	ValidateErr error
	FmtChanged  []string // returned by Fmt(check=true)

	planIdx int
	Calls   []string // e.g. "Init", "Plan{refreshOnly:true}", "Show:dg-refresh.tfplan"
}

func (f *FakeRunner) WorkingDir() string { return f.Dir }

func (f *FakeRunner) Init(_ context.Context) error {
	f.Calls = append(f.Calls, "Init")
	return f.InitErr
}

func (f *FakeRunner) Plan(_ context.Context, opts PlanOpts) (PlanResult, error) {
	f.Calls = append(f.Calls, fmt.Sprintf("Plan{refreshOnly:%v,out:%s}", opts.RefreshOnly, opts.Out))
	if f.PlanErr != nil {
		return PlanResult{}, f.PlanErr
	}
	if f.planIdx >= len(f.PlanQueue) {
		return PlanResult{PlanPath: opts.Out}, nil
	}
	r := f.PlanQueue[f.planIdx]
	f.planIdx++
	if r.PlanPath == "" {
		r.PlanPath = opts.Out
	}
	return r, nil
}

func (f *FakeRunner) Show(_ context.Context, planPath string) (*tfjson.Plan, error) {
	f.Calls = append(f.Calls, "Show:"+planPath)
	if p, ok := f.Plans[planPath]; ok {
		return p, nil
	}
	return &tfjson.Plan{}, nil
}

func (f *FakeRunner) Validate(_ context.Context) (*tfjson.ValidateOutput, error) {
	f.Calls = append(f.Calls, "Validate")
	if f.ValidateErr != nil {
		return nil, f.ValidateErr
	}
	if f.ValidateOut != nil {
		return f.ValidateOut, nil
	}
	return &tfjson.ValidateOutput{Valid: true}, nil
}

func (f *FakeRunner) Fmt(_ context.Context, check bool) ([]string, error) {
	f.Calls = append(f.Calls, fmt.Sprintf("Fmt{check:%v}", check))
	return f.FmtChanged, nil
}
