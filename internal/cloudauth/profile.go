package cloudauth

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Profile is a stored identity reference. No secret material is ever stored:
// AWS uses a named CLI profile, a role to assume, or CI web identity; GCP uses
// a key-file PATH, service-account impersonation, or a WIF config path.
type Profile struct {
	Name  string `json:"name"`
	Cloud string `json:"cloud"` // aws | gcp

	// AWS
	AWSProfile  string `json:"aws_profile,omitempty"`
	RoleARN     string `json:"role_arn,omitempty"`
	ExternalID  string `json:"external_id,omitempty"`
	WebIdentity bool   `json:"web_identity,omitempty"` // CI OIDC via AWS_ROLE_ARN + AWS_WEB_IDENTITY_TOKEN_FILE
	Region      string `json:"region,omitempty"`

	// GCP
	KeyFile     string `json:"key_file,omitempty"`    // path only
	Impersonate string `json:"impersonate,omitempty"` // service account email
	WIFConfig   string `json:"wif_config,omitempty"`  // external-account config path
	Project     string `json:"project,omitempty"`

	// Simulation (cloud "sim"): no cloud credentials at all; optional loopback
	// emulator endpoint (e.g. LocalStack) with its throwaway test keys.
	Endpoint string `json:"endpoint,omitempty"`

	// Both
	StateBucket string `json:"state_bucket,omitempty"` // checked for write access explicitly

	// Last successful read-only verification.
	VerifiedAt time.Time `json:"verified_at,omitempty"`
	Principal  string    `json:"principal,omitempty"`
}

// Store is the persisted auth file.
type Store struct {
	Active   string             `json:"active,omitempty"`
	Profiles map[string]Profile `json:"profiles"`
}

// Path returns ~/.config/driftguard/auth.json (XDG_CONFIG_HOME aware).
func Path() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "driftguard", "auth.json"), nil
}

// Load reads the store; a missing file is an empty store. A file readable by
// group/others is refused (it reveals which identities exist).
func Load() (*Store, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	st := &Store{Profiles: map[string]Profile{}}
	info, err := os.Stat(p)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s has permissions %o; run: chmod 600 %s", p, info.Mode().Perm(), p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", p, err)
	}
	if st.Profiles == nil {
		st.Profiles = map[string]Profile{}
	}
	return st, nil
}

// Save writes the store with 0600 permissions.
func (s *Store) Save() error {
	p, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(p, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Chmod(p, 0o600)
}

// ActiveProfile returns the active profile.
func (s *Store) ActiveProfile() (Profile, bool) {
	p, ok := s.Profiles[s.Active]
	return p, ok
}

// Names returns profile names, sorted.
func (s *Store) Names() []string {
	out := make([]string, 0, len(s.Profiles))
	for n := range s.Profiles {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Validate checks a profile is complete and self-consistent.
func (p Profile) Validate() error {
	switch p.Cloud {
	case "aws":
		n := 0
		for _, set := range []bool{p.AWSProfile != "", p.RoleARN != "" && !p.WebIdentity, p.WebIdentity} {
			if set {
				n++
			}
		}
		if n == 0 {
			return fmt.Errorf("aws: set one of --profile, --role-arn, or --web-identity")
		}
		if p.RoleARN != "" && !strings.HasPrefix(p.RoleARN, "arn:aws") {
			return fmt.Errorf("aws: --role-arn %q is not an IAM role ARN", p.RoleARN)
		}
	case "gcp":
		n := 0
		for _, v := range []string{p.KeyFile, p.Impersonate, p.WIFConfig} {
			if v != "" {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("gcp: set exactly one of --key-file, --impersonate, or --wif-config")
		}
		if p.Project == "" {
			return fmt.Errorf("gcp: --project is required (permissions are verified against it)")
		}
		for _, f := range []string{p.KeyFile, p.WIFConfig} {
			if f != "" && !filepath.IsAbs(f) {
				return fmt.Errorf("gcp: %q must be an absolute path", f)
			}
		}
	case "sim":
		if p.Endpoint != "" && !loopback(p.Endpoint) {
			return fmt.Errorf("sim: --endpoint must be a loopback URL (http://localhost:4566 or http://127.0.0.1:...), got %q", p.Endpoint)
		}
	default:
		return fmt.Errorf("unknown cloud %q (aws|gcp|sim)", p.Cloud)
	}
	return nil
}

func loopback(u string) bool {
	for _, pre := range []string{"http://localhost", "http://127.0.0.1", "http://[::1]", "https://localhost", "https://127.0.0.1"} {
		if strings.HasPrefix(u, pre) {
			return true
		}
	}
	return false
}
