package assist

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/backup"
	"driftguard/internal/detect"
	"driftguard/internal/drift"
	"driftguard/internal/inventory"
	"driftguard/internal/llm"
	"driftguard/internal/repograph"
)

// stubModel is an offline Provider+Completer returning a canned reply.
type stubModel struct {
	reply   string
	prompts []string
}

func (s *stubModel) Name() string { return "stub" }
func (s *stubModel) Suggest(context.Context, llm.Request) (llm.Suggestion, error) {
	return llm.Suggestion{}, errors.New("unused")
}
func (s *stubModel) Complete(_ context.Context, r llm.Request) (string, error) {
	s.prompts = append(s.prompts, r.Prompt)
	return s.reply, nil
}

func fixture(t *testing.T) (string, *repograph.Graph) {
	t.Helper()
	src := filepath.Join("..", "..", "testdata", "repos", "tf-multienv")
	root := t.TempDir()
	_ = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0o755)
		}
		b, _ := os.ReadFile(p)
		return os.WriteFile(filepath.Join(root, rel), b, 0o644)
	})
	res, _ := detect.Detect(root, nil)
	g, _ := repograph.Build(root, inventory.Build(root, res))
	return root, g
}

// sharedDrift: prod's var.size is shared by two modules, so deterministic
// codify refuses — exactly the case handed to the model.
func sharedDrift() []drift.Finding {
	return []drift.Finding{{
		Unit: "environments/prod", Address: "module.app.aws_instance.this", Module: "module.app",
		Type: "aws_instance", Name: "this", Kind: drift.KindUpdate,
		Before:    map[string]any{"instance_type": "m5.xlarge", "user_data": "secret-boot"},
		After:     map[string]any{"instance_type": "m5.large", "user_data": "old-boot"},
		Sensitive: map[string]bool{"user_data": true},
	}}
}

const goodReply = "```json\n" + `{"explanation":"give module.app its own size","edits":[{"file":"environments/prod/main.tf","find":"  instance_type = var.size\n  name          = \"prod-app\"","replace":"  instance_type = \"m5.xlarge\"\n  name          = \"prod-app\""}]}` + "\n```"

func TestRunKeepsEditThatConverges(t *testing.T) {
	root, g := fixture(t)
	bk, _ := backup.NewSet(root)
	m := &stubModel{reply: goodReply}
	res := Run(context.Background(), RunOptions{
		Client: &llm.Client{P: m, Budget: &llm.Budget{Limit: 50000}}, Graph: g, Root: root,
		Unit: "environments/prod", Findings: sharedDrift(), Backup: bk,
		Gate:   func(context.Context) (int, error) { return 0, nil },
		Replan: func(context.Context) (int, bool, error) { return 0, true, nil },
	})
	if !res.Applied || !res.Converged || res.Diff == "" {
		t.Fatalf("result = %+v", res)
	}
	main, _ := os.ReadFile(filepath.Join(root, "environments", "prod", "main.tf"))
	if !strings.Contains(string(main), `instance_type = "m5.xlarge"`) || !strings.Contains(string(main), "module \"worker\"") {
		t.Fatalf("edit not applied correctly:\n%s", main)
	}
	// Token efficiency + redaction of the context pack.
	p := m.prompts[0]
	if strings.Contains(p, "secret-boot") || strings.Contains(p, "old-boot") {
		t.Errorf("sensitive value leaked into the prompt:\n%s", p)
	}
	if !strings.Contains(p, "<- tfvars size") || !strings.Contains(p, "shared") || len(p) > 12100 {
		t.Errorf("pack should carry provenance hops compactly (len %d):\n%s", len(p), p)
	}
}

func TestRunRollsBackOnGateOrNoProgress(t *testing.T) {
	for name, opts := range map[string]RunOptions{
		"lint gate": {Gate: func(context.Context) (int, error) { return 1, nil }, Replan: func(context.Context) (int, bool, error) { return 0, true, nil }},
		"invalid":   {Replan: func(context.Context) (int, bool, error) { return 0, false, nil }},
		"no gain":   {Replan: func(context.Context) (int, bool, error) { return 1, true, nil }},
	} {
		t.Run(name, func(t *testing.T) {
			root, g := fixture(t)
			orig, _ := os.ReadFile(filepath.Join(root, "environments", "prod", "main.tf"))
			opts.Client = &llm.Client{P: &stubModel{reply: goodReply}}
			opts.Graph, opts.Root, opts.Unit, opts.Findings = g, root, "environments/prod", sharedDrift()
			res := Run(context.Background(), opts)
			if res.Applied || res.Reason == "" {
				t.Fatalf("edit must be rejected: %+v", res)
			}
			after, _ := os.ReadFile(filepath.Join(root, "environments", "prod", "main.tf"))
			if string(after) != string(orig) {
				t.Fatal("rollback did not restore the file byte-for-byte")
			}
		})
	}
}

func TestStageAndPathSafety(t *testing.T) {
	root, _ := fixture(t)
	bad := []string{"../etc/passwd", "/abs/main.tf", ".terraform/modules/x.tf", ".driftguard/graph.json",
		"environments/dev/terraform.tfstate", "environments/dev/.terraform.lock.hcl", "scripts/install.sh", ".git/config"}
	for _, f := range bad {
		if _, err := CheckPath(root, f); err == nil {
			t.Errorf("CheckPath accepted %q", f)
		}
	}
	if _, err := Stage(root, Proposal{Edits: []Edit{{File: "environments/dev/main.tf", Find: "nope", Replace: "x"}}}); err == nil {
		t.Error("a find that does not match must be rejected")
	}
	if _, err := Stage(root, Proposal{Edits: []Edit{{File: "modules/app/main.tf", Find: "type", Replace: "x"}}}); err == nil {
		t.Error("an ambiguous find must be rejected")
	}
	if _, err := ParseProposal(`{"edits":[` + strings.Repeat(`{"file":"a.tf","find":"a","replace":"b"},`, MaxEdits) + `{"file":"a.tf","find":"a","replace":"b"}]}`); err == nil {
		t.Error("oversized proposals must be rejected")
	}
}

func TestBudgetAndCache(t *testing.T) {
	m := &stubModel{reply: "ok"}
	dir := t.TempDir()
	c := &llm.Client{P: m, Budget: &llm.Budget{Limit: 5000}, CacheDir: dir}
	req := llm.Request{System: "s", Prompt: "p", MaxTokens: 4000}
	if _, err := c.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Complete(context.Background(), req); err != nil || c.Hits != 1 || len(m.prompts) != 1 {
		t.Fatalf("identical request must be served from cache (hits=%d calls=%d err=%v)", c.Hits, len(m.prompts), err)
	}
	if _, err := c.Complete(context.Background(), llm.Request{System: "s", Prompt: "different", MaxTokens: 4000}); !errors.Is(err, llm.ErrBudget) {
		t.Fatalf("budget must be enforced before sending, got %v", err)
	}
}
