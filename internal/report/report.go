// Package report renders drift findings as a table, JSON, or markdown using
// only the standard library. Color is emitted only when writing to a TTY.
package report

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	htmltemplate "html/template"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"driftguard/internal/drift"
)

// Supports reports whether format is a renderable report format. SARIF and
// JUnit are machine formats intended for `detect` (code scanning / CI); HTML is
// a self-contained human dashboard.
func Supports(format string) bool {
	switch format {
	case "", "table", "json", "markdown", "sarif", "junit", "html":
		return true
	default:
		return false
	}
}

// Render writes results in the requested format.
func Render(w io.Writer, format string, results []drift.Result) error {
	switch format {
	case "json":
		return renderJSON(w, results)
	case "markdown":
		return renderMarkdown(w, results)
	case "sarif":
		return renderSARIF(w, results)
	case "junit":
		return renderJUnit(w, results)
	case "html":
		return renderHTML(w, results)
	case "table", "":
		return renderTable(w, results)
	default:
		return fmt.Errorf("unknown output format %q (want table|json|markdown|sarif|junit|html)", format)
	}
}

// Summary aggregates counts across results.
type Summary struct {
	Units    int `json:"units"`
	Drifted  int `json:"drifted_units"`
	Errored  int `json:"errored_units"`
	Findings int `json:"findings"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

func Summarize(results []drift.Result) Summary {
	s := Summary{Units: len(results)}
	for _, r := range results {
		if r.Error != "" {
			s.Errored++
		}
		if r.HasDrift {
			s.Drifted++
		}
		for _, f := range r.Findings {
			s.Findings++
			switch f.Severity {
			case drift.SevHigh:
				s.High++
			case drift.SevMedium:
				s.Medium++
			default:
				s.Low++
			}
		}
	}
	return s
}

// ChangeLines renders the changed attributes of a finding as human-readable
// "attr: before → after" strings, masking sensitive/computed values. It is the
// detail a person needs to triage drift, and is tool-agnostic (works for any
// Finding regardless of which IaC tool produced it).
func ChangeLines(f drift.Finding) []string {
	keys := map[string]struct{}{}
	for k := range f.Before {
		keys[k] = struct{}{}
	}
	for k := range f.After {
		keys[k] = struct{}{}
	}
	ordered := make([]string, 0, len(keys))
	for k := range keys {
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)

	var out []string
	for _, k := range ordered {
		switch {
		case f.SensitiveKey(k):
			out = append(out, fmt.Sprintf("%s: (sensitive) changed", k))
		case f.Unknown[k]:
			out = append(out, fmt.Sprintf("%s: (known after apply)", k))
		case !scalarEqual(f.Before[k], f.After[k]):
			out = append(out, fmt.Sprintf("%s: %v → %v", k, f.Before[k], f.After[k]))
		}
	}
	return out
}

func scalarEqual(a, b any) bool {
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// renderDetails prints the per-finding attribute diffs beneath the summary.
func renderDetails(w io.Writer, results []drift.Result) {
	var printedHeader bool
	for _, r := range results {
		for _, f := range r.Findings {
			lines := ChangeLines(f)
			if len(lines) == 0 {
				continue
			}
			if !printedHeader {
				fmt.Fprintln(w, "\nChanges:")
				printedHeader = true
			}
			fmt.Fprintf(w, "  %s (%s)\n", f.Address, f.Kind)
			for _, l := range lines {
				fmt.Fprintf(w, "    - %s\n", l)
			}
		}
	}
}

// renderErrors lists units that failed detection, if any.
func renderErrors(w io.Writer, results []drift.Result) {
	var errored []drift.Result
	for _, r := range results {
		if r.Error != "" {
			errored = append(errored, r)
		}
	}
	if len(errored) == 0 {
		return
	}
	fmt.Fprintf(w, "\nErrors (%d unit(s) could not be checked):\n", len(errored))
	for _, r := range errored {
		fmt.Fprintf(w, "  - %s: %s\n", r.Unit, r.Error)
	}
}

// hasStatus reports whether any finding carries a baseline status, i.e. a
// baseline was consulted. When false, the STATUS column is omitted so output is
// unchanged for callers that don't use the baseline (e.g. resolve --dry-run).
func hasStatus(results []drift.Result) bool {
	for _, r := range results {
		for _, f := range r.Findings {
			if f.Status != "" {
				return true
			}
		}
	}
	return false
}

func statusOr(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func renderTable(w io.Writer, results []drift.Result) error {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	showStatus := hasStatus(results)
	if showStatus {
		fmt.Fprintln(tw, "UNIT\tADDRESS\tKIND\tSEVERITY\tSOURCE\tSTATUS")
	} else {
		fmt.Fprintln(tw, "UNIT\tADDRESS\tKIND\tSEVERITY\tSOURCE")
	}
	for _, r := range results {
		for _, f := range r.Findings {
			src := "plan"
			if f.IsDrift {
				src = "out-of-band"
			}
			if showStatus {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Unit, f.Address, f.Kind, f.Severity, src, statusOr(f.Status))
			} else {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Unit, f.Address, f.Kind, f.Severity, src)
			}
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	s := Summarize(results)
	fmt.Fprintf(w, "\n%d unit(s), %d drifted, %d errored, %d finding(s): %d high, %d medium, %d low\n",
		s.Units, s.Drifted, s.Errored, s.Findings, s.High, s.Medium, s.Low)
	renderDetails(w, results)
	renderErrors(w, results)
	return nil
}

func renderJSON(w io.Writer, results []drift.Result) error {
	out := struct {
		Summary Summary        `json:"summary"`
		Results []drift.Result `json:"results"`
	}{Summary: Summarize(results), Results: results}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// ---- SARIF (GitHub code scanning) ----

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}
type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}
type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}
type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri,omitempty"`
	Rules          []sarifRule `json:"rules,omitempty"`
}
type sarifRule struct {
	ID string `json:"id"`
}
type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	Level     string          `json:"level"`
	Message   sarifText       `json:"message"`
	Locations []sarifLocation `json:"locations,omitempty"`
}
type sarifText struct {
	Text string `json:"text"`
}
type sarifLocation struct {
	PhysicalLocation struct {
		ArtifactLocation struct {
			URI string `json:"uri"`
		} `json:"artifactLocation"`
	} `json:"physicalLocation"`
}

