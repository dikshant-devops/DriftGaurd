// Package config loads and persists DriftGuard configuration using only the
// standard library (encoding/json). Precedence, lowest to highest:
//
//	defaults  <  ~/.config/driftguard/config.json  <  <project>/.driftguard/config.json  <  env (DRIFTGUARD_*)
//
// Command-line flags are applied by the caller on top of the loaded config.
//
// Secrets (API keys) are never stored here — they are read from the
// environment at call time (see package llm).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"driftguard/internal/detect"
)

// LLMConf selects the advisory LLM provider. It intentionally contains no API
// key; keys come from the environment.
type LLMConf struct {
	Provider string `json:"provider,omitempty"` // anthropic | openai | ollama
	Model    string `json:"model,omitempty"`
	BaseURL  string `json:"base_url,omitempty"`
}

// NotifyConf enables notification sinks. It holds NO secrets: webhook URLs and
// HMAC keys come from the environment (DRIFTGUARD_SLACK_WEBHOOK_URL,
// DRIFTGUARD_WEBHOOK_URL, DRIFTGUARD_WEBHOOK_SECRET) at send time.
type NotifyConf struct {
	Slack   bool `json:"slack,omitempty"`
	Webhook bool `json:"webhook,omitempty"`
	GitHub  bool `json:"github,omitempty"`
	Email   bool `json:"email,omitempty"`
}

// Config is the persisted DriftGuard configuration.
type Config struct {
	Tool        string     `json:"tool,omitempty"`  // terraform | terragrunt
	Cloud       string     `json:"cloud,omitempty"` // aws | gcp | azure | none (informational; set by build)
	Path        string     `json:"path,omitempty"`
	ExcludeDirs []string   `json:"exclude_dirs,omitempty"`
	LLM         LLMConf    `json:"llm,omitempty"`
	Notify      NotifyConf `json:"notify,omitempty"`
}

// Default returns the built-in defaults. ExcludeDirs reuses detect's canonical
// list rather than duplicating it.
func Default() Config {
	return Config{
		Path:        ".",
		ExcludeDirs: detect.DefaultExcludes(),
	}
}

// HomeConfigPath returns the per-user config path, honoring XDG_CONFIG_HOME.
func HomeConfigPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "" // no home; skip home-level config
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "driftguard", "config.json")
}

// ProjectConfigPath returns the project-level config path for dir.
func ProjectConfigPath(dir string) string {
	return filepath.Join(dir, ".driftguard", "config.json")
}

// Load merges defaults, the home config, the project config for dir, and
// environment overrides. Missing files are not errors; malformed files are.
func Load(dir string) (Config, error) {
	c := Default()

	if p := HomeConfigPath(); p != "" {
		hc, ok, err := loadFile(p)
		if err != nil {
			return c, fmt.Errorf("home config %s: %w", p, err)
		}
		if ok {
			merge(&c, hc)
		}
	}

	pp := ProjectConfigPath(dir)
	pc, ok, err := loadFile(pp)
	if err != nil {
		return c, fmt.Errorf("project config %s: %w", pp, err)
	}
	if ok {
		merge(&c, pc)
	}

	applyEnv(&c)
	return c, nil
}

// loadFile reads a config file. The bool reports whether the file existed.
func loadFile(path string) (Config, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, false, nil
		}
		return Config{}, false, err
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, true, fmt.Errorf("invalid JSON: %w", err)
	}
	return c, true, nil
}

// Save writes c to path as pretty JSON with 0600 permissions, creating the
// parent directory if needed.
func Save(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// Write with restrictive perms; explicitly Chmod in case the file already
	// existed with looser perms.
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// merge overlays non-zero fields of src onto dst.
func merge(dst *Config, src Config) {
	if src.Tool != "" {
		dst.Tool = src.Tool
	}
	if src.Cloud != "" {
		dst.Cloud = src.Cloud
	}
	if src.Path != "" {
		dst.Path = src.Path
	}
	if src.ExcludeDirs != nil {
		dst.ExcludeDirs = src.ExcludeDirs
	}
	if src.LLM.Provider != "" {
		dst.LLM.Provider = src.LLM.Provider
	}
	if src.LLM.Model != "" {
		dst.LLM.Model = src.LLM.Model
	}
	if src.LLM.BaseURL != "" {
		dst.LLM.BaseURL = src.LLM.BaseURL
	}
	if src.Notify.Slack {
		dst.Notify.Slack = true
	}
	if src.Notify.Webhook {
		dst.Notify.Webhook = true
	}
	if src.Notify.GitHub {
		dst.Notify.GitHub = true
	}
	if src.Notify.Email {
		dst.Notify.Email = true
	}
}

func applyEnv(c *Config) {
	if v := os.Getenv("DRIFTGUARD_TOOL"); v != "" {
		c.Tool = v
	}
	if v := os.Getenv("DRIFTGUARD_PATH"); v != "" {
		c.Path = v
	}
	if v := os.Getenv("DRIFTGUARD_EXCLUDE_DIRS"); v != "" {
		c.ExcludeDirs = splitComma(v)
	}
	if v := os.Getenv("DRIFTGUARD_LLM_PROVIDER"); v != "" {
		c.LLM.Provider = v
	}
	if v := os.Getenv("DRIFTGUARD_LLM_MODEL"); v != "" {
		c.LLM.Model = v
	}
	if v := os.Getenv("DRIFTGUARD_LLM_BASE_URL"); v != "" {
		c.LLM.BaseURL = v
	}
}

// Set assigns a dotted config key. Supported keys: tool, path, exclude_dirs
// (comma-separated), llm.provider, llm.model, llm.base_url.
func (c *Config) Set(key, value string) error {
	switch key {
	case "tool":
		c.Tool = value
	case "cloud":
		c.Cloud = value
	case "path":
		c.Path = value
	case "exclude_dirs":
		c.ExcludeDirs = splitComma(value)
	case "llm.provider":
		// A provider kind. Stored key profiles are selected with
		// 'driftguard models use NAME' (leave llm.provider empty to use it).
		switch value {
		case "anthropic", "openai", "gemini", "openai-compatible", "ollama", "":
			c.LLM.Provider = value
		default:
			return fmt.Errorf("invalid llm.provider %q (want anthropic|openai|gemini|openai-compatible|ollama; use 'driftguard models use NAME' for stored profiles)", value)
		}
	case "llm.model":
		c.LLM.Model = value
	case "llm.base_url":
		c.LLM.BaseURL = value
	case "notify.slack":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("notify.slack must be true/false: %w", err)
		}
		c.Notify.Slack = b
	case "notify.webhook":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("notify.webhook must be true/false: %w", err)
		}
		c.Notify.Webhook = b
	case "notify.github":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("notify.github must be true/false: %w", err)
		}
		c.Notify.GitHub = b
	case "notify.email":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("notify.email must be true/false: %w", err)
		}
		c.Notify.Email = b
	default:
		return fmt.Errorf("unknown config key %q", key)
	}
	return nil
}

func splitComma(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
