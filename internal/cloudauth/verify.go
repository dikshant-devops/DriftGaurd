package cloudauth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// AWSWriteActions are sampled to prove an AWS identity cannot mutate
// infrastructure. Any "allowed" decision fails the read-only check.
var AWSWriteActions = []string{
	"ec2:RunInstances", "ec2:TerminateInstances", "ec2:CreateSecurityGroup", "ec2:AuthorizeSecurityGroupIngress",
	"ec2:CreateVpc", "ec2:DeleteVpc", "iam:CreateUser", "iam:CreateRole", "iam:AttachRolePolicy", "iam:PutRolePolicy",
	"iam:PassRole", "iam:CreateAccessKey", "s3:CreateBucket", "s3:DeleteBucket", "s3:PutBucketPolicy", "s3:PutObject",
	"s3:DeleteObject", "dynamodb:PutItem", "dynamodb:DeleteItem", "rds:CreateDBInstance", "rds:DeleteDBInstance",
	"lambda:UpdateFunctionCode", "lambda:CreateFunction", "kms:ScheduleKeyDeletion", "cloudformation:DeleteStack",
	"eks:DeleteCluster", "route53:ChangeResourceRecordSets", "organizations:LeaveOrganization",
}

// GCPWritePermissions are tested on the project; any granted one fails the check.
var GCPWritePermissions = []string{
	"compute.instances.create", "compute.instances.delete", "compute.firewalls.create", "compute.networks.delete",
	"iam.serviceAccounts.create", "iam.serviceAccountKeys.create", "iam.roles.create",
	"resourcemanager.projects.setIamPolicy", "storage.buckets.create", "storage.buckets.delete",
	"container.clusters.create", "container.clusters.delete", "cloudsql.instances.delete", "run.services.create",
	"cloudfunctions.functions.create", "dns.changes.create", "secretmanager.versions.add",
}

// Result is the outcome of a read-only verification.
type Result struct {
	Cloud     string
	Principal string
	ReadOnly  bool
	Writable  []string          // write actions/permissions the identity HAS (violations)
	Warnings  []string          // e.g. cannot read the state bucket
	Set       map[string]string // credential env vars children must see
}

// Verifier performs the checks. Zero-value fields use the real CLI/HTTP
// endpoints; tests inject fakes.
type Verifier struct {
	Exec       Exec
	HTTP       *http.Client
	CRMBase    string // https://cloudresourcemanager.googleapis.com
	StorageAPI string // https://storage.googleapis.com
	Environ    []string
}

// NewVerifier returns a verifier wired to the real CLIs and APIs (refused offline).
func NewVerifier() (*Verifier, error) {
	x, err := NewExec()
	if err != nil {
		return nil, err
	}
	return &Verifier{
		Exec:       x,
		HTTP:       &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}},
		CRMBase:    "https://cloudresourcemanager.googleapis.com",
		StorageAPI: "https://storage.googleapis.com",
		Environ:    os.Environ(),
	}, nil
}

// Verify proves p is read-only. It returns an error when the check cannot be
// completed (which callers must treat as NOT read-only).
func (v *Verifier) Verify(ctx context.Context, p Profile) (Result, error) {
	if err := p.Validate(); err != nil {
		return Result{}, err
	}
	switch p.Cloud {
	case "aws":
		return v.verifyAWS(ctx, p)
	case "sim":
		return verifySim(p)
	default:
		return v.verifyGCP(ctx, p)
	}
}

// credentialVar reports whether an env var carries or selects cloud credentials.
func credentialVar(k string) bool {
	switch k {
	case "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE",
		"AWS_EC2_METADATA_DISABLED", "CLOUDSDK_CONFIG", "CLOUDSDK_CORE_DISABLE_PROMPTS":
		return false
	}
	for _, p := range []string{"AWS_", "GOOGLE_", "GCLOUD_", "CLOUDSDK_AUTH_", "CLOUDSDK_CORE_ACCOUNT", "ARM_", "AZURE_"} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// Scrub removes every credential-selecting variable from environ.
func Scrub(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if !credentialVar(k) {
			out = append(out, kv)
		}
	}
	return out
}

