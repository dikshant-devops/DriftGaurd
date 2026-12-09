// Package findings is the generic, file/line-addressed result type shared by
// lint, the validation gate, and repo review — anything that is "a rule fired
// at a place in the source", as opposed to drift.Finding (a resource that
// differs from reality).
package findings

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
)

// Severity levels, most severe first.
type Severity string

const (
	Error   Severity = "error"
	Warning Severity = "warning"
	Info    Severity = "info"
)

func (s Severity) rank() int {
	switch s {
	case Error:
		return 0
	case Warning:
		return 1
	default:
		return 2
	}
}

// Finding is one rule result at a source location.
type Finding struct {
	Rule     string   `json:"rule"` // e.g. DG003, tflint:terraform_unused_declarations
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
	Fix      string   `json:"fix,omitempty"`  // concrete remediation
	File     string   `json:"file,omitempty"` // repo-relative
	Line     int      `json:"line,omitempty"`
	Unit     string   `json:"unit,omitempty"` // unit or module dir
	Source   string   `json:"source"`         // driftguard | tflint | terraform | terragrunt | checkov | trivy
}

// Report is a set of findings plus notes about what could not run.
type Report struct {
	Findings []Finding `json:"findings"`
	Notes    []string  `json:"notes,omitempty"` // e.g. "tflint not installed; skipped"
}

// Add appends findings.
func (r *Report) Add(fs ...Finding) { r.Findings = append(r.Findings, fs...) }

// Note records a non-finding observation (skipped tool, etc.).
func (r *Report) Note(format string, a ...any) { r.Notes = append(r.Notes, fmt.Sprintf(format, a...)) }

// Merge folds another report in.
func (r *Report) Merge(o Report) {
	r.Findings = append(r.Findings, o.Findings...)
	r.Notes = append(r.Notes, o.Notes...)
}

