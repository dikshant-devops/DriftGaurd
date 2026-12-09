package cli

import (
	"context"
	"os"
	"strings"
	"testing"

	"driftguard/internal/llm"
)

func TestModelsAddUseRemove(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("DG_TEST_KEY", "sk-ant-api03-supersecretvalue1234")
	out, _ := captureOutput(t)
	root := t.TempDir()
	if err := runModels(context.Background(), []string{"add", "anthropic", "--name", "claude", "--key-env", "DG_TEST_KEY", "--path", root}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if strings.Contains(out.String(), "supersecretvalue") {
		t.Fatalf("key echoed to output:\n%s", out.String())
	}
	if err := runModels(context.Background(), []string{"add", "openai-compatible", "--name", "local", "--base-url", "http://localhost:8000/v1", "--model", "qwen", "--key-env", "UNSET_VAR", "--path", root}); err != nil {
		t.Fatalf("add openai-compatible: %v", err)
	}
	out.Reset()
	if err := runModels(context.Background(), []string{"list", "--path", root}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "* local") || !strings.Contains(out.String(), "claude") || strings.Contains(out.String(), "supersecretvalue") {
		t.Fatalf("list:\n%s", out.String())
	}
	if err := runModels(context.Background(), []string{"use", "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := runModels(context.Background(), []string{"remove", "local"}); err != nil {
		t.Fatal(err)
	}
	ks, _ := llm.LoadKeys()
	if ks.Active != "claude" || len(ks.Profiles) != 1 {
		t.Fatalf("store = %+v", ks)
	}
	// The project directory never receives a key.
	if b, err := os.ReadFile(root + "/.driftguard/config.json"); err == nil && strings.Contains(string(b), "sk-ant") {
		t.Fatal("API key written into project config")
	}
}
