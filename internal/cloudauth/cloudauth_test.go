package cloudauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/sandbox/memhttp"
)

const denyAll = `{"EvaluationResults":[{"EvalActionName":"ec2:RunInstances","EvalDecision":"implicitDeny"},{"EvalActionName":"s3:PutObject","EvalDecision":"explicitDeny"}]}`

func TestCheckArgsAllowlist(t *testing.T) {
	bad := [][]string{
		{"aws", "s3", "rm", "s3://b/k"}, {"aws", "ec2", "run-instances"}, {"aws", "sts"},
		{"aws", "iam", "create-user"}, {"gcloud", "compute", "instances", "create"},
		{"gcloud", "auth", "login"}, {"terraform", "apply"}, {"sh", "-c", "aws s3 rm"},
	}
	for _, c := range bad {
		if err := CheckArgs(c[0], c[1:]); err == nil {
			t.Errorf("allowlist accepted %v", c)
		}
	}
	for _, c := range [][]string{{"aws", "sts", "get-caller-identity"}, {"aws", "iam", "simulate-principal-policy", "--policy-source-arn", "x"}, {"gcloud", "auth", "print-access-token"}} {
		if err := CheckArgs(c[0], c[1:]); err != nil {
			t.Errorf("allowlist rejected %v: %v", c, err)
		}
	}
	if _, err := NewExec(); err == nil {
		t.Error("NewExec must refuse offline")
	}
	if _, err := NewVerifier(); err == nil {
		t.Error("NewVerifier must refuse offline")
	}
}

func TestAWSProfileReadOnlyAndScrubbed(t *testing.T) {
	fx := &FakeExec{Out: map[string]string{
		"aws sts get-caller-identity":       `{"Arn":"arn:aws:iam::111122223333:user/drift-ro","Account":"111122223333"}`,
		"aws iam simulate-principal-policy": denyAll,
	}}
	v := &Verifier{Exec: fx, Environ: []string{"PATH=/usr/bin", "AWS_ACCESS_KEY_ID=AKIAADMINKEY", "GOOGLE_APPLICATION_CREDENTIALS=/admin.json"}}
	res, err := v.Verify(context.Background(), Profile{Name: "ro", Cloud: "aws", AWSProfile: "drift-ro", StateBucket: "tfstate"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.ReadOnly || res.Principal != "arn:aws:iam::111122223333:user/drift-ro" || res.Set["AWS_PROFILE"] != "drift-ro" {
		t.Fatalf("result = %+v", res)
	}
	for _, env := range fx.Envs {
		joined := strings.Join(env, " ")
		if strings.Contains(joined, "AKIAADMINKEY") || strings.Contains(joined, "/admin.json") {
			t.Fatalf("ambient credentials leaked into the check: %v", env)
		}
	}
	sawBucket := false
	for _, c := range fx.Calls {
		if strings.Contains(c, "arn:aws:s3:::tfstate/*") {
			sawBucket = true
		}
	}
	if !sawBucket {
		t.Errorf("state bucket write access must be simulated: %v", fx.Calls)
	}
}

func TestAWSWritableRoleIsRejected(t *testing.T) {
	fx := &FakeExec{Out: map[string]string{
		"aws sts assume-role":               `{"Credentials":{"AccessKeyId":"ASIATEMP","SecretAccessKey":"s","SessionToken":"t"}}`,
		"aws sts get-caller-identity":       `{"Arn":"arn:aws:sts::111122223333:assumed-role/Admin/driftguard-readonly"}`,
		"aws iam get-role":                  `{"Role":{"Arn":"arn:aws:iam::111122223333:role/Admin"}}`,
		"aws iam simulate-principal-policy": `{"EvaluationResults":[{"EvalActionName":"ec2:RunInstances","EvalDecision":"allowed"},{"EvalActionName":"iam:CreateUser","EvalDecision":"implicitDeny"}]}`,
	}}
	v := &Verifier{Exec: fx}
	res, err := v.Verify(context.Background(), Profile{Name: "x", Cloud: "aws", RoleARN: "arn:aws:iam::111122223333:role/Admin"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ReadOnly || len(res.Writable) == 0 || res.Writable[0] != "ec2:RunInstances" {
		t.Fatalf("admin role must not pass: %+v", res)
	}
	if res.Set["AWS_ACCESS_KEY_ID"] != "ASIATEMP" {
		t.Errorf("children should get only the assumed-role credentials: %+v", res.Set)
	}
	if !strings.Contains(NotReadOnlyError(res).Error(), "ReadOnlyAccess") {
		t.Error("rejection should explain the fix")
	}
	simulatedRole := false
	for _, c := range fx.Calls {
		if strings.Contains(c, "--policy-source-arn arn:aws:iam::111122223333:role/Admin") {
			simulatedRole = true
		}
	}
	if !simulatedRole {
		t.Errorf("assumed-role session must be simulated as its role ARN: %v", fx.Calls)
	}
}

func TestAWSSimulationFailureIsAnError(t *testing.T) {
	fx := &FakeExec{
		Out: map[string]string{"aws sts get-caller-identity": `{"Arn":"arn:aws:iam::1:user/u"}`},
		Err: map[string]error{"aws iam simulate-principal-policy": errors.New("AccessDenied")},
	}
	if _, err := (&Verifier{Exec: fx}).Verify(context.Background(), Profile{Name: "u", Cloud: "aws", AWSProfile: "u"}); err == nil {
		t.Fatal("an unverifiable identity must be refused, not assumed read-only")
	}
}

func gcpServer(t *testing.T, projectGranted, bucketGranted []string) *memhttp.Server {
	t.Helper()
	return memhttp.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ya29.token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var granted []string
		switch {
		case strings.HasSuffix(r.URL.Path, ":testIamPermissions"):
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), "compute.instances.create") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			granted = projectGranted
		case strings.HasSuffix(r.URL.Path, "/iam/testPermissions"):
			granted = bucketGranted
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"permissions": granted})
	}))
}

