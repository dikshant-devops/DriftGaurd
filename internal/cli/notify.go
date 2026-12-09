package cli

import (
	"context"
	"fmt"
	"os"

	"driftguard/internal/baseline"
	"driftguard/internal/config"
	"driftguard/internal/drift"
	"driftguard/internal/engine"
	"driftguard/internal/notify"
	"driftguard/internal/redact"
)

// buildSinks constructs the enabled notification sinks.
//
// GUARDRAIL: under DRIFTGUARD_OFFLINE (build/test/CI) it refuses to construct
// ANY real sink, so a run can never dial out — mirroring engine.NewRunner and
// llm.NewProvider. Secrets (webhook URLs, HMAC keys) come from the environment,
// never config; an enabled-but-unconfigured sink yields a warning, not a sink.
func buildSinks(cfg config.NotifyConf) (sinks []notify.Sink, warnings []string) {
	if engine.Offline() {
		if cfg.Slack || cfg.Webhook {
			warnings = append(warnings, "DRIFTGUARD_OFFLINE is set: notifications disabled (no egress)")
		}
		return nil, warnings
	}
	if cfg.Slack {
		if url := os.Getenv("DRIFTGUARD_SLACK_WEBHOOK_URL"); url != "" {
			sinks = append(sinks, notify.NewSlack(url))
		} else {
			warnings = append(warnings, "notify.slack enabled but DRIFTGUARD_SLACK_WEBHOOK_URL is not set")
		}
	}
	if cfg.Webhook {
		if url := os.Getenv("DRIFTGUARD_WEBHOOK_URL"); url != "" {
			sinks = append(sinks, notify.NewWebhook(url, os.Getenv("DRIFTGUARD_WEBHOOK_SECRET")))
		} else {
			warnings = append(warnings, "notify.webhook enabled but DRIFTGUARD_WEBHOOK_URL is not set")
		}
	}
	if cfg.GitHub {
		token, repo, issue := os.Getenv("DRIFTGUARD_GITHUB_TOKEN"), os.Getenv("DRIFTGUARD_GITHUB_REPO"), os.Getenv("DRIFTGUARD_GITHUB_ISSUE")
		if token != "" && repo != "" && issue != "" {
			sinks = append(sinks, notify.NewGitHub(os.Getenv("DRIFTGUARD_GITHUB_API_URL"), repo, issue, token))
		} else {
			warnings = append(warnings, "notify.github enabled but DRIFTGUARD_GITHUB_{TOKEN,REPO,ISSUE} are not all set")
		}
	}
	if cfg.Email {
		addr, from, to := os.Getenv("DRIFTGUARD_SMTP_ADDR"), os.Getenv("DRIFTGUARD_SMTP_FROM"), os.Getenv("DRIFTGUARD_SMTP_TO")
		if addr != "" && from != "" && to != "" {
			sinks = append(sinks, notify.NewEmail(addr, from, splitCSV(to),
				os.Getenv("DRIFTGUARD_SMTP_USERNAME"), os.Getenv("DRIFTGUARD_SMTP_PASSWORD")))
		} else {
			warnings = append(warnings, "notify.email enabled but DRIFTGUARD_SMTP_{ADDR,FROM,TO} are not all set")
		}
	}
	return sinks, warnings
}

// newFindings returns redaction-safe summaries of the NEW findings in results
// (addresses are scrubbed defensively; no attribute values are ever included).
func newFindings(results []drift.Result) []notify.Finding {
	var out []notify.Finding
	for _, r := range results {
		for _, f := range r.Findings {
			if f.Status != string(baseline.StatusNew) {
				continue
			}
			out = append(out, notify.Finding{
				Unit:     r.Unit,
				Address:  redact.String(f.Address),
				Kind:     string(f.Kind),
				Severity: string(f.Severity),
				Status:   f.Status,
			})
		}
	}
	return out
}

// maybeNotify delivers a redacted summary of NEW drift to the configured sinks.
// A sink failure warns and is skipped — it never fails the run.
func maybeNotify(ctx context.Context, cfg config.NotifyConf, root string, results []drift.Result) {
	nf := newFindings(results)
	if len(nf) == 0 {
		return
	}
	sinks, warnings := buildSinks(cfg)
	for _, w := range warnings {
		fmt.Fprintln(defaultApp.errOut, "note: "+w)
	}
	if len(sinks) == 0 {
		return
	}
	fmt.Fprintf(defaultApp.errOut, "notify: sending a redacted summary of %d new finding(s) to %d sink(s)\n", len(nf), len(sinks))
	ev := notify.Event{Root: root, Units: len(results), Findings: nf}
	for _, s := range sinks {
		if err := s.Send(ctx, ev); err != nil {
			fmt.Fprintf(defaultApp.errOut, "notify %s: %v\n", s.Name(), err)
		}
	}
}
