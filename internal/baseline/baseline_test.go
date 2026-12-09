package baseline

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"driftguard/internal/drift"
)

func upd(unit, addr string, before, after map[string]any) drift.Finding {
	return drift.Finding{
		Unit: unit, Address: addr, Type: "aws_instance", Name: "x",
		Kind: drift.KindUpdate, Before: before, After: after,
	}
}

var t0 = time.Unix(1_700_000_000, 0)

func TestNewThenKnownAfterRecord(t *testing.T) {
	s := New()
	f := upd(".", "aws_instance.web",
		map[string]any{"instance_type": "t3.micro"},
		map[string]any{"instance_type": "t3.large"})

	if got := s.Classify([]drift.Finding{f})[0].Status; got != StatusNew {
		t.Fatalf("first sighting = %s, want new", got)
	}
	s.Record([]drift.Finding{f}, t0)
	if got := s.Classify([]drift.Finding{f})[0].Status; got != StatusKnown {
		t.Fatalf("after record = %s, want known", got)
	}
}

func TestMaterialChangeResurfacesAckedFinding(t *testing.T) {
	s := New()
	f := upd(".", "aws_instance.web",
		map[string]any{"instance_type": "t3.micro"},
		map[string]any{"instance_type": "t3.large"})
	s.Record([]drift.Finding{f}, t0)
	if n := s.Ack("", "aws_instance.web"); n != 1 {
		t.Fatalf("ack matched %d entries, want 1", n)
	}
	if got := s.Classify([]drift.Finding{f})[0].Status; got != StatusAcked {
		t.Fatalf("after ack = %s, want acked", got)
	}

	// The drift changes materially — the old ack must not hide it.
	f2 := upd(".", "aws_instance.web",
		map[string]any{"instance_type": "t3.large"},
		map[string]any{"instance_type": "t3.xlarge"})
	if got := s.Classify([]drift.Finding{f2})[0].Status; got != StatusNew {
		t.Fatalf("material re-drift = %s, want new", got)
	}
	// Recording the new reality clears the stale ack in the stored entry.
	s.Record([]drift.Finding{f2}, t0)
	key := identityKey(f2)
	if s.Entries[key].Acked {
		t.Error("material change should have cleared the ack on record")
	}
}

func TestIgnoreWholeResource(t *testing.T) {
	s := New()
	s.AddIgnore(Rule{Address: "aws_instance.bastion"})
	f := upd(".", "aws_instance.bastion",
		map[string]any{"instance_type": "a"}, map[string]any{"instance_type": "b"})
	if got := s.Classify([]drift.Finding{f})[0].Status; got != StatusIgnored {
		t.Fatalf("whole-resource ignore = %s, want ignored", got)
	}
	// A different resource is unaffected.
	other := upd(".", "aws_instance.web",
		map[string]any{"instance_type": "a"}, map[string]any{"instance_type": "b"})
	if got := s.Classify([]drift.Finding{other})[0].Status; got != StatusNew {
		t.Fatalf("unrelated resource = %s, want new", got)
	}
}

func TestIgnoreAttribute(t *testing.T) {
	s := New()
	s.AddIgnore(Rule{Address: "*", Attr: "tags"})

	// Only tags drifted → fully ignored.
	tagsOnly := upd(".", "aws_s3_bucket.b",
		map[string]any{"tags": map[string]any{"x": "1"}},
		map[string]any{"tags": map[string]any{"x": "2"}})
	if got := s.Classify([]drift.Finding{tagsOnly})[0].Status; got != StatusIgnored {
		t.Fatalf("tags-only drift = %s, want ignored", got)
	}

	// tags + instance_type drifted → new, with tags excluded from material.
	mixed := upd(".", "aws_instance.web",
		map[string]any{"tags": map[string]any{"x": "1"}, "instance_type": "t3.micro"},
		map[string]any{"tags": map[string]any{"x": "2"}, "instance_type": "t3.large"})
	c := s.Classify([]drift.Finding{mixed})[0]
	if c.Status != StatusNew {
		t.Fatalf("mixed drift = %s, want new", c.Status)
	}
	if len(c.Material) != 1 || c.Material[0] != "instance_type" {
		t.Fatalf("material = %v, want [instance_type]", c.Material)
	}
}

