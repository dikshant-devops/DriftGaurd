// Package llm provides an opt-in LLM abstraction over Anthropic, OpenAI,
// Gemini (OpenAI-compatible endpoint), any OpenAI-compatible server, and local
// Ollama. Model output is never applied blindly: suggestions are advisory, and
// proposed file edits must pass the validation gate before they are kept.
//
// API keys come from the environment or the user-level credentials file
// (~/.config/driftguard/credentials.json, 0600) written by `models add`; they
// are never stored in project config or the repository.
package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"driftguard/internal/config"
)

// Suggestion is the structured reply we require from every provider.
type Suggestion struct {
	Diagnosis      string  `json:"diagnosis"`
	SuggestedPatch string  `json:"suggested_patch"`
	Confidence     float64 `json:"confidence"`
	NeedsHuman     bool    `json:"needs_human"`
}

// Request is a single prompt.
type Request struct {
	System    string
	Prompt    string
	MaxTokens int // output cap; 0 = DefaultMaxTokens
}

// DefaultMaxTokens is the output cap for non-streaming requests.
const DefaultMaxTokens = 16000

func (r Request) maxTokens() int {
	if r.MaxTokens > 0 {
		return r.MaxTokens
	}
	return DefaultMaxTokens
}

// Provider is one LLM backend.
type Provider interface {
	Name() string
	Suggest(ctx context.Context, req Request) (Suggestion, error)
}

// KeyStatus reports, without revealing values, which provider keys are present
// (in the environment or the credentials file).
type KeyStatus struct {
	Anthropic bool
	OpenAI    bool
	Gemini    bool
	Stored    []string // stored profile names
}

// DetectKeys inspects the environment and credentials file for provider keys.
func DetectKeys() KeyStatus {
	ks := KeyStatus{
		Anthropic: os.Getenv("ANTHROPIC_API_KEY") != "",
		OpenAI:    os.Getenv("OPENAI_API_KEY") != "",
		Gemini:    os.Getenv("GEMINI_API_KEY") != "",
	}
	if store, err := LoadKeys(); err == nil {
		ks.Stored = store.Names()
		for _, p := range store.Profiles {
			if p.APIKey == "" {
				continue
			}
			switch p.Kind {
			case KindAnthropic:
				ks.Anthropic = true
			case KindOpenAI:
				ks.OpenAI = true
			case KindGemini:
				ks.Gemini = true
			}
		}
	}
	return ks
}

// NewProvider builds a provider. conf.Provider may be a provider kind or a
// profile name from 'models add'; empty selects the active stored profile.
// In offline mode (DRIFTGUARD_OFFLINE set) it refuses to build any client so
// no LLM network call can happen during builds or tests.
func NewProvider(conf config.LLMConf) (Provider, error) {
	if os.Getenv("DRIFTGUARD_OFFLINE") != "" {
		return nil, fmt.Errorf("DRIFTGUARD_OFFLINE is set: refusing to construct an LLM provider")
	}
	r, err := resolve(conf.Provider, conf.Model, conf.BaseURL)
	if err != nil {
		return nil, err
	}
	return build(r)
}

func build(r resolved) (Provider, error) {
	switch r.Kind {
	case KindAnthropic:
		if r.Key == "" {
			return nil, fmt.Errorf("no Anthropic key: set ANTHROPIC_API_KEY or run 'driftguard models add anthropic'")
		}
		return newAnthropic(r.Key, r.Model, r.BaseURL), nil
	case KindOpenAI:
		if r.Key == "" {
			return nil, fmt.Errorf("no OpenAI key: set OPENAI_API_KEY or run 'driftguard models add openai'")
		}
		return newOpenAI(KindOpenAI, r.Key, r.Model, r.BaseURL), nil
	case KindGemini:
		if r.Key == "" {
			return nil, fmt.Errorf("no Gemini key: set GEMINI_API_KEY or run 'driftguard models add gemini --model M'")
		}
		return newOpenAI(KindGemini, r.Key, r.Model, r.BaseURL), nil
	case KindOpenAICompatible:
		if r.BaseURL == "" || r.Model == "" {
			return nil, fmt.Errorf("openai-compatible provider needs a base URL and model")
		}
		key := r.Key
		if key == "" {
			key = "unused" // many local servers accept any key
		}
		return newOpenAI(KindOpenAICompatible, key, r.Model, r.BaseURL), nil
	case KindOllama:
		return newOllama(r.Model, r.BaseURL), nil
	case "":
		return nil, fmt.Errorf("no LLM provider configured (run 'driftguard models add <provider>')")
	default:
		return nil, fmt.Errorf("unknown LLM provider %q (want %s or a stored profile name)", r.Kind, strings.Join(Kinds, "|"))
	}
}

// parseSuggestion extracts a Suggestion from model text, tolerating markdown
// code fences. If the text isn't valid JSON, it is returned as the diagnosis
// with NeedsHuman=true rather than failing.
func parseSuggestion(text string) Suggestion {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "```") {
		t = strings.TrimPrefix(t, "```json")
		t = strings.TrimPrefix(t, "```")
		if i := strings.LastIndex(t, "```"); i >= 0 {
			t = t[:i]
		}
		t = strings.TrimSpace(t)
	}
	var s Suggestion
	if err := json.Unmarshal([]byte(t), &s); err != nil || s.Diagnosis == "" {
		return Suggestion{Diagnosis: text, NeedsHuman: true}
	}
	return s
}
