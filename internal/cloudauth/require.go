package cloudauth

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ErrNoProfile means no identity has been configured.
var ErrNoProfile = fmt.Errorf("no cloud identity configured: run 'driftguard auth aws ...' or 'driftguard auth gcp ...' first (DriftGuard requires a verified read-only identity to read state and plan)")

// RequireReadOnly loads the active profile, verifies it is read-only, records
// the verification, and returns the result. Any failure — no profile, the
// check could not run, or a write permission was found — is an error: callers
// must not plan without it.
func RequireReadOnly(ctx context.Context, v *Verifier) (Result, Profile, error) {
	st, err := Load()
	if err != nil {
		return Result{}, Profile{}, err
	}
	p, ok := st.ActiveProfile()
	if !ok {
		return Result{}, Profile{}, ErrNoProfile
	}
	res, err := v.Verify(ctx, p)
	if err != nil {
		return res, p, fmt.Errorf("verifying %s identity %q: %w", p.Cloud, p.Name, err)
	}
	if !res.ReadOnly {
		return res, p, NotReadOnlyError(res)
	}
	p.VerifiedAt, p.Principal = time.Now().UTC(), res.Principal
	st.Profiles[p.Name] = p
	if err := st.Save(); err != nil {
		return res, p, err
	}
	return res, p, nil
}

// NotReadOnlyError explains which write permissions were found.
func NotReadOnlyError(res Result) error {
	shown := res.Writable
	more := ""
	if len(shown) > 6 {
		more = fmt.Sprintf(" (+%d more)", len(shown)-6)
		shown = shown[:6]
	}
	fix := "attach only the AWS-managed ReadOnlyAccess policy (plus s3:GetObject on the state bucket) to this role"
	if res.Cloud == "gcp" {
		fix = "grant only roles/viewer (plus roles/storage.objectViewer on the state bucket) to this service account"
	}
	return fmt.Errorf("identity %s is NOT read-only — it can %s%s; refusing to run. Fix: %s",
		res.Principal, strings.Join(shown, ", "), more, fix)
}
