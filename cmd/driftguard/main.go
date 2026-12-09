// Command driftguard is a local-first CLI for detecting and resolving
// Infrastructure-as-Code drift in Terraform and Terragrunt projects.
//
// Safety posture: notify-only. DriftGuard never runs apply/destroy against a
// cloud. It detects drift, writes resolving changes into the local working
// tree, verifies them (fmt -> validate -> plan), and reports. The user
// reviews the diff and applies changes themselves.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"driftguard/internal/cli"
)

func main() {
	// Cancel the run cleanly on Ctrl-C / SIGTERM so an in-flight terraform child
	// is signalled and we don't wedge on a long plan.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Default().Run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
