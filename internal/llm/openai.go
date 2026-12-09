package llm

import (
	"context"
	"fmt"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// openaiProvider uses the official OpenAI Go SDK for OpenAI itself, Gemini's
// OpenAI-compatible endpoint, and any OpenAI-compatible server (base URL).
type openaiProvider struct {
	name   string
	client openai.Client
	model  string
}

func newOpenAI(name, key, model, baseURL string) *openaiProvider {
	if model == "" {
		model = defaultModel[KindOpenAI]
	}
	opts := []option.RequestOption{option.WithAPIKey(key)}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return &openaiProvider{name: name, client: openai.NewClient(opts...), model: model}
}

func (o *openaiProvider) Name() string { return o.name }

func (o *openaiProvider) Suggest(ctx context.Context, req Request) (Suggestion, error) {
	text, err := o.Complete(ctx, req)
	if err != nil {
		return Suggestion{}, err
	}
	return parseSuggestion(text), nil
}

func (o *openaiProvider) Complete(ctx context.Context, req Request) (string, error) {
	resp, err := o.client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model: openai.ChatModel(o.model),
		// The plain "system" role is understood by OpenAI and every
		// OpenAI-compatible server (the newer "developer" role is not).
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(req.System),
			openai.UserMessage(req.Prompt),
		},
		MaxCompletionTokens: openai.Int(int64(req.maxTokens())),
	})
	if err != nil {
		return "", err
	}
	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("%s: empty response", o.name)
	}
	return resp.Choices[0].Message.Content, nil
}
