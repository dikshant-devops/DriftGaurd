package findings

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func sample() Report {
	var r Report
	r.Add(
		Finding{Rule: "DG005", Severity: Info, Message: "variable \"x\" has no description", File: "a/main.tf", Line: 3, Source: "driftguard"},
		Finding{Rule: "DG003", Severity: Error, Message: "module not pinned", Fix: "set version", File: "a/main.tf", Line: 9, Source: "driftguard"},
		Finding{Rule: "tflint:x", Severity: Warning, Message: "w", File: "b/main.tf", Line: 1, Source: "tflint"},
	)
	r.Note("checkov not installed; skipped")
	return r
}

func TestSortCountsPassed(t *testing.T) {
	r := sample()
	r.Sort()
	if r.Findings[0].Severity != Error || r.Findings[2].Severity != Info {
		t.Fatalf("not sorted by severity: %+v", r.Findings)
	}
	if e, w, i := r.Counts(); e != 1 || w != 1 || i != 1 || r.Passed() {
		t.Fatalf("counts %d/%d/%d passed=%v", e, w, i, r.Passed())
	}
}

func TestRenderFormats(t *testing.T) {
	for _, f := range []string{"table", "json", "markdown", "sarif", "junit"} {
		var b bytes.Buffer
		if err := Render(&b, f, sample()); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if !strings.Contains(b.String(), "DG003") {
			t.Errorf("%s output missing rule id:\n%s", f, b.String())
		}
	}
	var b bytes.Buffer
	_ = Render(&b, "sarif", sample())
	var log struct {
		Runs []struct {
			Results []struct {
				Locations []struct {
					PhysicalLocation struct {
						Region struct{ StartLine int } `json:"region"`
					} `json:"physicalLocation"`
				} `json:"locations"`
			} `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(b.Bytes(), &log); err != nil {
		t.Fatal(err)
	}
	if log.Runs[0].Results[0].Locations[0].PhysicalLocation.Region.StartLine != 9 {
		t.Errorf("sarif should carry line numbers: %s", b.String())
	}
	var tbl bytes.Buffer
	_ = Render(&tbl, "table", sample())
	if !strings.Contains(tbl.String(), "fix: set version") || !strings.Contains(tbl.String(), "note: checkov") {
		t.Errorf("table should show fixes and notes:\n%s", tbl.String())
	}
}
