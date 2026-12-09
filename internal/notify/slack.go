package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// slack posts a message to a Slack incoming-webhook URL.
type slack struct {
	url string
	c   *http.Client
}

// NewSlack returns a Slack sink posting to url (an incoming-webhook URL, which
// is itself a secret and must come from the environment).
func NewSlack(url string) Sink { return &slack{url: url, c: httpClient()} }

func (s *slack) Name() string { return "slack" }

func (s *slack) Send(ctx context.Context, ev Event) error {
	body, err := json.Marshal(map[string]string{"text": render(ev)})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("slack webhook returned status %d", resp.StatusCode)
	}
	return nil
}
