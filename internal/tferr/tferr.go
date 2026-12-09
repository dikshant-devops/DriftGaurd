// Package tferr classifies errors returned by Terraform/Terragrunt so the rest
// of DriftGuard can react consistently: escalate to the user with an actionable
// message, or treat the error as an unexpected (possibly-a-bug) failure.
//
// This is the SINGLE place error-string matching lives. Previously the loop
// matched substrings inline, including the bare word "lock" — which also
// matches "block", "deadlock", and "clock". Matching is scoped here to avoid
// that class of false positive.
package tferr

import "strings"

// Class is a coarse category of tool failure.
type Class string

const (
	ClassAuth    Class = "auth"    // credentials missing, expired, or denied
	ClassBackend Class = "backend" // state backend not initialized / unreadable
	ClassLock    Class = "lock"    // state is locked by another operation
	ClassNetwork Class = "network" // connectivity/DNS/TLS failure
	ClassUnknown Class = "unknown" // unrecognized; treat as a potential bug
)

// classifiers is ordered: the first matching category wins. Lock is checked
// before auth because a lock message can incidentally contain "denied".
var classifiers = []struct {
	class   Class
	needles []string
}{
	{ClassLock, []string{
		"error acquiring the state lock",
		"state blob is already locked",
		"lock is held",
		"already locked",
		"conditionalcheckfailedexception",
	}},
	{ClassAuth, []string{
		"no valid credential",
		"nocredentialproviders",
		"could not find default credentials",
		"failed to refresh cached credentials",
		"access denied",
		"accessdenied",
		"unauthorized",
		"forbidden",
		"invalidclienttokenid",
		"expiredtoken",
		"token has expired",
		"credentials",
		"permission denied",
		"error configuring aws provider",
	}},
	{ClassBackend, []string{
		"error initializing the backend",
		"backend initialization required",
		"error loading state",
		"failed to get existing workspaces",
		"error configuring the backend",
		"backend configuration changed",
		`please run "terraform init"`,
		"please run \"terragrunt init\"",
		"bucket does not exist",
		"no such bucket",
	}},
	{ClassNetwork, []string{
		"dial tcp",
		"no such host",
		"connection refused",
		"i/o timeout",
		"tls handshake",
		"network is unreachable",
		"temporary failure in name resolution",
	}},
}

// Classify maps an error to a Class. A nil error is ClassUnknown.
func Classify(err error) Class {
	if err == nil {
		return ClassUnknown
	}
	s := strings.ToLower(err.Error())
	for _, c := range classifiers {
		for _, n := range c.needles {
			if strings.Contains(s, n) {
				return c.class
			}
		}
	}
	return ClassUnknown
}

// ShouldEscalate reports whether an error is one to surface to the user and stop
// on, rather than treat as an unexpected internal failure. Any recognized class
// escalates; unknown errors propagate so genuine bugs are not masked.
func ShouldEscalate(err error) bool {
	return Classify(err) != ClassUnknown
}

// Hint returns a short, actionable message for a recognized error, or "" when
// the error is unrecognized.
func Hint(err error) string {
	switch Classify(err) {
	case ClassAuth:
		return "cloud credentials are missing, expired, or denied — check your provider auth " +
			"(e.g. AWS_PROFILE, GOOGLE_APPLICATION_CREDENTIALS) and re-authenticate"
	case ClassBackend:
		return "the state backend could not be initialized or read — verify the backend " +
			"configuration and that you have access to it"
	case ClassLock:
		return "the state is locked by another operation — wait for it to finish or release the lock"
	case ClassNetwork:
		return "network error reaching the provider or state backend — check connectivity and retry"
	default:
		return ""
	}
}
