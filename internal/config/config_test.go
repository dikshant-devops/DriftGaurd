package config

import (
	"os"
	"path/filepath"
	"testing"
)

// isolateHome points HomeConfigPath at a temp dir via XDG_CONFIG_HOME.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	return home
}

func writeJSON(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDefaultsWhenNoFiles(t *testing.T) {
	isolateHome(t)
	dir := t.TempDir()

	c, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Path != "." {
		t.Errorf("default Path = %q, want %q", c.Path, ".")
	}
	if len(c.ExcludeDirs) == 0 {
		t.Errorf("expected default ExcludeDirs, got none")
	}
}

func TestPrecedenceProjectOverridesHome(t *testing.T) {
	home := isolateHome(t)
	dir := t.TempDir()

	writeJSON(t, filepath.Join(home, "driftguard", "config.json"),
		`{"tool":"terraform","llm":{"provider":"openai"}}`)
	writeJSON(t, ProjectConfigPath(dir),
		`{"tool":"terragrunt"}`)

	c, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Tool != "terragrunt" {
		t.Errorf("Tool = %q, want terragrunt (project should override home)", c.Tool)
	}
	if c.LLM.Provider != "openai" {
		t.Errorf("LLM.Provider = %q, want openai (inherited from home)", c.LLM.Provider)
	}
}

func TestEnvOverridesFiles(t *testing.T) {
	isolateHome(t)
	dir := t.TempDir()
	writeJSON(t, ProjectConfigPath(dir), `{"tool":"terraform"}`)

	t.Setenv("DRIFTGUARD_TOOL", "terragrunt")
	t.Setenv("DRIFTGUARD_LLM_PROVIDER", "ollama")

	c, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Tool != "terragrunt" {
		t.Errorf("Tool = %q, want terragrunt (env should win)", c.Tool)
	}
	if c.LLM.Provider != "ollama" {
		t.Errorf("LLM.Provider = %q, want ollama", c.LLM.Provider)
	}
}

func TestLoadMalformedIsError(t *testing.T) {
	isolateHome(t)
	dir := t.TempDir()
	writeJSON(t, ProjectConfigPath(dir), `{not valid json`)

	if _, err := Load(dir); err == nil {
		t.Fatal("expected error for malformed config, got nil")
	}
}

func TestLoadUnknownFieldIsError(t *testing.T) {
	isolateHome(t)
	dir := t.TempDir()
	writeJSON(t, ProjectConfigPath(dir), `{"bogus_key":true}`)

	if _, err := Load(dir); err == nil {
		t.Fatal("expected error for unknown field, got nil")
	}
}

func TestSaveWrites0600(t *testing.T) {
	dir := t.TempDir()
	path := ProjectConfigPath(dir)

	if err := Save(path, Config{Tool: "terraform"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("perm = %o, want 600", perm)
	}

	// Round-trip.
	got, ok, err := loadFile(path)
	if err != nil || !ok {
		t.Fatalf("reload: ok=%v err=%v", ok, err)
	}
	if got.Tool != "terraform" {
		t.Errorf("round-trip Tool = %q", got.Tool)
	}
}

func TestSet(t *testing.T) {
	var c Config
	cases := map[string]struct {
		key, val string
		check    func(Config) bool
	}{
		"tool":         {"tool", "terragrunt", func(c Config) bool { return c.Tool == "terragrunt" }},
		"llm.provider": {"llm.provider", "anthropic", func(c Config) bool { return c.LLM.Provider == "anthropic" }},
		"exclude_dirs": {"exclude_dirs", "a, b ,c", func(c Config) bool { return len(c.ExcludeDirs) == 3 }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := c.Set(tc.key, tc.val); err != nil {
				t.Fatalf("Set: %v", err)
			}
			if !tc.check(c) {
				t.Errorf("Set(%q,%q) did not apply", tc.key, tc.val)
			}
		})
	}
	if err := c.Set("nope", "x"); err == nil {
		t.Error("expected error for unknown key")
	}
}

func TestSetLLMProviderValidation(t *testing.T) {
	var c Config
	for _, p := range []string{"anthropic", "openai", "ollama"} {
		if err := c.Set("llm.provider", p); err != nil {
			t.Errorf("provider %q should be accepted: %v", p, err)
		}
	}
	prev := c.LLM.Provider
	if err := c.Set("llm.provider", "anthropi"); err == nil {
		t.Error("expected error for misspelled provider")
	}
	if c.LLM.Provider != prev {
		t.Errorf("rejected provider must not mutate config; got %q", c.LLM.Provider)
	}
}
