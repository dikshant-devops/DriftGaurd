package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// DefaultGitHubAPI is the public GitHub REST base URL. Override via
// DRIFTGUARD_GITHUB_API_URL for GitHub Enterprise (or a test server).
const DefaultGitHubAPI = "https://api.github.com"

// github posts a comment to an existing issue or pull request.
type github struct {
	apiURL string
	repo   string // owner/repo
	issue  string // issue or PR number
	token  string
	c      *http.Client
}

// NewGitHub returns a GitHub sink that comments on repo's issue/PR number.
// apiURL defaults to the public API when empty. The token comes from the
// environment.
func NewGitHub(apiURL, repo, issue, token string) Sink {
	if apiURL == "" {
		apiURL = DefaultGitHubAPI
	}
	return &github{
		apiURL: strings.TrimRight(apiURL, "/"),
		repo:   repo, issue: issue, token: token, c: httpClient(),
	}
}

func (g *github) Name() string { return "github" }

func (g *github) Send(ctx context.Context, ev Event) error {
	url := fmt.Sprintf("%s/repos/%s/issues/%s/comments", g.apiURL, g.repo, g.issue)
	body, err := json.Marshal(map[string]string{"body": "```\n" + render(ev) + "```"})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+g.token)
	resp, err := g.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("github api returned status %d", resp.StatusCode)
	}
	return nil
}