func TestIgnoredAttrDoesNotAffectHash(t *testing.T) {
	// A resource is recorded with a material attr; later only the IGNORED attr
	// wobbles → it must stay "known", not re-surface.
	s := New()
	s.AddIgnore(Rule{Address: "*", Attr: "tags"})
	f := upd(".", "aws_instance.web",
		map[string]any{"instance_type": "t3.micro", "tags": map[string]any{"t": "1"}},
		map[string]any{"instance_type": "t3.large", "tags": map[string]any{"t": "2"}})
	s.Record([]drift.Finding{f}, t0)

	wobble := upd(".", "aws_instance.web",
		map[string]any{"instance_type": "t3.micro", "tags": map[string]any{"t": "9"}},
		map[string]any{"instance_type": "t3.large", "tags": map[string]any{"t": "8"}})
	if got := s.Classify([]drift.Finding{wobble})[0].Status; got != StatusKnown {
		t.Fatalf("ignored-attr wobble = %s, want known (hash must exclude tags)", got)
	}
}

func TestValueHashSensitivityAndStability(t *testing.T) {
	s := New()
	f1 := upd(".", "a.b", map[string]any{"x": "1"}, map[string]any{"x": "2"})
	f2 := upd(".", "a.b", map[string]any{"x": "1"}, map[string]any{"x": "3"})
	_, h1, _, _ := s.analyze(f1)
	_, h1again, _, _ := s.analyze(f1)
	_, h2, _, _ := s.analyze(f2)
	if h1 != h1again {
		t.Error("hash of the same finding must be stable")
	}
	if h1 == h2 {
		t.Error("a different After value must change the hash")
	}
}

func TestAttributelessKindTracked(t *testing.T) {
	// A replace with no attribute-level diff is still real drift: never ignored
	// by an attribute rule, tracked as new until recorded.
	s := New()
	s.AddIgnore(Rule{Address: "*", Attr: "tags"})
	repl := drift.Finding{Unit: ".", Address: "aws_db_instance.main", Kind: drift.KindReplace, Replace: []string{`["engine_version"]`}}
	if got := s.Classify([]drift.Finding{repl})[0].Status; got != StatusNew {
		t.Fatalf("attribute-less replace = %s, want new", got)
	}
	s.Record([]drift.Finding{repl}, t0)
	if got := s.Classify([]drift.Finding{repl})[0].Status; got != StatusKnown {
		t.Fatalf("after record = %s, want known", got)
	}
	// But a whole-resource ignore still suppresses it.
	s.AddIgnore(Rule{Address: "aws_db_instance.main"})
	if got := s.Classify([]drift.Finding{repl})[0].Status; got != StatusIgnored {
		t.Fatalf("whole-resource ignore on replace = %s, want ignored", got)
	}
}

func TestActionable(t *testing.T) {
	cs := []Classified{{Status: StatusKnown}, {Status: StatusAcked}, {Status: StatusIgnored}}
	if !Actionable(cs, false) {
		t.Error("known should count as drift when not new-only")
	}
	if Actionable(cs, true) {
		t.Error("known/acked/ignored must NOT count under new-only")
	}
	cs = append(cs, Classified{Status: StatusNew})
	if !Actionable(cs, true) {
		t.Error("new must count under new-only")
	}
}

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := New()
	f := upd(".", "aws_instance.web", map[string]any{"x": "a"}, map[string]any{"x": "b"})
	s.Record([]drift.Finding{f}, t0)
	s.Ack("", "aws_instance.web")
	s.AddIgnore(Rule{Address: "aws_x.*", Attr: "tags"})

	if err := Save(Path(dir), s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 1 || len(got.Ignores) != 1 {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	key := identityKey(f)
	if !got.Entries[key].Acked || got.Entries[key].FirstSeen == "" {
		t.Errorf("entry not fully round-tripped: %+v", got.Entries[key])
	}
}

func TestLoadMissingReturnsEmpty(t *testing.T) {
	got, err := Load(Path(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 0 || got.Version != SchemaVersion {
		t.Errorf("missing baseline should be empty at current version: %+v", got)
	}
}

func TestLoadRejectsNewerVersion(t *testing.T) {
	dir := t.TempDir()
	p := Path(dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"version":999}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("expected rejection of a newer-than-supported schema version")
	}
}