func withSet(base []string, set map[string]string) []string {
	out := append([]string{}, base...)
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+set[k])
	}
	return out
}

func getenv(environ []string, k string) string {
	for _, kv := range environ {
		if strings.HasPrefix(kv, k+"=") {
			return kv[len(k)+1:]
		}
	}
	return ""
}

func (v *Verifier) verifyAWS(ctx context.Context, p Profile) (Result, error) {
	res := Result{Cloud: "aws", Set: map[string]string{}}
	base := Scrub(v.Environ)
	if p.Region != "" {
		res.Set["AWS_REGION"] = p.Region
	}
	switch {
	case p.WebIdentity:
		for _, k := range []string{"AWS_ROLE_ARN", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_SESSION_NAME"} {
			if val := getenv(v.Environ, k); val != "" {
				res.Set[k] = val
			}
		}
		if p.RoleARN != "" {
			res.Set["AWS_ROLE_ARN"] = p.RoleARN
		}
		if res.Set["AWS_ROLE_ARN"] == "" || res.Set["AWS_WEB_IDENTITY_TOKEN_FILE"] == "" {
			return res, fmt.Errorf("aws --web-identity needs AWS_ROLE_ARN and AWS_WEB_IDENTITY_TOKEN_FILE (set by your CI's OIDC step)")
		}
	case p.RoleARN != "":
		// Assume the read-only role using the caller's normal credentials
		// (optionally a named source profile); children get only the short-lived
		// role credentials.
		src := v.Environ
		if p.AWSProfile != "" {
			src = withSet(Scrub(v.Environ), map[string]string{"AWS_PROFILE": p.AWSProfile})
		}
		args := []string{"sts", "assume-role", "--role-arn", p.RoleARN, "--role-session-name", "driftguard-readonly", "--duration-seconds", "3600", "--output", "json"}
		if p.ExternalID != "" {
			args = append(args, "--external-id", p.ExternalID)
		}
		out, err := v.Exec.Run(ctx, src, "aws", args...)
		if err != nil {
			return res, err
		}
		var ar struct {
			Credentials struct{ AccessKeyId, SecretAccessKey, SessionToken string }
		}
		if err := json.Unmarshal(out, &ar); err != nil || ar.Credentials.AccessKeyId == "" {
			return res, fmt.Errorf("aws sts assume-role: unexpected output")
		}
		res.Set["AWS_ACCESS_KEY_ID"] = ar.Credentials.AccessKeyId
		res.Set["AWS_SECRET_ACCESS_KEY"] = ar.Credentials.SecretAccessKey
		res.Set["AWS_SESSION_TOKEN"] = ar.Credentials.SessionToken
	default:
		res.Set["AWS_PROFILE"] = p.AWSProfile
		res.Set["AWS_SDK_LOAD_CONFIG"] = "1"
	}
	env := withSet(base, res.Set)

	out, err := v.Exec.Run(ctx, env, "aws", "sts", "get-caller-identity", "--output", "json")
	if err != nil {
		return res, err
	}
	var id struct{ Arn, Account string }
	if err := json.Unmarshal(out, &id); err != nil || id.Arn == "" {
		return res, fmt.Errorf("aws sts get-caller-identity: unexpected output")
	}
	res.Principal = id.Arn
	source := id.Arn
	if parts := strings.Split(id.Arn, ":"); len(parts) == 6 && strings.HasPrefix(parts[5], "assumed-role/") {
		roleName := strings.Split(strings.TrimPrefix(parts[5], "assumed-role/"), "/")[0]
		out, err := v.Exec.Run(ctx, env, "aws", "iam", "get-role", "--role-name", roleName, "--output", "json")
		if err != nil {
			return res, fmt.Errorf("resolving role for %s (needs iam:GetRole, included in ReadOnlyAccess): %w", id.Arn, err)
		}
		var gr struct{ Role struct{ Arn string } }
		if err := json.Unmarshal(out, &gr); err != nil || gr.Role.Arn == "" {
			return res, fmt.Errorf("aws iam get-role: unexpected output")
		}
		source = gr.Role.Arn
	}

	allowed, err := v.simulate(ctx, env, source, AWSWriteActions, nil)
	if err != nil {
		return res, fmt.Errorf("IAM policy simulation failed (the identity needs iam:SimulatePrincipalPolicy, included in ReadOnlyAccess; DriftGuard will not run unverified): %w", err)
	}
	res.Writable = append(res.Writable, allowed...)
	if p.StateBucket != "" {
		obj := "arn:aws:s3:::" + p.StateBucket + "/*"
		bAllowed, err := v.simulate(ctx, env, source, []string{"s3:PutObject", "s3:DeleteObject"}, []string{obj})
		if err != nil {
			return res, err
		}
		for _, a := range bAllowed {
			res.Writable = append(res.Writable, a+" on state bucket "+p.StateBucket)
		}
		if read, err := v.simulate(ctx, env, source, []string{"s3:GetObject"}, []string{obj}); err == nil && len(read) == 0 {
			res.Warnings = append(res.Warnings, "identity cannot s3:GetObject on state bucket "+p.StateBucket+"; plans will fail to read state")
		}
	}
	res.ReadOnly = len(res.Writable) == 0
	return res, nil
}

