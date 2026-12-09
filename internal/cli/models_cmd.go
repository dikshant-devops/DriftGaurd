package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"driftguard/internal/config"
	"driftguard/internal/llm"
)

func init() {
	register(&Command{
		Name:    "models",
		Summary: "Manage model providers and API keys (add|list|use|remove|test|set)",
		Run:     runModels,
	})
}

func runModels(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("models")
	var o CommonOpts
	bindPath(fs, &o)
	var name, model, baseURL, keyEnv string
	fs.StringVar(&name, "name", "", "add: profile name (default: the kind)")
	fs.StringVar(&model, "model", "", "add: model ID")
	fs.StringVar(&baseURL, "base-url", "", "add: API base URL (required for openai-compatible)")
	fs.StringVar(&keyEnv, "key-env", "", "add: read the key from this environment variable instead of stdin")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard models [list|test|add <kind>|use <name>|remove <name>|set <provider> [model]]\n\n"+
			"Kinds: anthropic, openai, gemini, openai-compatible (any base URL), ollama.\n"+
			"'add' stores the key in ~/.config/driftguard/credentials.json (0600) — never in\n"+
			"the project. The key is read from stdin (or a no-echo prompt), never from argv:\n"+
			"  pbpaste | driftguard models add anthropic\n"+
			"  driftguard models add openai-compatible --name groq --base-url https://api.groq.com/openai/v1 --model M\n"+
			"Env vars (ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY, DRIFTGUARD_LLM_API_KEY) override stored keys.\n\nFlags:\n")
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
	pos, err := parseInterleaved(fs, rest)
	if err != nil {
		return err
	}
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
		ks, err := llm.LoadKeys()
		if err != nil {
			return err
		}
		keys := llm.DetectKeys()
		fmt.Fprintln(out, "Config llm.provider:", orNone(cfg.LLM.Provider), " llm.model:", orNone(cfg.LLM.Model))
		fmt.Fprintf(out, "Env keys: ANTHROPIC_API_KEY=%v OPENAI_API_KEY=%v GEMINI_API_KEY=%v\n", envSet("ANTHROPIC_API_KEY"), envSet("OPENAI_API_KEY"), envSet("GEMINI_API_KEY"))
		if len(ks.Profiles) == 0 {
			fmt.Fprintln(out, "Stored profiles: none (add one: 'driftguard models add <kind>')")
		}
		for _, n := range ks.Names() {
			p := ks.Profiles[n]
			mark := " "
			if n == ks.Active {
				mark = "*"
			}
			fmt.Fprintf(out, "%s %-14s %-18s model=%-22s key=%s %s\n", mark, n, p.Kind, orNone(p.Model), llm.MaskKey(p.APIKey), p.BaseURL)
		}
		_ = keys
		fmt.Fprintln(out, "Kinds:", strings.Join(llm.Kinds, ", "))
		return nil

	case "add":
		if len(pos) < 1 {
			return fmt.Errorf("usage: driftguard models add <kind> [--name N] [--model M] [--base-url U] [--key-env VAR]")
		}
		kind := strings.ToLower(pos[0])
		if name == "" {
			name = kind
		}
		prof := llm.KeyProfile{Kind: kind, Model: model, BaseURL: baseURL}
		if kind != llm.KindOllama {
			key, err := readSecret(keyEnv)
			if err != nil {
				return err
			}
			if key == "" && kind != llm.KindOpenAICompatible {
				return fmt.Errorf("no API key provided (pipe it on stdin or use --key-env VAR)")
			}
			prof.APIKey = key
		}
		if err := llm.ValidateProfile(name, prof); err != nil {
			return err
		}
		ks, err := llm.LoadKeys()
		if err != nil {
			return err
		}
		ks.Profiles[name] = prof
		ks.Active = name
		if err := ks.Save(); err != nil {
			return err
		}
		path, _ := llm.CredentialsPath()
		fmt.Fprintf(out, "Stored %s profile %q (active, key %s) in %s (0600).\n", kind, name, llm.MaskKey(prof.APIKey), path)
		fmt.Fprintln(out, "Run 'driftguard models test' to verify it (sends one tiny request).")
		return nil

	case "use":
		if len(pos) != 1 {
			return fmt.Errorf("usage: driftguard models use <name>")
		}
		ks, err := llm.LoadKeys()
		if err != nil {
			return err
		}
		if _, ok := ks.Profiles[pos[0]]; !ok {
			return fmt.Errorf("no stored profile %q (have: %s)", pos[0], strings.Join(ks.Names(), ", "))
		}
		ks.Active = pos[0]
		if err := ks.Save(); err != nil {
			return err
		}
		fmt.Fprintf(out, "Active model profile: %s\n", pos[0])
		return nil

	case "remove":
		if len(pos) != 1 {
			return fmt.Errorf("usage: driftguard models remove <name>")
		}
		ks, err := llm.LoadKeys()
		if err != nil {
			return err
		}
		delete(ks.Profiles, pos[0])
		if ks.Active == pos[0] {
			ks.Active = ""
		}
		if err := ks.Save(); err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed profile %q (the key is deleted from the credentials file; revoke it at the provider if it was exposed).\n", pos[0])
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

func envSet(k string) bool { return os.Getenv(k) != "" }

// readSecret reads an API key from an env var, a pipe on stdin, or an
// interactive no-echo prompt. Keys are never accepted as argv (shell history).
func readSecret(envVar string) (string, error) {
	if envVar != "" {
		return strings.TrimSpace(os.Getenv(envVar)), nil
	}
	info, err := os.Stdin.Stat()
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprint(defaultApp.errOut, "API key (input hidden): ")
		_ = sttyEcho(false)
		defer func() { _ = sttyEcho(true); fmt.Fprintln(defaultApp.errOut) }()
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func sttyEcho(on bool) error {
	arg := "-echo"
	if on {
		arg = "echo"
	}
	cmd := exec.Command("stty", arg)
	cmd.Stdin = os.Stdin
	return cmd.Run()
}
