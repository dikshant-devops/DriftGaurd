// Package notify delivers drift alerts to external destinations (Slack, generic
// webhooks, ...). Per DriftGuard's dependency governance it uses ONLY the Go
// standard library (net/http, crypto/hmac, ...) — no vendored Slack/GitHub SDKs.
//
// Guardrails: payloads carry only a STRUCTURAL drift summary (unit, address,
// kind, severity, status) — never attribute before/after values — so no secret
// leaves the machine. Secrets (webhook URLs, HMAC keys) come from the
// environment, never config. Delivery is opt-in (`--notify`) and the offline
// factory (see the CLI's sink builder) refuses to construct real sinks when
// DRIFTGUARD_OFFLINE is set, so a build/test run can never dial out.
package notify

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Finding is the redaction-safe summary of one drifted resource. It carries no
// attribute values by construction.
type Finding struct {
	Unit     string `json:"unit"`
	Address  string `json:"address"`
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Status   string `json:"status,omitempty"`
}

// Event summarizes a drift run for delivery.
type Event struct {
	Root     string    `json:"root"`
	Units    int       `json:"units"`
	Findings []Finding `json:"findings"`
}

// Sink delivers an Event to one destination.
type Sink interface {
	Name() string
	Send(ctx context.Context, ev Event) error
}

// httpClient returns a hardened HTTP client (TLS >= 1.2, bounded timeout) shared
// by the HTTP-based sinks. It is a variable so tests can substitute an
// in-memory transport (internal/sandbox/memhttp) and never open a socket.
var httpClient = defaultHTTPClient

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
	}
}

// render produces a plain-text summary of an event, shared by text sinks.
func render(ev Event) string {
	var b strings.Builder
	fmt.Fprintf(&b, "DriftGuard: %d drifted resource(s) across %d unit(s) in %s\n",
		len(ev.Findings), ev.Units, ev.Root)
	for _, f := range ev.Findings {
		status := f.Status
		if status == "" {
			status = "-"
		}
		fmt.Fprintf(&b, "• [%s] %s/%s (%s, %s)\n", status, f.Unit, f.Address, f.Kind, f.Severity)
	}
	return b.String()
}