func (v *Verifier) simulate(ctx context.Context, env []string, source string, actions, resources []string) ([]string, error) {
	args := []string{"iam", "simulate-principal-policy", "--policy-source-arn", source, "--output", "json", "--action-names"}
	args = append(args, actions...)
	if len(resources) > 0 {
		args = append(args, "--resource-arns")
		args = append(args, resources...)
	}
	out, err := v.Exec.Run(ctx, env, "aws", args...)
	if err != nil {
		return nil, err
	}
	var sim struct {
		EvaluationResults []struct {
			EvalActionName string
			EvalDecision   string
		}
	}
	if err := json.Unmarshal(out, &sim); err != nil {
		return nil, fmt.Errorf("aws iam simulate-principal-policy: unexpected output")
	}
	if len(sim.EvaluationResults) == 0 {
		return nil, fmt.Errorf("aws iam simulate-principal-policy returned no results")
	}
	var allowed []string
	for _, r := range sim.EvaluationResults {
		if strings.EqualFold(r.EvalDecision, "allowed") {
			allowed = append(allowed, r.EvalActionName)
		}
	}
	return allowed, nil
}

func (v *Verifier) verifyGCP(ctx context.Context, p Profile) (Result, error) {
	res := Result{Cloud: "gcp", Set: map[string]string{"GOOGLE_PROJECT": p.Project, "CLOUDSDK_CORE_PROJECT": p.Project}}
	base := Scrub(v.Environ)
	switch {
	case p.KeyFile != "":
		res.Set["GOOGLE_APPLICATION_CREDENTIALS"] = p.KeyFile
		res.Set["CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE"] = p.KeyFile
		res.Principal = keyFileEmail(p.KeyFile)
	case p.WIFConfig != "":
		res.Set["GOOGLE_APPLICATION_CREDENTIALS"] = p.WIFConfig
		res.Set["CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE"] = p.WIFConfig
		res.Principal = "workload identity federation (" + p.WIFConfig + ")"
	default:
		res.Set["GOOGLE_IMPERSONATE_SERVICE_ACCOUNT"] = p.Impersonate
		res.Set["CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT"] = p.Impersonate
		res.Principal = p.Impersonate
	}
	env := withSet(base, res.Set)
	out, err := v.Exec.Run(ctx, env, "gcloud", "auth", "print-access-token")
	if err != nil {
		return res, err
	}
	token := strings.TrimSpace(string(out))
	if token == "" {
		return res, fmt.Errorf("gcloud auth print-access-token returned no token")
	}

	granted, err := v.gcpTest(ctx, token, http.MethodPost,
		v.CRMBase+"/v1/projects/"+url.PathEscape(p.Project)+":testIamPermissions",
		map[string]any{"permissions": GCPWritePermissions})
	if err != nil {
		return res, fmt.Errorf("testIamPermissions on project %s failed; DriftGuard will not run unverified: %w", p.Project, err)
	}
	res.Writable = append(res.Writable, granted...)
	if p.StateBucket != "" {
		q := url.Values{}
		for _, perm := range []string{"storage.objects.create", "storage.objects.delete", "storage.objects.get"} {
			q.Add("permissions", perm)
		}
		got, err := v.gcpTest(ctx, token, http.MethodGet,
			v.StorageAPI+"/storage/v1/b/"+url.PathEscape(p.StateBucket)+"/iam/testPermissions?"+q.Encode(), nil)
		if err != nil {
			return res, err
		}
		canRead := false
		for _, g := range got {
			if g == "storage.objects.get" {
				canRead = true
				continue
			}
			res.Writable = append(res.Writable, g+" on state bucket "+p.StateBucket)
		}
		if !canRead {
			res.Warnings = append(res.Warnings, "identity cannot read objects in state bucket "+p.StateBucket+"; plans will fail to read state")
		}
	}
	res.ReadOnly = len(res.Writable) == 0
	return res, nil
}

