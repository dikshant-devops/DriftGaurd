package report

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"strings"
	"testing"

	"driftguard/internal/drift"
)

func TestSupports(t *testing.T) {
	for _, f := range []string{"", "table", "json", "markdown", "sarif", "junit", "html"} {
		if !Supports(f) {
			t.Errorf("%q should be supported", f)
		}
	}
	if Supports("yaml") {
		t.Error("yaml should not be supported")
	}
}

func TestRenderSARIF(t *testing.T) {
	results := []drift.Result{{
		Unit: "environments/dev", HasDrift: true,
		Findings: []drift.Finding{{
			Address: "aws_instance.web", Kind: drift.KindUpdate, Severity: drift.SevMedium,
			Before:    map[string]any{"instance_type": "t3.micro", "password": "SEKRIT-OLD"},
			After:     map[string]any{"instance_type": "t3.large", "password": "SEKRIT-NEW"},
			Sensitive: map[string]bool{"password": true},
		}},
	}}
	var buf bytes.Buffer
	if err := Render(&buf, "sarif", results); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if err := json.Unmarshal(buf.Bytes(), &map[string]any{}); err != nil {
		t.Fatalf("SARIF is not valid JSON: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"version": "2.1.0"`) || !strings.Contains(out, "aws_instance.web") {
		t.Errorf("SARIF missing expected content:\n%s", out)
	}
	if !strings.Contains(out, `"level": "warning"`) {
		t.Errorf("medium severity should map to SARIF warning:\n%s", out)
	}
	if !strings.Contains(out, "(sensitive) changed") {
		t.Errorf("sensitive attr should be masked in SARIF:\n%s", out)
	}
	if strings.Contains(out, "SEKRIT") {
		t.Errorf("SARIF leaked a sensitive value:\n%s", out)
	}
}

func TestRenderHTML(t *testing.T) {
	results := []drift.Result{
		{Unit: ".", HasDrift: true, Findings: []drift.Finding{{
			Address: "aws_instance.web", Kind: drift.KindUpdate, Severity: drift.SevMedium, Status: "new",
			Before:    map[string]any{"instance_type": "t3.micro", "password": "SEKRIT-OLD"},
			After:     map[string]any{"instance_type": "t3.large", "password": "SEKRIT-NEW"},
			Sensitive: map[string]bool{"password": true},
		}}},
		{Unit: "broken", Error: "backend unreachable"},
	}
	var buf bytes.Buffer
	if err := Render(&buf, "html", results); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"<!doctype html", "aws_instance.web", "instance_type: t3.micro", "(sensitive) changed", "backend unreachable"} {
		if !strings.Contains(out, want) {
			t.Errorf("HTML report missing %q", want)
		}
	}
	if strings.Contains(out, "SEKRIT") {
		t.Errorf("HTML report leaked a sensitive value:\n%s", out)
	}
}

func TestRenderJUnit(t *testing.T) {
	results := []drift.Result{
		{Unit: "clean-unit"},
		{Unit: "drifted", HasDrift: true, Findings: []drift.Finding{{
			Address: "aws_instance.web", Kind: drift.KindUpdate, Severity: drift.SevMedium,
		}}},
		{Unit: "broken", Error: "backend unreachable"},
	}
	var buf bytes.Buffer
	if err := Render(&buf, "junit", results); err != nil {
		t.Fatal(err)
	}
	var suites junitSuites
	if err := xml.Unmarshal(buf.Bytes(), &suites); err != nil {
		t.Fatalf("JUnit is not valid XML: %v\n%s", err, buf.String())
	}
	if len(suites.Suites) != 1 {
		t.Fatalf("suites = %d, want 1", len(suites.Suites))
	}
	s := suites.Suites[0]
	if s.Tests != 3 || s.Failures != 2 {
		t.Errorf("tests=%d failures=%d, want 3/2", s.Tests, s.Failures)
	}
	out := buf.String()
	if !strings.Contains(out, "aws_instance.web") || !strings.Contains(out, "backend unreachable") {
		t.Errorf("JUnit missing expected content:\n%s", out)
	}
}

func TestSummarizeCountsErrors(t *testing.T) {
	results := []drift.Result{
		{Unit: "ok", HasDrift: false},
		{Unit: "drifted", HasDrift: true, Findings: []drift.Finding{{Severity: drift.SevHigh}}},
		{Unit: "broken", Error: "preflight failed: credentials"},
	}
	s := Summarize(results)
	if s.Units != 3 || s.Drifted != 1 || s.Errored != 1 || s.High != 1 {
		t.Errorf("summary = %+v", s)
	}
}

func TestChangeLines(t *testing.T) {
	f := drift.Finding{
		Before:    map[string]any{"instance_type": "t3.micro", "secret": "old", "id": "x"},
		After:     map[string]any{"instance_type": "t3.large", "secret": "new", "id": "y"},
		Sensitive: map[string]bool{"secret": true},
		Unknown:   map[string]bool{"id": true},
	}
	lines := ChangeLines(f)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "instance_type: t3.micro → t3.large") {
		t.Errorf("missing scalar diff:\n%s", joined)
	}
	if !strings.Contains(joined, "secret: (sensitive) changed") {
		t.Errorf("sensitive value not masked:\n%s", joined)
	}
	if strings.Contains(joined, "old") || strings.Contains(joined, "new") {
		t.Errorf("sensitive value leaked:\n%s", joined)
	}
	if !strings.Contains(joined, "id: (known after apply)") {
		t.Errorf("unknown value not labeled:\n%s", joined)
	}
}

func TestRenderTableShowsDiff(t *testing.T) {
	results := []drift.Result{{
		Unit:     ".",
		HasDrift: true,
		Findings: []drift.Finding{{
			Address: "aws_instance.web", Kind: drift.KindUpdate, Severity: drift.SevMedium,
			Before: map[string]any{"instance_type": "t3.micro"},
			After:  map[string]any{"instance_type": "t3.large"},
		}},
	}}
	var buf bytes.Buffer
	if err := Render(&buf, "table", results); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "instance_type: t3.micro → t3.large") {
		t.Errorf("table missing change detail:\n%s", buf.String())
	}
}

func TestRenderTableShowsStatusWhenPresent(t *testing.T) {
	results := []drift.Result{{
		Unit: ".", HasDrift: true,
		Findings: []drift.Finding{{
			Address: "aws_instance.web", Kind: drift.KindUpdate, Severity: drift.SevMedium, Status: "new",
		}},
	}}
	var buf bytes.Buffer
	if err := Render(&buf, "table", results); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "STATUS") || !strings.Contains(out, "new") {
		t.Errorf("expected a STATUS column showing 'new':\n%s", out)
	}
}

func TestRenderTableOmitsStatusWhenAbsent(t *testing.T) {
	results := []drift.Result{{
		Unit: ".", HasDrift: true,
		Findings: []drift.Finding{{Address: "aws_instance.web", Kind: drift.KindUpdate, Severity: drift.SevMedium}},
	}}
	var buf bytes.Buffer
	if err := Render(&buf, "table", results); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "STATUS") {
		t.Errorf("STATUS column must be omitted when no finding has a status:\n%s", buf.String())
	}
}

func TestRenderTableShowsErrors(t *testing.T) {
	results := []drift.Result{{Unit: "broken", Error: "backend unreachable"}}
	var buf bytes.Buffer
	if err := Render(&buf, "table", results); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "broken") || !strings.Contains(out, "backend unreachable") {
		t.Errorf("errored unit not surfaced:\n%s", out)
	}
	if !strings.Contains(out, "1 errored") {
		t.Errorf("summary line missing errored count:\n%s", out)
	}
}