func sarifLevel(s drift.Severity) string {
	switch s {
	case drift.SevHigh:
		return "error"
	case drift.SevMedium:
		return "warning"
	default:
		return "note"
	}
}

func renderSARIF(w io.Writer, results []drift.Result) error {
	rulesSeen := map[string]bool{}
	var out []sarifResult
	for _, r := range results {
		for _, f := range r.Findings {
			rulesSeen[string(f.Kind)] = true
			msg := fmt.Sprintf("%s: %s (%s)", f.Address, f.Kind, f.Severity)
			if lines := ChangeLines(f); len(lines) > 0 {
				msg += " — " + strings.Join(lines, "; ") // masked by ChangeLines
			}
			var loc sarifLocation
			loc.PhysicalLocation.ArtifactLocation.URI = sarifURI(r.Unit)
			out = append(out, sarifResult{
				RuleID:    string(f.Kind),
				Level:     sarifLevel(f.Severity),
				Message:   sarifText{Text: msg},
				Locations: []sarifLocation{loc},
			})
		}
	}
	rules := make([]sarifRule, 0, len(rulesSeen))
	for id := range rulesSeen {
		rules = append(rules, sarifRule{ID: id})
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].ID < rules[j].ID })

	doc := sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool:    sarifTool{Driver: sarifDriver{Name: "DriftGuard", InformationURI: "https://github.com/dikshant-devops/DriftGaurd", Rules: rules}},
			Results: out,
		}},
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

func sarifURI(unit string) string {
	if unit == "" || unit == "." {
		return "."
	}
	return strings.TrimPrefix(unit, "./")
}

// ---- JUnit XML (CI reporters) ----

type junitSuites struct {
	XMLName xml.Name     `xml:"testsuites"`
	Suites  []junitSuite `xml:"testsuite"`
}
type junitSuite struct {
	Name     string      `xml:"name,attr"`
	Tests    int         `xml:"tests,attr"`
	Failures int         `xml:"failures,attr"`
	Cases    []junitCase `xml:"testcase"`
}
type junitCase struct {
	Name      string        `xml:"name,attr"`
	ClassName string        `xml:"classname,attr"`
	Failure   *junitFailure `xml:"failure,omitempty"`
}
type junitFailure struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

func renderJUnit(w io.Writer, results []drift.Result) error {
	suite := junitSuite{Name: "driftguard"}
	for _, r := range results {
		switch {
		case r.Error != "":
			suite.Cases = append(suite.Cases, junitCase{
				Name: r.Unit + " (detect)", ClassName: r.Unit,
				Failure: &junitFailure{Message: "detection error", Text: r.Error},
			})
		case len(r.Findings) == 0:
			suite.Cases = append(suite.Cases, junitCase{Name: r.Unit, ClassName: r.Unit})
		default:
			for _, f := range r.Findings {
				suite.Cases = append(suite.Cases, junitCase{
					Name: f.Address, ClassName: r.Unit,
					Failure: &junitFailure{
						Message: string(f.Kind) + "/" + string(f.Severity),
						Text:    strings.Join(ChangeLines(f), "\n"),
					},
				})
			}
		}
	}
	suite.Tests = len(suite.Cases)
	for _, c := range suite.Cases {
		if c.Failure != nil {
			suite.Failures++
		}
	}
	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(junitSuites{Suites: []junitSuite{suite}}); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}

// ---- HTML (self-contained human dashboard) ----

