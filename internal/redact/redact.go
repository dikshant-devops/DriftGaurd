// Package redact scrubs sensitive values before anything is sent to an LLM.
// LLM assistance is opt-in; when enabled, this package is the last line of
// defense against leaking secrets or Terraform-flagged sensitive attributes to
// a third-party provider.
package redact

import (
	"regexp"

	"driftguard/internal/drift"
)

const mask = "«redacted»"

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),                       // AWS access key id
	regexp.MustCompile(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----`), // PEM private keys
	regexp.MustCompile(`(?i)\b(secret|password|passwd|token|api[_-]?key|access[_-]?key)\b\s*[:=]\s*\S+`),
	regexp.MustCompile(`\b[A-Za-z0-9+/]{40,}={0,2}\b`),             // long base64-ish blobs
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`),           // GitHub tokens (classic, OAuth, user, server, refresh)
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),         // GitHub fine-grained tokens
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}\b`),             // GitLab personal access tokens
	regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{16,}\b`), // Anthropic / OpenAI API keys
	regexp.MustCompile(`\bASIA[0-9A-Z]{16}\b`),                     // AWS temporary access key id
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`),         // Slack tokens
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),                // Google API keys
	regexp.MustCompile(`https://hooks\.slack\.com/services/\S+`),   // Slack webhook URLs
}

// String masks anything in s that looks like a secret.
func String(s string) string {
	out := s
	for _, re := range secretPatterns {
		out = re.ReplaceAllString(out, mask)
	}
	return out
}

// Strings scrubs each element of ss for secret-shaped content.
func Strings(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = String(s)
	}
	return out
}

// Value recursively redacts string leaves in an arbitrary JSON-like value.
func Value(v any) any {
	switch t := v.(type) {
	case string:
		return String(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = Value(vv)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			out[i] = Value(vv)
		}
		return out
	default:
		return v
	}
}

// Finding returns a copy of f safe to send to an LLM: any value Terraform
// flagged sensitive — top-level OR nested, in the before OR after state — is
// fully masked, and all remaining string values are scrubbed for secret-shaped
// content. It honors both the raw before/after sensitivity trees (Terraform)
// and the top-level Sensitive map (non-HCL adapters), so nested and before-only
// secrets can no longer leak.
func Finding(f drift.Finding) drift.Finding {
	cp := f
	cp.Before = redactMap(f.Before, f.SensitiveBefore, f.Sensitive)
	cp.After = redactMap(f.After, f.SensitiveAfter, f.Sensitive)
	return cp
}

// redactMap masks a value map using a parallel sensitivity tree (a bool, or a
// nested map/list mirroring the value with true at sensitive leaves) plus a
// flat top-level key->bool map for adapters that only report top-level keys.
func redactMap(m map[string]any, tree any, topLevel map[string]bool) map[string]any {
	if m == nil {
		return nil
	}
	// A bare `true` tree means the entire object is sensitive.
	if b, ok := tree.(bool); ok && b {
		out := make(map[string]any, len(m))
		for k := range m {
			out[k] = mask
		}
		return out
	}
	treeMap, _ := tree.(map[string]any)
	out := make(map[string]any, len(m))
	for k, v := range m {
		if topLevel[k] {
			out[k] = mask
			continue
		}
		var sub any
		if treeMap != nil {
			sub = treeMap[k]
		}
		out[k] = redactSensitive(v, sub)
	}
	return out
}

// redactSensitive walks value alongside its sensitivity subtree: any subtree
// flagged sensitive (a bare true, or true at a nested leaf) is fully masked;
// remaining string leaves are secret-scrubbed.
func redactSensitive(value, sensitive any) any {
	if b, ok := sensitive.(bool); ok && b {
		return mask
	}
	switch v := value.(type) {
	case map[string]any:
		sensMap, _ := sensitive.(map[string]any)
		out := make(map[string]any, len(v))
		for k, vv := range v {
			var sub any
			if sensMap != nil {
				sub = sensMap[k]
			}
			out[k] = redactSensitive(vv, sub)
		}
		return out
	case []any:
		sensList, _ := sensitive.([]any)
		out := make([]any, len(v))
		for i, vv := range v {
			var sub any
			if sensList != nil && i < len(sensList) {
				sub = sensList[i]
			}
			out[i] = redactSensitive(vv, sub)
		}
		return out
	default:
		return Value(v)
	}
}

// Findings redacts a slice.
func Findings(fs []drift.Finding) []drift.Finding {
	out := make([]drift.Finding, len(fs))
	for i, f := range fs {
		out[i] = Finding(f)
	}
	return out
}
