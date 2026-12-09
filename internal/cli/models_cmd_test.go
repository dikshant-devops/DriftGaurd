package cli

import (
	"context"
	"testing"

	"driftguard/internal/config"
)

func TestModelsSetHonorsPathBeforeSub(t *testing.T) {
	dir := t.TempDir()
	if err := runModels(context.Background(), []string{"--path", dir, "set", "openai"}); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM.Provider != "openai" {
		t.Errorf("models set --path (flags before subcommand) not honored: %+v", c.LLM)
	}
}

func TestModelsSetHonorsPathAfterSub(t *testing.T) {
	dir := t.TempDir()
	if err := runModels(context.Background(), []string{"set", "--path", dir, "ollama"}); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM.Provider != "ollama" {
		t.Errorf("models set --path (subcommand before flags) not honored: %+v", c.LLM)
	}
}
