package generate

import (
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

// RegistryModule is the interface of a public Terraform Registry module.
type RegistryModule struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Provider  string `json:"provider"`
	Version   string `json:"version"`
	Root      struct {
		Inputs []struct {
			Name        string `json:"name"`
			Type        string `json:"type"`
			Description string `json:"description"`
			Default     string `json:"default"`
			Required    bool   `json:"required"`
		} `json:"inputs"`
		Outputs []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"outputs"`
	} `json:"root"`
}

// Source is the registry address (namespace/name/provider).
func (m RegistryModule) Source() string { return m.Namespace + "/" + m.Name + "/" + m.Provider }

var reRef = regexp.MustCompile(`^(?:registry:)?([a-z0-9][a-z0-9_-]*)/([a-z0-9][a-z0-9_-]*)/([a-z0-9]+)(?:@([0-9][0-9A-Za-z.+-]*))?$`)

// ParseRef parses "registry:ns/name/provider@version" (version optional).
func ParseRef(s string) (ns, name, provider, version string, err error) {
	m := reRef.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", "", "", "", fmt.Errorf("invalid registry reference %q (want ns/name/provider[@version], e.g. terraform-aws-modules/vpc/aws@5.8.1)", s)
	}
	return m[1], m[2], m[3], m[4], nil
}

// Registry fetches module interfaces.
type Registry struct {
	Base string // https://registry.terraform.io
	HTTP *http.Client
}

// ErrOffline is returned by NewRegistry in offline mode.
var ErrOffline = errors.New("DRIFTGUARD_OFFLINE is set: refusing to contact the Terraform Registry")

// NewRegistry returns a client for the public registry (refused offline).
func NewRegistry() (*Registry, error) {
	if os.Getenv("DRIFTGUARD_OFFLINE") != "" {
		return nil, ErrOffline
	}
	return &Registry{Base: "https://registry.terraform.io", HTTP: &http.Client{Timeout: 20 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}}}, nil
}

// Fetch returns a module's interface; an empty version means latest.
func (r *Registry) Fetch(ctx context.Context, ns, name, provider, version string) (RegistryModule, error) {
	path := "/v1/modules/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/" + url.PathEscape(provider)
	if version != "" {
		path += "/" + url.PathEscape(version)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.Base, "/")+path, nil)
	if err != nil {
		return RegistryModule{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return RegistryModule{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return RegistryModule{}, fmt.Errorf("registry %s: HTTP %d", path, resp.StatusCode)
	}
	var m RegistryModule
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&m); err != nil {
		return RegistryModule{}, fmt.Errorf("registry %s: %w", path, err)
	}
	if m.Version == "" {
		return RegistryModule{}, fmt.Errorf("registry %s: response has no version", path)
	}
	return m, nil
}