func TestGCPReadOnlyAndWritable(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "sa.json")
	if err := os.WriteFile(key, []byte(`{"type":"service_account","client_email":"drift-ro@p.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fx := &FakeExec{Out: map[string]string{"gcloud auth print-access-token": "ya29.token\n"}}
	srv := gcpServer(t, nil, []string{"storage.objects.get"})
	v := &Verifier{Exec: fx, HTTP: srv.Client(), CRMBase: srv.URL, StorageAPI: srv.URL}
	p := Profile{Name: "g", Cloud: "gcp", KeyFile: key, Project: "acme-prod", StateBucket: "acme-tfstate"}
	res, err := v.Verify(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if !res.ReadOnly || res.Principal != "drift-ro@p.iam.gserviceaccount.com" || res.Set["GOOGLE_APPLICATION_CREDENTIALS"] != key {
		t.Fatalf("result = %+v", res)
	}

	srv = gcpServer(t, []string{"compute.instances.create"}, []string{"storage.objects.get", "storage.objects.create"})
	v = &Verifier{Exec: fx, HTTP: srv.Client(), CRMBase: srv.URL, StorageAPI: srv.URL}
	res, err = v.Verify(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if res.ReadOnly || len(res.Writable) != 2 {
		t.Fatalf("writable service account must be rejected: %+v", res)
	}
}

func TestStorePermissionsAndRequire(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, _, err := RequireReadOnly(context.Background(), &Verifier{Exec: &FakeExec{}}); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("want ErrNoProfile, got %v", err)
	}
	st := &Store{Active: "ro", Profiles: map[string]Profile{"ro": {Name: "ro", Cloud: "aws", AWSProfile: "drift-ro"}}}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	p, _ := Path()
	info, _ := os.Stat(p)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("auth.json mode = %o, want 600", info.Mode().Perm())
	}
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), "AKIA") {
		t.Errorf("auth.json must hold references only: %s", b)
	}
	fx := &FakeExec{Out: map[string]string{
		"aws sts get-caller-identity":       `{"Arn":"arn:aws:iam::1:user/drift-ro"}`,
		"aws iam simulate-principal-policy": denyAll,
	}}
	if _, prof, err := RequireReadOnly(context.Background(), &Verifier{Exec: fx}); err != nil || prof.Name != "ro" {
		t.Fatalf("RequireReadOnly: %v", err)
	}
	if st2, _ := Load(); st2.Profiles["ro"].VerifiedAt.IsZero() {
		t.Error("successful verification should be recorded")
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Error("world-readable auth.json must be refused")
	}
}

func TestProfileValidate(t *testing.T) {
	bad := []Profile{
		{Cloud: "aws"},
		{Cloud: "aws", RoleARN: "not-an-arn"},
		{Cloud: "gcp", KeyFile: "/k.json"},
		{Cloud: "gcp", Project: "p"},
		{Cloud: "gcp", Project: "p", KeyFile: "rel.json"},
		{Cloud: "azure"},
	}
	for _, p := range bad {
		if err := p.Validate(); err == nil {
			t.Errorf("Validate accepted %+v", p)
		}
	}
}

func TestApplyToProcessIsolatesIdentity(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "admin-secret")
	t.Setenv("GOOGLE_CREDENTIALS", "{}")
	res := Result{Set: map[string]string{"AWS_PROFILE": "drift-ro"}}
	if err := res.ApplyToProcess(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Unsetenv("AWS_PROFILE") })
	if os.Getenv("AWS_SECRET_ACCESS_KEY") != "" || os.Getenv("GOOGLE_CREDENTIALS") != "" || os.Getenv("AWS_PROFILE") != "drift-ro" {
		t.Fatal("child processes must see only the verified identity")
	}
}

func TestSimIdentityRemovesCloudAccess(t *testing.T) {
	res, err := (&Verifier{}).Verify(context.Background(), Profile{Name: "sim", Cloud: "sim"})
	if err != nil || !res.ReadOnly || res.Set["AWS_SHARED_CREDENTIALS_FILE"] != os.DevNull || res.Set["AWS_EC2_METADATA_DISABLED"] != "true" {
		t.Fatalf("sim result = %+v, %v", res, err)
	}
	if _, ok := res.Set["AWS_ACCESS_KEY_ID"]; ok {
		t.Error("plain sim must not set any access key")
	}
	if err := (Profile{Cloud: "sim", Endpoint: "https://sts.amazonaws.com"}).Validate(); err == nil {
		t.Error("sim endpoint must be loopback only")
	}
	res, err = (&Verifier{}).Verify(context.Background(), Profile{Name: "ls", Cloud: "sim", Endpoint: "http://localhost:4566"})
	if err != nil || res.Set["AWS_ENDPOINT_URL"] != "http://localhost:4566" || res.Set["AWS_ACCESS_KEY_ID"] != "test" {
		t.Fatalf("emulator sim = %+v, %v", res, err)
	}
}