func (v *Verifier) gcpTest(ctx context.Context, token, method, u string, body any) ([]string, error) {
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := v.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out struct {
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Permissions, nil
}

// keyFileEmail reads only the client_email field from a service-account key
// file (the private key is never retained).
func keyFileEmail(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "service account key (" + path + ")"
	}
	var k struct {
		ClientEmail string `json:"client_email"`
	}
	_ = json.Unmarshal(b, &k)
	if k.ClientEmail == "" {
		return "service account key (" + path + ")"
	}
	return k.ClientEmail
}

// ApplyToProcess makes the verified identity the ONLY credentials visible to
// child processes (terraform/terragrunt): every other credential-selecting
// variable is unset, then the verified ones are set.
func (r Result) ApplyToProcess() error {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if credentialVar(k) {
			if err := os.Unsetenv(k); err != nil {
				return err
			}
		}
	}
	for k, val := range r.Set {
		if err := os.Setenv(k, val); err != nil {
			return err
		}
	}
	return nil
}

// verifySim is the local simulation identity: instead of proving a cloud
// identity read-only, it removes every route to a real cloud. All credential
// variables are scrubbed (ApplyToProcess), AWS/GCP config files and instance
// metadata are disabled, and the only optional endpoint is a loopback emulator
// using its public throwaway test keys. A provider that needs real credentials
// therefore fails instead of reaching a cloud.
func verifySim(p Profile) (Result, error) {
	gcloudDir := filepath.Join(os.TempDir(), "driftguard-sim-gcloud")
	if err := os.MkdirAll(gcloudDir, 0o700); err != nil {
		return Result{}, err
	}
	set := map[string]string{
		"AWS_CONFIG_FILE":             os.DevNull,
		"AWS_SHARED_CREDENTIALS_FILE": os.DevNull,
		"AWS_EC2_METADATA_DISABLED":   "true",
		"CLOUDSDK_CONFIG":             gcloudDir,
		"GCE_METADATA_HOST":           "127.0.0.1:9",
		"GCE_METADATA_IP":             "127.0.0.1:9",
	}
	principal := "local simulator (no cloud credentials)"
	if p.Endpoint != "" {
		set["AWS_ENDPOINT_URL"] = p.Endpoint
		set["AWS_ACCESS_KEY_ID"] = "test"
		set["AWS_SECRET_ACCESS_KEY"] = "test"
		set["AWS_REGION"] = "us-east-1"
		principal = "local emulator at " + p.Endpoint + " (test keys only)"
	}
	return Result{Cloud: "sim", Principal: principal, ReadOnly: true, Set: set}, nil
}
