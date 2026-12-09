package llm

import (
	"context"
	"fmt"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// openaiProvider uses the official OpenAI Go SDK.
type openaiProvider struct {
	client openai.Client
	model  string
}

func newOpenAI(key, model, baseURL string) *openaiProvider {
	if model == "" {
		model = "gpt-4o"
	}
	opts := []option.RequestOption{option.WithAPIKey(key)}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return &openaiProvider{client: openai.NewClient(opts...), model: model}
}

func (o *openaiProvider) Name() string { return "openai" }

func (o *openaiProvider) Suggest(ctx context.Context, req Request) (Suggestion, error) {
	resp, err := o.client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model: openai.ChatModel(o.model),
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.DeveloperMessage(req.System),
			openai.UserMessage(req.Prompt),
		},
	})
	if err != nil {
		return Suggestion{}, err
	}
	if len(resp.Choices) == 0 {
		return Suggestion{}, fmt.Errorf("openai: empty response")
	}
	return parseSuggestion(resp.Choices[0].Message.Content), nil
}
