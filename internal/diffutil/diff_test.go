package diffutil

import (
	"fmt"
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

// TestSeparateHunksForDistantEdits: two edits far apart produce two small
// hunks, and unchanged lines between them are never shown as -/+.
func TestSeparateHunksForDistantEdits(t *testing.T) {
	var a, b []string
	for i := 1; i <= 30; i++ {
		a = append(a, fmt.Sprintf("line %d", i))
		b = append(b, fmt.Sprintf("line %d", i))
	}
	b[2] = "line 3 CHANGED"
	b[25] = "line 26 CHANGED"
	d := Unified("f", "f", []byte(strings.Join(a, "\n")+"\n"), []byte(strings.Join(b, "\n")+"\n"))
	if strings.Count(d, "@@ ") != 2 {
		t.Fatalf("want 2 hunks:\n%s", d)
	}
	for _, l := range strings.Split(d, "\n") {
		if (strings.HasPrefix(l, "-line") || strings.HasPrefix(l, "+line")) && !strings.Contains(l, "line 3") && !strings.Contains(l, "line 26") {
			t.Fatalf("unchanged line marked as changed: %q\n%s", l, d)
		}
	}
	if !strings.Contains(d, "@@ -1,6 +1,6 @@") || !strings.Contains(d, "@@ -23,7 +23,7 @@") {
		t.Errorf("hunk headers:\n%s", d)
	}
}
