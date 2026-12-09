package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"driftguard/internal/config"
)

func init() {
	register(&Command{
		Name:    "config",
		Summary: "Show or set DriftGuard configuration",
		Run:     runConfig,
	})
}

func runConfig(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("config")
	var o CommonOpts
	bindPath(fs, &o)
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard config [show|set <key> <value>] [--path DIR]\n\n"+
			"Keys: tool, cloud, path, exclude_dirs, llm.provider, llm.model, llm.base_url,\n"+
			"      notify.slack, notify.webhook, notify.github, notify.email\n\nFlags:\n")
		fs.PrintDefaults()
	}

	// The subcommand may appear before OR after the flags. stdlib flag stops at
	// the first non-flag token, so: if args start with a subcommand, peel it and
	// parse the rest; otherwise parse flags first and take the subcommand from
	// the residual positionals. `pos` is the remaining positional args.
	sub := "show"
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

	switch sub {
	case "show":
		c, err := config.Load(o.Path)
		if err != nil {
			return err
		}
		data, _ := json.MarshalIndent(c, "", "  ")
		fmt.Fprintf(defaultApp.out, "# merged config (path=%s)\n", o.Path)
		fmt.Fprintf(defaultApp.out, "# home:    %s\n", config.HomeConfigPath())
		fmt.Fprintf(defaultApp.out, "# project: %s\n", config.ProjectConfigPath(o.Path))
		fmt.Fprintln(defaultApp.out, string(data))
		return nil

	case "set":
		if len(pos) != 2 {
			return fmt.Errorf("usage: driftguard config set <key> <value>")
		}
		key, value := pos[0], pos[1]
		path := config.ProjectConfigPath(o.Path)

		// Load the existing project file only (not merged) so we persist just
		// project-level overrides.
		cur := config.Default()
		if data, err := os.ReadFile(path); err == nil {
			if jErr := json.Unmarshal(data, &cur); jErr != nil {
				return fmt.Errorf("existing project config %s: %w", path, jErr)
			}
		}
		if err := cur.Set(key, value); err != nil {
			return err
		}
		if err := config.Save(path, cur); err != nil {
			return err
		}
		fmt.Fprintf(defaultApp.out, "set %s=%s in %s\n", key, value, path)
		return nil

	default:
		return fmt.Errorf("unknown subcommand %q (want: show, set)", sub)
	}
}
