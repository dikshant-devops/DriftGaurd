package cli

import (
	"context"
	"testing"

	"driftguard/internal/config"
)

// These cover the e2e-surfaced fix: the subcommand may appear before or after
// the flags, and --path must be honored either way.

func TestConfigSetHonorsPathAfterSub(t *testing.T) {
	dir := t.TempDir()
	if err := runConfig(context.Background(), []string{"set", "--path", dir, "tool", "terragrunt"}); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Tool != "terragrunt" {
		t.Errorf("config set --path (flags after subcommand) not honored: %+v", c)
	}
}

func TestConfigSetHonorsPathBeforeSub(t *testing.T) {
	dir := t.TempDir()
	if err := runConfig(context.Background(), []string{"--path", dir, "set", "cloud", "aws"}); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Cloud != "aws" {
		t.Errorf("config set --path (flags before subcommand) not honored: %+v", c)
	}
}

func TestConfigDefaultsToShow(t *testing.T) {
	// No subcommand → defaults to "show" and does not error on an empty dir.
	if err := runConfig(context.Background(), []string{"--path", t.TempDir()}); err != nil {
		t.Fatalf("config (default show) errored: %v", err)
	}
}

func TestConfigRejectsUnknownSub(t *testing.T) {
	if err := runConfig(context.Background(), []string{"bogus"}); err == nil {
		t.Error("expected error for an unknown config subcommand")
	}
}
