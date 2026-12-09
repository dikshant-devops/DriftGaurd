package llm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Kinds of provider DriftGuard can talk to.
const (
	KindAnthropic        = "anthropic"
	KindOpenAI           = "openai"
	KindGemini           = "gemini"            // Gemini's OpenAI-compatible endpoint
	KindOpenAICompatible = "openai-compatible" // any OpenAI-compatible server (OpenRouter, Groq, vLLM, LiteLLM, Azure, ...)
	KindOllama           = "ollama"
)

// Kinds lists supported provider kinds.
var Kinds = []string{KindAnthropic, KindOpenAI, KindGemini, KindOpenAICompatible, KindOllama}

// envKey is the environment variable that overrides a kind's stored key.
var envKey = map[string]string{
	KindAnthropic:        "ANTHROPIC_API_KEY",
	KindOpenAI:           "OPENAI_API_KEY",
	KindGemini:           "GEMINI_API_KEY",
	KindOpenAICompatible: "DRIFTGUARD_LLM_API_KEY",
}

// defaultModel per kind (used when the profile/config names none).
var defaultModel = map[string]string{
	KindAnthropic: "claude-opus-5-5",
	KindOpenAI:    "gpt-4o",
	KindOllama:    "llama3.1",
}

// defaultBaseURL per kind.
var defaultBaseURL = map[string]string{
	KindGemini: "https://generativelanguage.googleapis.com/v1beta/openai/",
}

// KeyProfile is one stored model provider. The API key lives ONLY in the
// user-level credentials file (0600), never in project config or the repo.
type KeyProfile struct {
	Kind    string `json:"kind"`
	Model   string `json:"model,omitempty"`
	BaseURL string `json:"base_url,omitempty"`
	APIKey  string `json:"api_key,omitempty"`
}

// KeyStore is ~/.config/driftguard/credentials.json.
type KeyStore struct {
	Active   string                `json:"active,omitempty"`
	Profiles map[string]KeyProfile `json:"profiles"`
}

// CredentialsPath returns the user-level credentials file (XDG aware).
func CredentialsPath() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "driftguard", "credentials.json"), nil
}

// LoadKeys reads the credentials file. A missing file is an empty store; a file
// readable by group/others is refused.
func LoadKeys() (*KeyStore, error) {
	p, err := CredentialsPath()
	if err != nil {
		return nil, err
	}
	ks := &KeyStore{Profiles: map[string]KeyProfile{}}
	info, err := os.Stat(p)
	if os.IsNotExist(err) {
		return ks, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s has permissions %o; it holds API keys — run: chmod 600 %s", p, info.Mode().Perm(), p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, ks); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", p, err)
	}
	if ks.Profiles == nil {
		ks.Profiles = map[string]KeyProfile{}
	}
	return ks, nil
}

// Save writes the store with 0600 permissions.
func (ks *KeyStore) Save() error {
	p, err := CredentialsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(ks, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(p, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Chmod(p, 0o600)
}

// Names returns profile names, sorted.
func (ks *KeyStore) Names() []string {
	out := make([]string, 0, len(ks.Profiles))
	for n := range ks.Profiles {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

var reProfileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// ValidateProfile checks a profile before it is stored.
func ValidateProfile(name string, p KeyProfile) error {
	if !reProfileName.MatchString(name) {
		return fmt.Errorf("invalid profile name %q", name)
	}
	known := false
	for _, k := range Kinds {
		if p.Kind == k {
			known = true
		}
	}
	if !known {
		return fmt.Errorf("unknown provider kind %q (want %s)", p.Kind, strings.Join(Kinds, "|"))
	}
	switch p.Kind {
	case KindOpenAICompatible:
		if p.BaseURL == "" || p.Model == "" {
			return fmt.Errorf("openai-compatible needs --base-url and --model")
		}
	case KindGemini:
		if p.Model == "" {
			return fmt.Errorf("gemini needs --model (e.g. the Gemini model ID you use)")
		}
	}
	if p.BaseURL != "" && !strings.HasPrefix(p.BaseURL, "https://") && !isLocalURL(p.BaseURL) {
		return fmt.Errorf("base URL %q must be https (plain http is allowed only for localhost)", p.BaseURL)
	}
	if strings.ContainsAny(p.APIKey, " \t\r\n") {
		return fmt.Errorf("API key contains whitespace; paste only the key")
	}
	return nil
}

func isLocalURL(u string) bool {
	for _, p := range []string{"http://localhost", "http://127.0.0.1", "http://[::1]"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// MaskKey renders a key for display: first 4 and last 4 chars only.
func MaskKey(k string) string {
	if len(k) <= 10 {
		return strings.Repeat("•", len(k))
	}
	return k[:4] + "…" + k[len(k)-4:]
}

// resolved is a fully resolved provider selection.
type resolved struct {
	Kind, Model, BaseURL, Key, Source string
}

// resolve turns (config provider/model/base_url) into a concrete provider:
// conf.Provider may be a kind or a stored profile name; empty means the active
// stored profile. Env keys always override stored keys.
func resolve(provider, model, baseURL string) (resolved, error) {
	ks, err := LoadKeys()
	if err != nil {
		return resolved{}, err
	}
	r := resolved{}
	switch {
	case provider == "":
		p, ok := ks.Profiles[ks.Active]
		if !ok {
			return r, fmt.Errorf("no LLM provider configured: run 'driftguard models add <provider>' (or set llm.provider)")
		}
		r = resolved{Kind: p.Kind, Model: p.Model, BaseURL: p.BaseURL, Key: p.APIKey, Source: "profile " + ks.Active}
	case ks.Profiles[provider].Kind != "":
		p := ks.Profiles[provider]
		r = resolved{Kind: p.Kind, Model: p.Model, BaseURL: p.BaseURL, Key: p.APIKey, Source: "profile " + provider}
	default:
		r = resolved{Kind: strings.ToLower(provider), Source: "config"}
		// A stored profile of the same kind supplies the key if env doesn't.
		for _, n := range ks.Names() {
			if p := ks.Profiles[n]; p.Kind == r.Kind && p.APIKey != "" {
				r.Key, r.Source = p.APIKey, "profile "+n
				if r.Model == "" {
					r.Model = p.Model
				}
				if r.BaseURL == "" {
					r.BaseURL = p.BaseURL
				}
				break
			}
		}
	}
	if model != "" {
		r.Model = model
	}
	if baseURL != "" {
		r.BaseURL = baseURL
	}
	if ev := envKey[r.Kind]; ev != "" && os.Getenv(ev) != "" {
		r.Key, r.Source = os.Getenv(ev), "env "+ev
	}
	if r.Model == "" {
		r.Model = defaultModel[r.Kind]
	}
	if r.BaseURL == "" {
		r.BaseURL = defaultBaseURL[r.Kind]
	}
	return r, nil
}
