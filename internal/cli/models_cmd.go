package cli

import (
	"context"
	"fmt"
	"strings"

	"driftguard/internal/config"
	"driftguard/internal/llm"
)

func init() {
	register(&Command{
		Name:    "models",
		Summary: "List, test, or set the advisory LLM provider",
		Run:     runModels,
	})
}

func runModels(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("models")
	var o CommonOpts
	bindPath(fs, &o)
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard models [list|test|set <provider> [model]]\n\n"+
			"Providers: anthropic, openai, ollama. API keys come from ANTHROPIC_API_KEY / OPENAI_API_KEY\n"+
			"(never stored in config). Ollama needs no key.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	// The subcommand may appear before OR after the flags (stdlib flag stops at
	// the first non-flag token). Peel a leading subcommand; otherwise take it
	// from the residual positionals after parsing. `pos` is the rest.
	sub := "list"
	peeled := false
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest, peeled = args[0], args[1:], true
	}
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	pos := fs.Args()
	if !peeled && len(pos) > 0 {
		sub, pos = pos[0], pos[1:]
	}
	out := defaultApp.out

	switch sub {
	case "list":
		cfg, err := config.Load(o.Path)
		if err != nil {
			return err
		}
		keys := llm.DetectKeys()
		fmt.Fprintln(out, "Configured provider:", orNone(cfg.LLM.Provider))
		fmt.Fprintln(out, "Configured model:   ", orNone(cfg.LLM.Model))
		fmt.Fprintf(out, "API keys detected:   ANTHROPIC_API_KEY=%v  OPENAI_API_KEY=%v\n", keys.Anthropic, keys.OpenAI)
		fmt.Fprintln(out, "Available providers: anthropic, openai, ollama (local, no key)")
		return nil

	case "test":
		cfg, err := config.Load(o.Path)
		if err != nil {
			return err
		}
		p, err := llm.NewProvider(cfg.LLM)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Pinging %s...\n", p.Name())
		s, err := p.Suggest(ctx, llm.Request{
			System: "Reply with a JSON object: {\"diagnosis\":\"ok\",\"suggested_patch\":\"\",\"confidence\":1,\"needs_human\":false}",
			Prompt: "healthcheck",
		})
		if err != nil {
			return fmt.Errorf("provider test failed: %w", err)
		}
		fmt.Fprintf(out, "OK: provider responded (diagnosis=%q)\n", s.Diagnosis)
		return nil

	case "set":
		if len(pos) < 1 {
			return fmt.Errorf("usage: driftguard models set <provider> [model]")
		}
		provider := pos[0]
		cfg := config.Default()
		path := config.ProjectConfigPath(o.Path)
		if existing, err := config.Load(o.Path); err == nil {
			cfg = existing
		}
		if err := cfg.Set("llm.provider", provider); err != nil {
			return err
		}
		if len(pos) >= 2 {
			if err := cfg.Set("llm.model", pos[1]); err != nil {
				return err
			}
		}
		if err := config.Save(path, cfg); err != nil {
			return err
		}
		fmt.Fprintf(out, "Set LLM provider=%s model=%s in %s\n", cfg.LLM.Provider, orNone(cfg.LLM.Model), path)
		return nil

	default:
		return fmt.Errorf("unknown subcommand %q (want: list, test, set)", sub)
	}
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}
