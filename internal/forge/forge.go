// Package forge opens or updates the pull/merge request that carries a drift
// fix, on GitHub or GitLab, over the stdlib HTTP client (no SDK dependency).
// Constructors refuse to build a real client under DRIFTGUARD_OFFLINE; tests
// inject an in-memory transport.
package forge

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// PR is the request to open or update.
type PR struct {
	Title string
	Body  string
	Head  string // source branch
	Base  string // target branch
	Draft bool
}

// Result describes the opened/updated PR.
type Result struct {
	URL     string
	Number  int
	Updated bool // an existing open PR for the same branch was updated
}

// Forge is a code host.
type Forge interface {
	Name() string
	Open(ctx context.Context, pr PR) (Result, error) // create, or update the open PR for pr.Head
}

// Repo is a parsed remote: host + owner/name path.
type Repo struct {
	Host string // github.com, gitlab.example.com
	Path string // owner/name (GitLab may have nested groups)
}

var (
	reSCP   = regexp.MustCompile(`^(?:[^@]+@)?([^:/]+):(.+?)(?:\.git)?/?$`)
	reHTTPS = regexp.MustCompile(`^(?:https?|ssh)://(?:[^@/]+@)?([^/:]+)(?::\d+)?/(.+?)(?:\.git)?/?$`)
)

// ParseRemote parses git@host:owner/repo.git, https://host/owner/repo(.git),
// and ssh://git@host/owner/repo.git. SSH host aliases (e.g. github-personal)
// are returned as-is; callers may override the host.
func ParseRemote(remote string) (Repo, error) {
	remote = strings.TrimSpace(remote)
	if m := reHTTPS.FindStringSubmatch(remote); m != nil {
		return Repo{Host: m[1], Path: m[2]}, nil
	}
	if m := reSCP.FindStringSubmatch(remote); m != nil && !strings.Contains(m[1], "/") {
		return Repo{Host: m[1], Path: m[2]}, nil
	}
	return Repo{}, fmt.Errorf("cannot parse git remote %q", remote)
}

// Detect picks the forge kind from an explicit choice or the host name.
func Detect(kind string, r Repo) (string, error) {
	switch kind {
	case "github", "gitlab":
		return kind, nil
	case "", "auto":
		h := strings.ToLower(r.Host)
		switch {
		case strings.Contains(h, "gitlab"):
			return "gitlab", nil
		case strings.Contains(h, "github"):
			return "github", nil
		}
		return "", fmt.Errorf("cannot tell whether %s is GitHub or GitLab; pass --forge github|gitlab", r.Host)
	}
	return "", fmt.Errorf("unknown forge %q (github|gitlab)", kind)
}

// ErrOffline is returned by New in offline mode.
var ErrOffline = errors.New("DRIFTGUARD_OFFLINE is set: refusing to contact a code host")

// New builds a real forge client from the environment:
// GitHub: GITHUB_TOKEN (or DRIFTGUARD_GITHUB_TOKEN), GITHUB_API_URL (GHE).
// GitLab: GITLAB_TOKEN (or DRIFTGUARD_GITLAB_TOKEN), CI_API_V4_URL / GITLAB_API_URL.
func New(kind string, r Repo) (Forge, error) {
	if os.Getenv("DRIFTGUARD_OFFLINE") != "" {
		return nil, ErrOffline
	}
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}}
	switch kind {
	case "github":
		tok := firstEnv("GITHUB_TOKEN", "DRIFTGUARD_GITHUB_TOKEN")
		if tok == "" {
			return nil, errors.New("GITHUB_TOKEN is not set (needs contents:write + pull-requests:write)")
		}
		api := firstEnv("GITHUB_API_URL")
		if api == "" {
			api = "https://api.github.com"
		}
		return &GitHub{API: api, Repo: r.Path, Token: tok, HTTP: hc}, nil
	case "gitlab":
		tok := firstEnv("GITLAB_TOKEN", "DRIFTGUARD_GITLAB_TOKEN")
		if tok == "" {
			return nil, errors.New("GITLAB_TOKEN is not set (needs api scope)")
		}
		api := firstEnv("CI_API_V4_URL", "GITLAB_API_URL")
		if api == "" {
			api = "https://" + r.Host + "/api/v4"
		}
		return &GitLab{API: api, Project: r.Path, Token: tok, HTTP: hc}, nil
	}
	return nil, fmt.Errorf("unknown forge %q", kind)
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func do(ctx context.Context, hc *http.Client, method, u string, hdr map[string]string, body, out any) (int, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d: %s", method, redactURL(u), resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func redactURL(u string) string {
	if p, err := url.Parse(u); err == nil {
		p.RawQuery = ""
		return p.String()
	}
	return u
}

