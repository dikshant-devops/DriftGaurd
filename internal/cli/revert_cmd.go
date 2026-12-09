package cli

import (
	"context"
	"fmt"
	"path/filepath"

	"driftguard/internal/backup"
)

func init() {
	register(&Command{
		Name:    "revert",
		Summary: "Undo the last resolve run by restoring files from .driftguard/backups",
		Run:     runRevert,
	})
}

func runRevert(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("revert")
	var o CommonOpts
	bindPath(fs, &o)
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard revert [--path DIR]\n\n"+
			"Restores every file that the most recent 'driftguard resolve' edited to its\n"+
			"pre-resolve contents, from .driftguard/backups, then clears the backups.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	root, err := filepath.Abs(o.Path)
	if err != nil {
		return err
	}
	restored, err := backup.Revert(root)
	if err != nil {
		return err
	}
	if len(restored) == 0 {
		fmt.Fprintln(defaultApp.out, "Nothing to revert (no backups found).")
		return nil
	}
	for _, r := range restored {
		fmt.Fprintf(defaultApp.out, "  restored %s\n", r)
	}
	fmt.Fprintf(defaultApp.out, "Reverted %d file(s) to their pre-resolve contents.\n", len(restored))
	return nil
}
