package notify

import (
	"context"
	"fmt"
	"net/smtp"
	"strings"
)

// email delivers via SMTP (net/smtp). The send func is injectable so message
// construction can be unit-tested without a live SMTP server.
type email struct {
	addr string // host:port
	from string
	to   []string
	auth smtp.Auth
	send func(addr string, a smtp.Auth, from string, to []string, msg []byte) error
}

// NewEmail returns an SMTP sink. When username is non-empty, PLAIN auth is used
// (the password comes from the environment). addr is host:port.
func NewEmail(addr, from string, to []string, username, password string) Sink {
	e := &email{addr: addr, from: from, to: to, send: smtp.SendMail}
	if username != "" {
		host := addr
		if i := strings.LastIndex(addr, ":"); i >= 0 {
			host = addr[:i]
		}
		e.auth = smtp.PlainAuth("", username, password, host)
	}
	return e
}

func (e *email) Name() string { return "email" }

func (e *email) Send(_ context.Context, ev Event) error {
	return e.send(e.addr, e.auth, e.from, e.to, buildEmail(e.from, e.to, ev))
}

// buildEmail renders an RFC 5322 message (headers + plain-text body). Pure, so
// it is unit-tested directly.
func buildEmail(from string, to []string, ev Event) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	fmt.Fprintf(&b, "Subject: DriftGuard: %d new drifted resource(s)\r\n", len(ev.Findings))
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString(render(ev))
	return []byte(b.String())
}
