package llm

import (
	"context"
	"fmt"
	"strings"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// anthropicProvider uses the official Anthropic Go SDK.
type anthropicProvider struct {
	client anthropic.Client
	model  string
}

func newAnthropic(key, model, baseURL string) *anthropicProvider {
	if model == "" {
		model = defaultModel[KindAnthropic]
	}
	opts := []option.RequestOption{option.WithAPIKey(key)}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return &anthropicProvider{client: anthropic.NewClient(opts...), model: model}
}

func (a *anthropicProvider) Name() string { return "anthropic" }

func (a *anthropicProvider) Suggest(ctx context.Context, req Request) (Suggestion, error) {
	text, err := a.complete(ctx, req)
	if err != nil {
		return Suggestion{}, err
	}
	return parseSuggestion(text), nil
}

// complete sends one request. The system prompt carries a cache breakpoint:
// DriftGuard's system prompts are fixed per task, so repeated calls in a run
// (one per finding/unit) reuse the cached prefix instead of paying for it again.
func (a *anthropicProvider) complete(ctx context.Context, req Request) (string, error) {
	msg, err := a.client.Messages.New(ctx, anthropic.MessageNewParams{
		MaxTokens: int64(req.maxTokens()),
		Model:     anthropic.Model(a.model),
		System: []anthropic.TextBlockParam{{
			Text:         req.System,
			CacheControl: anthropic.NewCacheControlEphemeralParam(),
		}},
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(req.Prompt)),
		},
	})
	if err != nil {
		return "", err
	}
	if msg.StopReason == "refusal" {
		return "", fmt.Errorf("anthropic: the model declined this request (stop_reason=refusal)")
	}
	// Only text blocks carry the answer (thinking blocks precede them).
	var sb strings.Builder
	for _, block := range msg.Content {
		if block.Type == "text" {
			sb.WriteString(block.Text)
		}
	}
	return sb.String(), nil
}
