package cli

import (
	"context"
	"fmt"
)

func init() {
	register(&Command{
		Name:    "version",
		Summary: "Print version information",
		Run: func(_ context.Context, args []string) error {
			fs := defaultApp.flagSet("version")
			fs.Usage = func() {
				fmt.Fprint(defaultApp.errOut, "Usage: driftguard version\n\nPrints the version, commit and build date.\n")
			}
			if err := parseFlags(fs, args); err != nil {
				return err
			}
			defaultApp.printVersion()
			return nil
		},
	})
}