// GitHub implements Forge for github.com and GitHub Enterprise.
type GitHub struct {
	API   string
	Repo  string // owner/name
	Token string
	HTTP  *http.Client
}

func (g *GitHub) Name() string { return "github" }

func (g *GitHub) hdr() map[string]string {
	return map[string]string{"Authorization": "Bearer " + g.Token, "Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28"}
}

func (g *GitHub) Open(ctx context.Context, pr PR) (Result, error) {
	owner, _, _ := strings.Cut(g.Repo, "/")
	q := url.Values{"head": {owner + ":" + pr.Head}, "state": {"open"}}
	var existing []struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	base := strings.TrimRight(g.API, "/") + "/repos/" + g.Repo + "/pulls"
	if _, err := do(ctx, g.HTTP, http.MethodGet, base+"?"+q.Encode(), g.hdr(), nil, &existing); err != nil {
		return Result{}, err
	}
	if len(existing) > 0 {
		n := existing[0].Number
		var upd struct {
			HTMLURL string `json:"html_url"`
		}
		if _, err := do(ctx, g.HTTP, http.MethodPatch, fmt.Sprintf("%s/%d", base, n), g.hdr(), map[string]any{"title": pr.Title, "body": pr.Body}, &upd); err != nil {
			return Result{}, err
		}
		return Result{URL: upd.HTMLURL, Number: n, Updated: true}, nil
	}
	var created struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	body := map[string]any{"title": pr.Title, "head": pr.Head, "base": pr.Base, "body": pr.Body, "draft": pr.Draft, "maintainer_can_modify": true}
	if _, err := do(ctx, g.HTTP, http.MethodPost, base, g.hdr(), body, &created); err != nil {
		return Result{}, err
	}
	return Result{URL: created.HTMLURL, Number: created.Number}, nil
}

// GitLab implements Forge for gitlab.com and self-managed GitLab.
type GitLab struct {
	API     string // .../api/v4
	Project string // group/subgroup/name
	Token   string
	HTTP    *http.Client
}

func (g *GitLab) Name() string { return "gitlab" }

func (g *GitLab) hdr() map[string]string { return map[string]string{"PRIVATE-TOKEN": g.Token} }

func (g *GitLab) Open(ctx context.Context, pr PR) (Result, error) {
	base := strings.TrimRight(g.API, "/") + "/projects/" + url.PathEscape(g.Project) + "/merge_requests"
	title := pr.Title
	if pr.Draft && !strings.HasPrefix(title, "Draft:") {
		title = "Draft: " + title
	}
	q := url.Values{"source_branch": {pr.Head}, "state": {"opened"}}
	var existing []struct {
		IID    int    `json:"iid"`
		WebURL string `json:"web_url"`
	}
	if _, err := do(ctx, g.HTTP, http.MethodGet, base+"?"+q.Encode(), g.hdr(), nil, &existing); err != nil {
		return Result{}, err
	}
	if len(existing) > 0 {
		iid := existing[0].IID
		var upd struct {
			WebURL string `json:"web_url"`
		}
		if _, err := do(ctx, g.HTTP, http.MethodPut, fmt.Sprintf("%s/%d", base, iid), g.hdr(), map[string]any{"title": title, "description": pr.Body}, &upd); err != nil {
			return Result{}, err
		}
		return Result{URL: upd.WebURL, Number: iid, Updated: true}, nil
	}
	var created struct {
		IID    int    `json:"iid"`
		WebURL string `json:"web_url"`
	}
	body := map[string]any{"source_branch": pr.Head, "target_branch": pr.Base, "title": title, "description": pr.Body, "remove_source_branch": true}
	if _, err := do(ctx, g.HTTP, http.MethodPost, base, g.hdr(), body, &created); err != nil {
		return Result{}, err
	}
	return Result{URL: created.WebURL, Number: created.IID}, nil
}
