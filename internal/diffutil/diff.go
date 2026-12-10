// Package diffutil produces a compact, dependency-free unified diff for the
// localized edits DriftGuard makes when codifying drift. It computes a
// line-level longest-common-subsequence diff and emits separate hunks with a
// few lines of context, so several small edits in one file show as several
// small hunks (not one block spanning everything between them). Very large
// inputs fall back to a single prefix/suffix hunk to bound memory. Stdlib
// only, per the project's dependency governance.
package diffutil

import (
	"bytes"
	"fmt"
	"strings"
)

const contextLines = 3

// maxCells bounds the LCS table (lines(a) * lines(b)).
const maxCells = 4_000_000

type opKind byte

const (
	opEq  opKind = ' '
	opDel opKind = '-'
	opIns opKind = '+'
)

type op struct {
	kind opKind
	a, b int // line indexes in a / b (valid for eq+del / eq+ins)
}

// Unified returns a unified diff transforming a into b, labeled with oldName and
// newName. It returns "" when a and b are identical.
func Unified(oldName, newName string, a, b []byte) string {
	if bytes.Equal(a, b) {
		return ""
	}
	al, bl := splitLines(a), splitLines(b)
	var ops []op
	if len(al)*len(bl) <= maxCells {
		ops = lcsOps(al, bl)
	} else {
		ops = prefixSuffixOps(al, bl)
	}

	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", oldName, newName)
	for _, h := range hunks(ops) {
		aStart, bStart, aCount, bCount := -1, -1, 0, 0
		for _, o := range ops[h[0]:h[1]] {
			if o.kind != opIns {
				if aStart < 0 {
					aStart = o.a
				}
				aCount++
			}
			if o.kind != opDel {
				if bStart < 0 {
					bStart = o.b
				}
				bCount++
			}
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", hunkStart(aStart, ops, h, true), aCount, hunkStart(bStart, ops, h, false), bCount)
		for _, o := range ops[h[0]:h[1]] {
			switch o.kind {
			case opEq:
				fmt.Fprintf(&out, " %s\n", al[o.a])
			case opDel:
				fmt.Fprintf(&out, "-%s\n", al[o.a])
			case opIns:
				fmt.Fprintf(&out, "+%s\n", bl[o.b])
			}
		}
	}
	return out.String()
}

// hunkStart returns the 1-based start line; for an empty side it is the line
// before the position (unified-diff convention).
func hunkStart(start int, ops []op, h [2]int, aSide bool) int {
	if start >= 0 {
		return start + 1
	}
	// Side has no lines in this hunk: find the preceding line number.
	for i := h[0] - 1; i >= 0; i-- {
		if aSide && ops[i].kind != opIns {
			return ops[i].a + 1
		}
		if !aSide && ops[i].kind != opDel {
			return ops[i].b + 1
		}
	}
	return 0
}

// hunks groups changed ops with surrounding context into [start,end) ranges.
func hunks(ops []op) [][2]int {
	var out [][2]int
	for i := 0; i < len(ops); i++ {
		if ops[i].kind == opEq {
			continue
		}
		start := i - contextLines
		if start < 0 {
			start = 0
		}
		end := i
		for end < len(ops) {
			// Extend through changes and short equal runs between changes.
			if ops[end].kind != opEq {
				end++
				continue
			}
			run := end
			for run < len(ops) && ops[run].kind == opEq {
				run++
			}
			if run < len(ops) && run-end <= 2*contextLines {
				end = run
				continue
			}
			end += contextLines
			if end > run {
				end = run
			}
			break
		}
		if end > len(ops) {
			end = len(ops)
		}
		if len(out) > 0 && start <= out[len(out)-1][1] {
			out[len(out)-1][1] = end
		} else {
			out = append(out, [2]int{start, end})
		}
		i = end - 1
	}
	return out
}

func lcsOps(a, b []string) []op {
	n, m := len(a), len(b)
	// dp[i][j] = LCS length of a[i:], b[j:]
	dp := make([][]int32, n+1)
	for i := range dp {
		dp[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var ops []op
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, op{opEq, i, j})
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			ops = append(ops, op{opDel, i, -1})
			i++
		default:
			ops = append(ops, op{opIns, -1, j})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, op{opDel, i, -1})
	}
	for ; j < m; j++ {
		ops = append(ops, op{opIns, -1, j})
	}
	return ops
}

// prefixSuffixOps is the bounded-memory fallback: one changed region.
func prefixSuffixOps(a, b []string) []op {
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	var ops []op
	for i := 0; i < p; i++ {
		ops = append(ops, op{opEq, i, i})
	}
	for i := p; i < len(a)-s; i++ {
		ops = append(ops, op{opDel, i, -1})
	}
	for j := p; j < len(b)-s; j++ {
		ops = append(ops, op{opIns, -1, j})
	}
	for k := 0; k < s; k++ {
		ops = append(ops, op{opEq, len(a) - s + k, len(b) - s + k})
	}
	return ops
}

func splitLines(b []byte) []string {
	s := string(b)
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}