// Sort orders findings by severity, then file, line, rule.
func (r *Report) Sort() {
	sort.SliceStable(r.Findings, func(i, j int) bool {
		a, b := r.Findings[i], r.Findings[j]
		if a.Severity.rank() != b.Severity.rank() {
			return a.Severity.rank() < b.Severity.rank()
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Rule < b.Rule
	})
}

// Counts returns the number of findings per severity.
func (r Report) Counts() (errors, warnings, infos int) {
	for _, f := range r.Findings {
		switch f.Severity {
		case Error:
			errors++
		case Warning:
			warnings++
		default:
			infos++
		}
	}
	return
}

// Passed reports whether there are no error-severity findings.
func (r Report) Passed() bool {
	e, _, _ := r.Counts()
	return e == 0
}

// Formats accepted by Render.
func Supports(format string) bool {
	switch format {
	case "", "table", "text", "json", "markdown", "sarif", "junit":
		return true
	}
	return false
}

// Render writes the report. table/text is the human default.
func Render(w io.Writer, format string, r Report) error {
	r.Sort()
	switch format {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	case "markdown":
		return renderMarkdown(w, r)
	case "sarif":
		return renderSARIF(w, r)
	case "junit":
		return renderJUnit(w, r)
	default:
		return renderTable(w, r)
	}
}

func where(f Finding) string {
	switch {
	case f.File != "" && f.Line > 0:
		return fmt.Sprintf("%s:%d", f.File, f.Line)
	case f.File != "":
		return f.File
	default:
		return f.Unit
	}
}

func renderTable(w io.Writer, r Report) error {
	e, wn, in := r.Counts()
	if len(r.Findings) == 0 {
		fmt.Fprintln(w, "No issues found.")
	} else {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "SEVERITY\tRULE\tLOCATION\tMESSAGE")
		for _, f := range r.Findings {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", f.Severity, f.Rule, where(f), f.Message)
			if f.Fix != "" {
				fmt.Fprintf(tw, "\t\t\t  fix: %s\n", f.Fix)
			}
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	fmt.Fprintf(w, "\n%d error(s), %d warning(s), %d info\n", e, wn, in)
	for _, n := range r.Notes {
		fmt.Fprintf(w, "note: %s\n", n)
	}
	return nil
}

func renderMarkdown(w io.Writer, r Report) error {
	e, wn, in := r.Counts()
	fmt.Fprintf(w, "**%d error(s), %d warning(s), %d info**\n\n", e, wn, in)
	if len(r.Findings) > 0 {
		fmt.Fprintln(w, "| Severity | Rule | Location | Message | Fix |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		for _, f := range r.Findings {
			fmt.Fprintf(w, "| %s | `%s` | `%s` | %s | %s |\n", f.Severity, f.Rule, where(f), mdEscape(f.Message), mdEscape(f.Fix))
		}
	}
	for _, n := range r.Notes {
		fmt.Fprintf(w, "\n> note: %s\n", n)
	}
	return nil
}

func mdEscape(s string) string { return strings.ReplaceAll(s, "|", `\|`) }

type sarifLog struct {
	Version string     `json:"version"`
	Schema  string     `json:"$schema"`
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
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}
type sarifRule struct {
	ID   string        `json:"id"`
	Help *sarifMessage `json:"help,omitempty"`
}
type sarifMessage struct {
	Text string `json:"text"`
}
type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	Level     string          `json:"level"`
	Message   sarifMessage    `json:"message"`
	Locations []sarifLocation `json:"locations,omitempty"`
}
type sarifLocation struct {
	PhysicalLocation sarifPhysical `json:"physicalLocation"`
}
type sarifPhysical struct {
	ArtifactLocation sarifArtifact `json:"artifactLocation"`
	Region           *sarifRegion  `json:"region,omitempty"`
}
type sarifArtifact struct {
	URI string `json:"uri"`
}
type sarifRegion struct {
	StartLine int `json:"startLine"`
}

func renderSARIF(w io.Writer, r Report) error {
	rules := map[string]sarifRule{}
	var results []sarifResult
	for _, f := range r.Findings {
		if _, ok := rules[f.Rule]; !ok {
			rule := sarifRule{ID: f.Rule}
			if f.Fix != "" {
				rule.Help = &sarifMessage{Text: f.Fix}
			}
			rules[f.Rule] = rule
		}
		res := sarifResult{RuleID: f.Rule, Level: sarifLevel(f.Severity), Message: sarifMessage{Text: f.Message}}
		if f.File != "" {
			loc := sarifLocation{PhysicalLocation: sarifPhysical{ArtifactLocation: sarifArtifact{URI: f.File}}}
			if f.Line > 0 {
				loc.PhysicalLocation.Region = &sarifRegion{StartLine: f.Line}
			}
			res.Locations = []sarifLocation{loc}
		}
		results = append(results, res)
	}
	ids := make([]string, 0, len(rules))
	for id := range rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	ruleList := make([]sarifRule, 0, len(ids))
	for _, id := range ids {
		ruleList = append(ruleList, rules[id])
	}
	if results == nil {
		results = []sarifResult{}
	}
	log := sarifLog{
		Version: "2.1.0",
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Runs: []sarifRun{{
			Tool:    sarifTool{Driver: sarifDriver{Name: "DriftGuard", InformationURI: "https://github.com/dikshant-devops/DriftGaurd", Rules: ruleList}},
			Results: results,
		}},
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(log)
}

func sarifLevel(s Severity) string {
	switch s {
	case Error:
		return "error"
	case Warning:
		return "warning"
	default:
		return "note"
	}
}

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
	Classname string        `xml:"classname,attr"`
	Failure   *junitFailure `xml:"failure,omitempty"`
}
type junitFailure struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

func renderJUnit(w io.Writer, r Report) error {
	s := junitSuite{Name: "driftguard-lint"}
	for _, f := range r.Findings {
		c := junitCase{Name: f.Rule + " " + where(f), Classname: f.Unit}
		if f.Severity == Error {
			c.Failure = &junitFailure{Message: f.Message, Text: f.Fix}
			s.Failures++
		}
		s.Cases = append(s.Cases, c)
		s.Tests++
	}
	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(junitSuites{Suites: []junitSuite{s}}); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}
