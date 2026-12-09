package resolve

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"driftguard/internal/backup"
	"driftguard/internal/drift"
)

// resolvePulumi accepts drift into a Pulumi program. Pulumi is not HCL, so
// there is no formatting-preserving AST editor; instead we attempt a VERY
// conservative, best-effort literal edit and fall back to a suggestion whenever
// anything is ambiguous. The bar to auto-edit is high on purpose: only a
// non-sensitive, non-computed scalar whose old value appears as a single
// unambiguous literal on a line mentioning the property is rewritten. Anything
// else — expressions, config/stack references, repeated literals, non-scalars —
// becomes a suggestion, never a silent rewrite of program logic.
func resolvePulumi(unitDir string, findings []drift.Finding, bk *backup.Set) []Resolution {
	out := make([]Resolution, 0, len(findings))
	for _, f := range findings {
		switch f.Kind {
		case drift.KindUpdate:
			out = append(out, codifyPulumiUpdate(unitDir, f, bk))
		case drift.KindReplace, drift.KindDeletedInCloud:
			out = append(out, needsHuman(f, "Pulumi resource; high-risk change (replace/deleted out-of-band). Review before applying"))
		case drift.KindDelete:
			out = append(out, suggest(f, "Pulumi plan would delete this resource; if intended, remove it from the program and re-run"))
		case drift.KindCreate:
			out = append(out, suggest(f, "Pulumi plan would create this resource; if it already exists, import it with 'pulumi import'"))
		default:
			out = append(out, Resolution{Finding: f, Action: ActionSkipped, Reason: "no action for " + string(f.Kind)})
		}
	}
	return out
}

func codifyPulumiUpdate(unitDir string, f drift.Finding, bk *backup.Set) Resolution {
	attrs := driftedAttrs(f)
	if len(attrs) == 0 {
		return Resolution{Finding: f, Action: ActionSkipped, Reason: "no attribute-level diff"}
	}
	files, err := pulumiProgramFiles(unitDir)
	if err != nil || len(files) == 0 {
		return suggest(f, "could not find Pulumi program source to edit in "+unitDir)
	}

	var applied, pending []string
	for _, a := range attrs {
		switch {
		case f.SensitiveKey(a):
			pending = append(pending, a+" (sensitive)")
			continue
		case f.Unknown[a]:
			pending = append(pending, a+" (computed/unknown)")
			continue
		}
		// The program literal holds the desired value; replace it with the live one.
		desired, okD := scalarLiteral(f.Desired()[a])
		live, okL := scalarLiteral(f.Live()[a])
		if !okD || !okL {
			pending = append(pending, a+" (not a simple scalar)")
			continue
		}
		file, err := replaceSingleLiteral(files, a, desired, live, bk)
		if err != nil {
			pending = append(pending, a+" ("+err.Error()+")")
			continue
		}
		applied = append(applied, a+" in "+relTo(unitDir, file))
	}

	switch {
	case len(applied) > 0 && len(pending) == 0:
		return Resolution{Finding: f, Action: ActionCodified, Files: appliedFiles(unitDir, applied),
			Reason: "set " + strings.Join(applied, ", ") + " to observed value(s)"}
	case len(applied) > 0:
		return Resolution{Finding: f, Action: ActionCodified, Files: appliedFiles(unitDir, applied),
			Reason: "set " + strings.Join(applied, ", "),
			Patch:  "manual review needed for: " + strings.Join(pending, "; ")}
	default:
		return suggest(f, "attributes require manual codification in the Pulumi program: "+strings.Join(pending, "; "))
	}
}

// scalarLiteral renders a scalar drift value as the text a program literal would
// contain. Non-scalars (maps, slices, nil) are rejected.
func scalarLiteral(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		if t == "" {
			return "", false
		}
		return t, true
	case bool:
		return strconv.FormatBool(t), true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case int:
		return strconv.Itoa(t), true
	case int64:
		return strconv.FormatInt(t, 10), true
	default:
		return "", false
	}
}

// replaceSingleLiteral rewrites the single, unambiguous occurrence of `before`
// on a line that also mentions property `attr`, across the program files. If
// zero or more than one such occurrence exists it refuses (returns an error),
// so program logic is never rewritten on a guess.
func replaceSingleLiteral(files []string, attr, before, after string, bk *backup.Set) (string, error) {
	type hit struct {
		file    string
		lineIdx int
	}
	var hits []hit
	contents := map[string][]string{}

	for _, file := range files {
		lines, err := readLines(file)
		if err != nil {
			continue
		}
		contents[file] = lines
		for i, line := range lines {
			if strings.Contains(line, attr) && strings.Contains(line, before) {
				hits = append(hits, hit{file: file, lineIdx: i})
			}
		}
	}

	switch len(hits) {
	case 0:
		return "", fmt.Errorf("no unambiguous literal found")
	case 1:
		// proceed
	default:
		return "", fmt.Errorf("ambiguous: %d candidate lines", len(hits))
	}

	h := hits[0]
	lines := contents[h.file]
	// Replace only the first occurrence of `before` on the matched line.
	lines[h.lineIdx] = strings.Replace(lines[h.lineIdx], before, after, 1)
	if bk != nil {
		if err := bk.Save(h.file); err != nil {
			return "", fmt.Errorf("backing up %s: %w", h.file, err)
		}
	}
	if err := writeLines(h.file, lines); err != nil {
		return "", err
	}
	return h.file, nil
}

// pulumiProgramFiles returns the program source files under unitDir that are
// candidates for a literal edit, skipping dependency/build directories.
func pulumiProgramFiles(unitDir string) ([]string, error) {
	skipDir := map[string]bool{
		"node_modules": true, ".git": true, "bin": true, "obj": true,
		"vendor": true, "__pycache__": true, ".pulumi": true, "venv": true, ".venv": true,
	}
	exts := map[string]bool{
		".ts": true, ".js": true, ".py": true, ".go": true, ".cs": true, ".fs": true,
		".yaml": true, ".yml": true,
	}
	var out []string
	err := filepath.WalkDir(unitDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != unitDir && skipDir[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		// Skip Pulumi's own project/stack config files (not program logic).
		if name == "Pulumi.yaml" || name == "Pulumi.yml" || strings.HasPrefix(name, "Pulumi.") {
			return nil
		}
		if exts[strings.ToLower(filepath.Ext(name))] {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}

func readLines(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return strings.Split(string(data), "\n"), nil
}

func writeLines(path string, lines []string) error {
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
}

func appliedFiles(unitDir string, applied []string) []string {
	seen := map[string]bool{}
	var files []string
	for _, a := range applied {
		if i := strings.LastIndex(a, " in "); i >= 0 {
			f := a[i+4:]
			if !seen[f] {
				seen[f] = true
				files = append(files, f)
			}
		}
	}
	return files
}
