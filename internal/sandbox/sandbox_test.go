package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) { Main(m) }

const box = "/tmp/dg-sb"

func goodEnv() map[string]string {
	return map[string]string{
		"DRIFTGUARD_SANDBOX":          "1",
		"DRIFTGUARD_OFFLINE":          "1",
		"DRIFTGUARD_SANDBOX_DIR":      box,
		"HOME":                        box + "/home",
		"XDG_CONFIG_HOME":             box + "/xdg",
		"CLOUDSDK_CONFIG":             box + "/gcloud",
		"AWS_CONFIG_FILE":             os.DevNull,
		"AWS_SHARED_CREDENTIALS_FILE": os.DevNull,
		"AWS_EC2_METADATA_DISABLED":   "true",
		"PATH":                        box + "/bin:/usr/bin",
	}
}

func run(env map[string]string, look func(string) (string, error), marker bool) error {
	var environ []string
	for k, v := range env {
		environ = append(environ, k+"="+v)
	}
	return verify(environ, func(k string) string { return env[k] }, look,
		func(p string) bool { return marker && p == filepath.Join(env["HOME"], MarkerFile) })
}

func stubLook(tool string) (string, error) { return box + "/bin/" + tool, nil }

func TestVerifyAcceptsSandbox(t *testing.T) {
	if err := run(goodEnv(), stubLook, true); err != nil {
		t.Fatalf("sandbox env rejected: %v", err)
	}
}

func TestVerifyRejectsLeaks(t *testing.T) {
	cases := map[string]func(env map[string]string) (look func(string) (string, error), marker bool){
		"not started by script": func(e map[string]string) (func(string) (string, error), bool) {
			delete(e, "DRIFTGUARD_SANDBOX")
			return stubLook, true
		},
		"real HOME": func(e map[string]string) (func(string) (string, error), bool) {
			e["HOME"] = "/Users/someone"
			return stubLook, true
		},
		"no marker": func(e map[string]string) (func(string) (string, error), bool) { return stubLook, false },
		"real gcloud config": func(e map[string]string) (func(string) (string, error), bool) {
			e["CLOUDSDK_CONFIG"] = "/Users/someone/.config/gcloud"
			return stubLook, true
		},
		"aws credentials file": func(e map[string]string) (func(string) (string, error), bool) {
			e["AWS_SHARED_CREDENTIALS_FILE"] = "/Users/someone/.aws/credentials"
			return stubLook, true
		},
		"AWS_PROFILE": func(e map[string]string) (func(string) (string, error), bool) {
			e["AWS_PROFILE"] = "prod"
			return stubLook, true
		},
		"gcp key": func(e map[string]string) (func(string) (string, error), bool) {
			e["GOOGLE_APPLICATION_CREDENTIALS"] = "/k.json"
			return stubLook, true
		},
		"llm key": func(e map[string]string) (func(string) (string, error), bool) {
			e["ANTHROPIC_API_KEY"] = "sk-ant-x"
			return stubLook, true
		},
		"github token": func(e map[string]string) (func(string) (string, error), bool) {
			e["GITHUB_TOKEN"] = "ghp_x"
			return stubLook, true
		},
		"real aws binary": func(e map[string]string) (func(string) (string, error), bool) {
			return func(tool string) (string, error) {
				if tool == "aws" {
					return "/opt/homebrew/bin/aws", nil
				}
				return "", errors.New("not found")
			}, true
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			env := goodEnv()
			look, marker := mutate(env)
			if err := run(env, look, marker); err == nil {
				t.Fatal("leak was not detected")
			}
		})
	}
}

func TestWithin(t *testing.T) {
	if !within(box, box+"/home") || within(box, "/tmp/dg-sb-other/home") || within(box, "/tmp") || within(box, "") {
		t.Fatal("within() boundary checks failed")
	}
}

// TestEveryTestPackageIsSandboxed guarantees no test package can opt out: each
// directory under internal/ and cmd/ (at any depth) that has tests must route
// TestMain through sandbox.Main, and no test may open a real socket — HTTP
// tests use internal/sandbox/memhttp instead of httptest servers.
func TestEveryTestPackageIsSandboxed(t *testing.T) {
	forbidden := []string{"httptest.NewServer", "httptest.NewTLSServer", "httptest.NewUnstartedServer", "net.Listen(", "net.Dial("}
	var missing, sockets []string
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(dir string, d os.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			tests, _ := filepath.Glob(filepath.Join(dir, "*_test.go"))
			if len(tests) == 0 {
				return nil
			}
			ok := false
			for _, f := range tests {
				b, err := os.ReadFile(f)
				if err != nil {
					continue
				}
				src := string(b)
				if strings.Contains(src, "func TestMain(m *testing.M)") &&
					(strings.Contains(src, "sandbox.Main(m)") || (d.Name() == "sandbox" && strings.Contains(src, "{ Main(m) }"))) {
					ok = true
				}
				if filepath.Base(f) == "sandbox_test.go" && d.Name() == "sandbox" {
					continue // this file names the forbidden patterns itself
				}
				for _, pat := range forbidden {
					if strings.Contains(src, pat) {
						sockets = append(sockets, f+": "+pat)
					}
				}
			}
			if !ok {
				missing = append(missing, dir)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", root, err)
		}
	}
	if len(missing) > 0 {
		t.Errorf("test packages without `func TestMain(m *testing.M) { sandbox.Main(m) }`:\n  %s", strings.Join(missing, "\n  "))
	}
	if len(sockets) > 0 {
		t.Errorf("tests must not open sockets (use internal/sandbox/memhttp):\n  %s", strings.Join(sockets, "\n  "))
	}
}
