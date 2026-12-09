package cli

import (
	"testing"

	"driftguard/internal/config"
	"driftguard/internal/drift"
)

func TestBuildSinksOfflineRefuses(t *testing.T) {
	t.Setenv("DRIFTGUARD_OFFLINE", "1")
	t.Setenv("DRIFTGUARD_SLACK_WEBHOOK_URL", "https://example.com/hook")
	t.Setenv("DRIFTGUARD_GITHUB_TOKEN", "t")
	t.Setenv("DRIFTGUARD_GITHUB_REPO", "a/b")
	t.Setenv("DRIFTGUARD_GITHUB_ISSUE", "1")
	// Every sink type enabled, yet offline must construct none of them.
	sinks, warnings := buildSinks(config.NotifyConf{Slack: true, Webhook: true, GitHub: true, Email: true})
	if len(sinks) != 0 {
		t.Errorf("offline mode must construct no sinks, got %d", len(sinks))
	}
	if len(warnings) == 0 {
		t.Error("expected an offline warning")
	}
}

func TestBuildSinksGitHubWithEnv(t *testing.T) {
	t.Setenv("DRIFTGUARD_OFFLINE", "")
	t.Setenv("DRIFTGUARD_GITHUB_TOKEN", "ghp_x")
	t.Setenv("DRIFTGUARD_GITHUB_REPO", "acme/infra")
	t.Setenv("DRIFTGUARD_GITHUB_ISSUE", "7")
	sinks, _ := buildSinks(config.NotifyConf{GitHub: true})
	if len(sinks) != 1 || sinks[0].Name() != "github" {
		t.Fatalf("expected 1 github sink, got %d", len(sinks))
	}
}

func TestBuildSinksEnabledWithEnv(t *testing.T) {
	t.Setenv("DRIFTGUARD_OFFLINE", "") // construction-only test; not sending
	t.Setenv("DRIFTGUARD_SLACK_WEBHOOK_URL", "https://example.com/hook")
	sinks, _ := buildSinks(config.NotifyConf{Slack: true})
	if len(sinks) != 1 || sinks[0].Name() != "slack" {
		t.Fatalf("expected 1 slack sink, got %d", len(sinks))
	}
}

func TestBuildSinksEnabledMissingEnvWarns(t *testing.T) {
	t.Setenv("DRIFTGUARD_OFFLINE", "")
	t.Setenv("DRIFTGUARD_WEBHOOK_URL", "")
	sinks, warnings := buildSinks(config.NotifyConf{Webhook: true})
	if len(sinks) != 0 || len(warnings) != 1 {
		t.Errorf("an enabled-but-unconfigured sink should warn and add nothing: sinks=%d warns=%v", len(sinks), warnings)
	}
}

func TestNewFindingsFiltersNewOnly(t *testing.T) {
	results := []drift.Result{{
		Unit: ".",
		Findings: []drift.Finding{
			{Address: "aws_instance.web", Kind: drift.KindUpdate, Severity: drift.SevMedium, Status: "new"},
			{Address: "aws_instance.db", Kind: drift.KindUpdate, Severity: drift.SevMedium, Status: "known"},
		},
	}}
	nf := newFindings(results)
	if len(nf) != 1 || nf[0].Address != "aws_instance.web" {
		t.Errorf("newFindings should return only the NEW finding, got %+v", nf)
	}
}
