package redact

import (
	"strings"
	"testing"

	"driftguard/internal/drift"
)

func TestStringMasksSecrets(t *testing.T) {
	cases := []string{
		"AKIAIOSFODNN7EXAMPLE",
		"password = hunter2supersecret",
		"ghp_abcdefghijklmnopqrstuvwxyz012345",
	}
	for _, in := range cases {
		if got := String(in); !strings.Contains(got, mask) {
			t.Errorf("String(%q) = %q, expected masking", in, got)
		}
	}
	if got := String("t3.large"); got != "t3.large" {
		t.Errorf("benign value altered: %q", got)
	}
}

func TestFindingMasksSensitiveAttrs(t *testing.T) {
	f := drift.Finding{
		Address:   "aws_db_instance.main",
		Before:    map[string]any{"password": "old-secret-value", "size": "small"},
		After:     map[string]any{"password": "new-secret-value", "size": "large"},
		Sensitive: map[string]bool{"password": true},
	}
	r := Finding(f)
	if r.After["password"] != mask {
		t.Errorf("sensitive attr not masked: %v", r.After["password"])
	}
	if r.After["size"] != "large" {
		t.Errorf("non-sensitive attr should be preserved: %v", r.After["size"])
	}
	// Original finding must be untouched (we operate on a copy).
	if f.After["password"] != "new-secret-value" {
		t.Errorf("original finding mutated")
	}
}

func TestFindingMasksNestedAndBeforeSensitive(t *testing.T) {
	// Terraform flags nested/before sensitivity via nested trees, NOT the flat
	// top-level map. This is the gap that previously leaked secrets.
	f := drift.Finding{
		Before: map[string]any{
			"tags":     map[string]any{"api_key": "BEFORE-NESTED-SECRET"},
			"password": "BEFORE-TOP-SECRET",
		},
		After: map[string]any{
			"tags":     map[string]any{"api_key": "AFTER-NESTED-SECRET"},
			"password": "AFTER-TOP-SECRET",
		},
		// Deliberately EMPTY top-level map — masking must come from the trees.
		Sensitive: map[string]bool{},
		SensitiveBefore: map[string]any{
			"tags":     map[string]any{"api_key": true},
			"password": true,
		},
		SensitiveAfter: map[string]any{
			"tags":     map[string]any{"api_key": true},
			"password": true,
		},
	}
	r := Finding(f)
	if got := r.After["tags"].(map[string]any)["api_key"]; got != mask {
		t.Errorf("nested after-sensitive not masked: %v", got)
	}
	if got := r.Before["tags"].(map[string]any)["api_key"]; got != mask {
		t.Errorf("nested before-sensitive not masked: %v", got)
	}
	if r.After["password"] != mask || r.Before["password"] != mask {
		t.Errorf("top-level before/after sensitive not masked: %v / %v", r.Before["password"], r.After["password"])
	}
}

func TestFindingWholeObjectSensitive(t *testing.T) {
	f := drift.Finding{
		After:          map[string]any{"a": "x", "b": "y"},
		SensitiveAfter: true, // whole object sensitive
	}
	r := Finding(f)
	if r.After["a"] != mask || r.After["b"] != mask {
		t.Errorf("whole-object sensitivity not fully masked: %v", r.After)
	}
}

func TestValueRecursive(t *testing.T) {
	in := map[string]any{
		"nested": map[string]any{"key": "AKIAIOSFODNN7EXAMPLE"},
		"list":   []any{"benign", "password = topsecretvalue"},
	}
	out := Value(in).(map[string]any)
	if out["nested"].(map[string]any)["key"] != mask {
		t.Error("nested secret not masked")
	}
	if out["list"].([]any)[1].(string) == "password = topsecretvalue" {
		t.Error("list secret not masked")
	}
}

func TestStringMasksProviderKeys(t *testing.T) {
	for _, secret := range []string{
		"sk-ant-api03-abcdefghijklmnopqrstuv", "sk-proj-abcdefghijklmnopqrstuv", "ASIAABCDEFGHIJKLMNOP",
		"xoxb-123456789012-abcdefghij", "glpat-abcdefghijklmnop1234", "github_pat_11ABCDEFG0123456789abcdef",
		"AIzaSyA1234567890abcdefghijklmnopqrstuv", "https://hooks.slack.com/services/T000/B000/XXXX",
	} {
		if got := String("value = \"" + secret + "\""); strings.Contains(got, secret) {
			t.Errorf("not redacted: %q -> %q", secret, got)
		}
	}
}
