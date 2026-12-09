package llm

import (
	"os"
	"strings"
	"testing"

	"driftguard/internal/config"
)

func TestKeyStoreSaveLoadAndPermissions(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ks, err := LoadKeys()
	if err != nil || len(ks.Profiles) != 0 {
		t.Fatalf("empty store: %v %v", ks, err)
	}
	ks.Profiles["claude"] = KeyProfile{Kind: KindAnthropic, APIKey: "sk-ant-test-0123456789"}
	ks.Active = "claude"
	if err := ks.Save(); err != nil {
		t.Fatal(err)
	}
	p, _ := CredentialsPath()
	info, _ := os.Stat(p)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials mode = %o, want 600", info.Mode().Perm())
	}
	if !strings.HasSuffix(p, "/driftguard/credentials.json") || strings.Contains(p, ".driftguard") {
		t.Fatalf("credentials must live in the user config dir, never the project: %s", p)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKeys(); err == nil {
		t.Fatal("a group/world-readable credentials file must be refused")
	}
}

func TestResolvePrecedenceAndDefaults(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ks := &KeyStore{Active: "gem", Profiles: map[string]KeyProfile{
		"gem":    {Kind: KindGemini, Model: "gemini-x", APIKey: "AIzaStored"},
		"claude": {Kind: KindAnthropic, APIKey: "sk-ant-stored"},
	}}
	if err := ks.Save(); err != nil {
		t.Fatal(err)
	}
	r, err := resolve("", "", "")
	if err != nil || r.Kind != KindGemini || r.Key != "AIzaStored" || !strings.Contains(r.BaseURL, "generativelanguage.googleapis.com") {
		t.Fatalf("active profile: %+v %v", r, err)
	}
	r, _ = resolve("anthropic", "", "")
	if r.Key != "sk-ant-stored" || r.Model != "claude-opus-5-5" {
		t.Fatalf("kind resolves stored key + default model: %+v", r)
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-env")
	r, _ = resolve("claude", "", "")
	if r.Key != "sk-ant-env" || r.Source != "env ANTHROPIC_API_KEY" {
		t.Fatalf("env must override stored keys: %+v", r)
	}
}

func TestValidateProfile(t *testing.T) {
	bad := map[string]KeyProfile{
		"x":     {Kind: "bard"},
		"y":     {Kind: KindOpenAICompatible, Model: "m"},
		"z":     {Kind: KindGemini},
		"w":     {Kind: KindOpenAI, BaseURL: "http://evil.example.com/v1"},
		"bad/n": {Kind: KindOpenAI},
		"k":     {Kind: KindOpenAI, APIKey: "sk 123"},
	}
	for n, p := range bad {
		if err := ValidateProfile(n, p); err == nil {
			t.Errorf("ValidateProfile(%q, %+v) accepted", n, p)
		}
	}
	if err := ValidateProfile("local", KeyProfile{Kind: KindOpenAICompatible, Model: "m", BaseURL: "http://localhost:8000/v1"}); err != nil {
		t.Errorf("localhost http should be allowed: %v", err)
	}
	if got := MaskKey("sk-ant-api03-abcdefghijklmnop"); strings.Contains(got, "abcdefgh") || !strings.HasPrefix(got, "sk-a") {
		t.Errorf("MaskKey leaked: %q", got)
	}
}

func TestNewProviderRefusesOffline(t *testing.T) {
	if _, err := NewProvider(config.LLMConf{Provider: "anthropic"}); err == nil {
		t.Fatal("NewProvider must refuse under DRIFTGUARD_OFFLINE")
	}
}
