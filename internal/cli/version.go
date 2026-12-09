package cli

import (
	"context"
)

func init() {
	register(&Command{
		Name:    "version",
		Summary: "Print version information",
		Run: func(_ context.Context, _ []string) error {
			defaultApp.printVersion()
			return nil
		},
	})
}
