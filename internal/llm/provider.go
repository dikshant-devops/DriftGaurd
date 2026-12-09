// Package llm provides an advisory, opt-in LLM abstraction over Anthropic,
// OpenAI, and local Ollama. It is strictly advisory: DriftGuard never applies
// an LLM-produced change automatically. Suggestions are surfaced to the user.
//
// API keys are read from the environment at call time and are never persisted.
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
	System string
	Prompt string
}

// Provider is one LLM backend.
type Provider interface {
	Name() string
	Suggest(ctx context.Context, req Request) (Suggestion, error)
}

// KeyStatus reports, without revealing values, which provider keys are present.
type KeyStatus struct {
	Anthropic bool
	OpenAI    bool
}

// DetectKeys inspects the environment for provider API keys.
func DetectKeys() KeyStatus {
	return KeyStatus{
		Anthropic: os.Getenv("ANTHROPIC_API_KEY") != "",
		OpenAI:    os.Getenv("OPENAI_API_KEY") != "",
	}
}

// NewProvider builds a provider from config. Keys come from the environment.
// In offline mode (DRIFTGUARD_OFFLINE set) it refuses to build any client so
// no LLM network call can happen during builds or tests.
func NewProvider(conf config.LLMConf) (Provider, error) {
	if os.Getenv("DRIFTGUARD_OFFLINE") != "" {
		return nil, fmt.Errorf("DRIFTGUARD_OFFLINE is set: refusing to construct an LLM provider")
	}
	switch strings.ToLower(conf.Provider) {
	case "anthropic":
		key := os.Getenv("ANTHROPIC_API_KEY")
		if key == "" {
			return nil, fmt.Errorf("ANTHROPIC_API_KEY not set")
		}
		return newAnthropic(key, conf.Model, conf.BaseURL), nil
	case "openai":
		key := os.Getenv("OPENAI_API_KEY")
		if key == "" {
			return nil, fmt.Errorf("OPENAI_API_KEY not set")
		}
		return newOpenAI(key, conf.Model, conf.BaseURL), nil
	case "ollama":
		return newOllama(conf.Model, conf.BaseURL), nil
	case "":
		return nil, fmt.Errorf("no LLM provider configured (set llm.provider)")
	default:
		return nil, fmt.Errorf("unknown LLM provider %q", conf.Provider)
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
