package cli

import (
	"context"
	"testing"
	"time"

	"driftguard/internal/baseline"
	"driftguard/internal/drift"
)

// seedBaseline writes a state.json under dir containing one tracked finding.
func seedBaseline(t *testing.T, dir string) {
	t.Helper()
	bl := baseline.New()
	bl.Record([]drift.Finding{{
		Unit: ".", Address: "aws_instance.web", Kind: drift.KindUpdate,
		Before: map[string]any{"instance_type": "t3.micro"},
		After:  map[string]any{"instance_type": "t3.large"},
	}}, time.Unix(1_700_000_000, 0))
	if err := baseline.Save(baseline.Path(dir), bl); err != nil {
		t.Fatal(err)
	}
}

func TestAckPersistsToState(t *testing.T) {
	dir := t.TempDir()
	seedBaseline(t, dir)
	if err := runAck(context.Background(), []string{"--path", dir, "aws_instance.web"}); err != nil {
		t.Fatalf("ack: %v", err)
	}
	got, err := baseline.Load(baseline.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	acked := false
	for _, e := range got.Entries {
		if e.Address == "aws_instance.web" && e.Acked {
			acked = true
		}
	}
	if !acked {
		t.Error("ack did not persist to state.json")
	}
}

func TestAckUnknownAddressErrors(t *testing.T) {
	dir := t.TempDir()
	if err := runAck(context.Background(), []string{"--path", dir, "nope.x"}); err == nil {
		t.Error("ack on an empty baseline should error")
	}
}

func TestIgnorePersistsRule(t *testing.T) {
	dir := t.TempDir()
	if err := runIgnore(context.Background(), []string{"--path", dir, "--attr", "tags", "aws_*"}); err != nil {
		t.Fatalf("ignore: %v", err)
	}
	got, err := baseline.Load(baseline.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Ignores) != 1 || got.Ignores[0].Address != "aws_*" || got.Ignores[0].Attr != "tags" {
		t.Errorf("ignore rule not persisted: %+v", got.Ignores)
	}
}

func TestStatusOnEmptyBaselineIsNotAnError(t *testing.T) {
	if err := runStatus(context.Background(), []string{"--path", t.TempDir()}); err != nil {
		t.Fatalf("status on an empty baseline should not error: %v", err)
	}
}
