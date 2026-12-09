// Package diffutil produces a compact, dependency-free unified diff. It is
// intended for the small, localized edits DriftGuard makes when codifying drift
// (an attribute value change is typically one line), so it uses a simple
// common-prefix/common-suffix algorithm rather than a full Myers diff: the
// single changed region between the shared prefix and suffix is shown with a few
// lines of context. Stdlib only, per the project's dependency governance.
package diffutil

import (
	"bytes"
	"fmt"
	"strings"
)

const contextLines = 3

// Unified returns a unified diff transforming a into b, labeled with oldName and
// newName. It returns "" when a and b are identical.
func Unified(oldName, newName string, a, b []byte) string {
	if bytes.Equal(a, b) {
		return ""
	}
	al := splitLines(a)
	bl := splitLines(b)

	// Longest common prefix (in whole lines).
	p := 0
	for p < len(al) && p < len(bl) && al[p] == bl[p] {
		p++
	}
	// Longest common suffix that does not overlap the prefix.
	s := 0
	for s < len(al)-p && s < len(bl)-p && al[len(al)-1-s] == bl[len(bl)-1-s] {
		s++
	}

	aEnd := len(al) - s // end of the changed region on the a side (exclusive)
	bEnd := len(bl) - s // end of the changed region on the b side (exclusive)

	ctxStart := p - contextLines
	if ctxStart < 0 {
		ctxStart = 0
	}
	aCtxEnd := aEnd + contextLines
	if aCtxEnd > len(al) {
		aCtxEnd = len(al)
	}
	trailing := aCtxEnd - aEnd // shared trailing-context line count

	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", oldName, newName)
	// Line numbers are 1-based; context lines count toward both sides.
	aCount := (p - ctxStart) + (aEnd - p) + trailing
	bCount := (p - ctxStart) + (bEnd - p) + trailing
	fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", ctxStart+1, aCount, ctxStart+1, bCount)

	for i := ctxStart; i < p; i++ { // leading context
		fmt.Fprintf(&out, " %s\n", al[i])
	}
	for i := p; i < aEnd; i++ { // deletions
		fmt.Fprintf(&out, "-%s\n", al[i])
	}
	for i := p; i < bEnd; i++ { // insertions
		fmt.Fprintf(&out, "+%s\n", bl[i])
	}
	for i := aEnd; i < aCtxEnd; i++ { // trailing context (shared)
		fmt.Fprintf(&out, " %s\n", al[i])
	}
	return out.String()
}

func splitLines(b []byte) []string {
	s := string(b)
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}
