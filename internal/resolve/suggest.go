package resolve

import (
	"fmt"
	"sort"
	"strings"

	"driftguard/internal/drift"
)

// buildPatch renders a human-readable description of a drift finding for cases
// DriftGuard will not auto-edit. It is intentionally NOT a machine-applied
// change — the user (or the LLM, advisorily) decides what to do.
func buildPatch(f drift.Finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "resource %s (%s)\n", f.Address, f.Kind)
	switch f.Kind {
	case drift.KindReplace:
		fmt.Fprintf(&b, "  would be REPLACED (destroy+recreate). Replace paths: %s\n", strings.Join(f.Replace, ", "))
	case drift.KindDeletedInCloud:
		b.WriteString("  no longer exists in the cloud (deleted out-of-band).\n")
	}
	desired, live := f.Desired(), f.Live()
	keys := map[string]any{}
	for k := range desired {
		keys[k] = nil
	}
	for k := range live {
		keys[k] = nil
	}
	for _, k := range sortedKeys(keys) {
		if f.SensitiveKey(k) {
			if !equal(desired[k], live[k]) {
				fmt.Fprintf(&b, "  - %s: (sensitive) differs from live\n", k)
			}
			continue
		}
		if f.Unknown[k] {
			fmt.Fprintf(&b, "  - %s: (computed/unknown)\n", k)
			continue
		}
		if !equal(desired[k], live[k]) {
			fmt.Fprintf(&b, "  - %s: code %v -> live %v\n", k, desired[k], live[k])
		}
	}
	return b.String()
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func equal(a, b any) bool {
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}
