package diffutil

import (
	"strings"
	"testing"
)

func TestUnifiedShowsChange(t *testing.T) {
	a := []byte("resource \"x\" \"y\" {\n  instance_type = \"t3.micro\"\n  name = \"web\"\n}\n")
	b := []byte("resource \"x\" \"y\" {\n  instance_type = \"t3.large\"\n  name = \"web\"\n}\n")
	d := Unified("a.tf", "a.tf", a, b)
	if !strings.Contains(d, "@@") {
		t.Errorf("missing hunk header:\n%s", d)
	}
	if !strings.Contains(d, "-  instance_type = \"t3.micro\"") {
		t.Errorf("missing deletion line:\n%s", d)
	}
	if !strings.Contains(d, "+  instance_type = \"t3.large\"") {
		t.Errorf("missing insertion line:\n%s", d)
	}
	// Unchanged neighbors appear as context (space-prefixed), not -/+.
	if !strings.Contains(d, " resource \"x\" \"y\" {") {
		t.Errorf("missing leading context:\n%s", d)
	}
	if !strings.Contains(d, "  name = \"web\"") {
		t.Errorf("missing trailing context:\n%s", d)
	}
}

func TestUnifiedEmptyWhenEqual(t *testing.T) {
	a := []byte("same\ncontent\n")
	if got := Unified("x", "x", a, a); got != "" {
		t.Errorf("equal inputs should yield empty diff, got %q", got)
	}
}

func TestUnifiedPureInsertion(t *testing.T) {
	a := []byte("line1\nline3\n")
	b := []byte("line1\nline2\nline3\n")
	d := Unified("a", "b", a, b)
	if !strings.Contains(d, "+line2") {
		t.Errorf("expected inserted line:\n%s", d)
	}
}