func erroredResults(results []drift.Result) []drift.Result {
	var out []drift.Result
	for _, r := range results {
		if r.Error != "" {
			out = append(out, r)
		}
	}
	return out
}

type htmlRow struct {
	Unit, Address, Kind, Severity, Source, Status string
	Changes                                       []string
}

// htmlTmpl auto-escapes all interpolated values (html/template); change lines
// come from ChangeLines, which masks sensitive/computed values — so no secret
// and no injection can reach the page.
var htmlTmpl = htmltemplate.Must(htmltemplate.New("report").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>DriftGuard report</title>
<style>
body{font-family:system-ui,-apple-system,sans-serif;margin:2rem;color:#111}
h1{font-size:1.3rem}h2{font-size:1.05rem;margin-top:1.5rem}
.sev-high{color:#b00020;font-weight:600}.sev-medium{color:#b26a00}.sev-low{color:#28607a}
table{border-collapse:collapse;width:100%;margin:1rem 0}
th,td{border:1px solid #ddd;padding:.4rem .6rem;text-align:left;font-size:.9rem;vertical-align:top}
th{background:#f5f5f5}code{background:#f0f0f0;padding:.1rem .3rem;border-radius:3px}
.muted{color:#666}
</style></head><body>
<h1>DriftGuard report</h1>
<p>{{.Summary.Units}} unit(s), {{.Summary.Drifted}} drifted, {{.Summary.Errored}} errored,
{{.Summary.Findings}} finding(s): <span class="sev-high">{{.Summary.High}} high</span>,
<span class="sev-medium">{{.Summary.Medium}} medium</span>,
<span class="sev-low">{{.Summary.Low}} low</span>.</p>
{{if .Rows}}
<table><thead><tr><th>Unit</th><th>Address</th><th>Kind</th><th>Severity</th><th>Source</th><th>Status</th><th>Changes</th></tr></thead>
<tbody>
{{range .Rows}}<tr>
<td>{{.Unit}}</td><td><code>{{.Address}}</code></td><td>{{.Kind}}</td>
<td class="sev-{{.Severity}}">{{.Severity}}</td><td>{{.Source}}</td><td>{{.Status}}</td>
<td>{{range .Changes}}{{.}}<br>{{end}}</td>
</tr>{{end}}
</tbody></table>
{{else}}<p class="muted">No drift detected. ✅</p>{{end}}
{{if .Errored}}<h2>Errors</h2><ul>{{range .Errored}}<li><code>{{.Unit}}</code>: {{.Error}}</li>{{end}}</ul>{{end}}
</body></html>
`))

func renderHTML(w io.Writer, results []drift.Result) error {
	var rows []htmlRow
	for _, r := range results {
		for _, f := range r.Findings {
			src := "plan"
			if f.IsDrift {
				src = "out-of-band"
			}
			rows = append(rows, htmlRow{
				Unit: r.Unit, Address: f.Address, Kind: string(f.Kind),
				Severity: string(f.Severity), Source: src, Status: f.Status,
				Changes: ChangeLines(f),
			})
		}
	}
	data := struct {
		Summary Summary
		Rows    []htmlRow
		Errored []drift.Result
	}{Summarize(results), rows, erroredResults(results)}
	return htmlTmpl.Execute(w, data)
}

func renderMarkdown(w io.Writer, results []drift.Result) error {
	s := Summarize(results)
	fmt.Fprintf(w, "# DriftGuard report\n\n")
	fmt.Fprintf(w, "**%d unit(s), %d drifted, %d errored, %d finding(s)** — %d high / %d medium / %d low\n\n",
		s.Units, s.Drifted, s.Errored, s.Findings, s.High, s.Medium, s.Low)
	if s.Findings == 0 && s.Errored == 0 {
		fmt.Fprintln(w, "No drift detected. ✅")
		return nil
	}
	if s.Findings > 0 {
		showStatus := hasStatus(results)
		if showStatus {
			fmt.Fprintln(w, "| Unit | Address | Kind | Severity | Source | Status |")
			fmt.Fprintln(w, "|------|---------|------|----------|--------|--------|")
		} else {
			fmt.Fprintln(w, "| Unit | Address | Kind | Severity | Source |")
			fmt.Fprintln(w, "|------|---------|------|----------|--------|")
		}
		for _, r := range results {
			for _, f := range r.Findings {
				src := "plan"
				if f.IsDrift {
					src = "out-of-band"
				}
				if showStatus {
					fmt.Fprintf(w, "| %s | `%s` | %s | %s | %s | %s |\n", r.Unit, f.Address, f.Kind, f.Severity, src, statusOr(f.Status))
				} else {
					fmt.Fprintf(w, "| %s | `%s` | %s | %s | %s |\n", r.Unit, f.Address, f.Kind, f.Severity, src)
				}
			}
		}
		renderDetails(w, results)
	}
	renderErrors(w, results)
	return nil
}
