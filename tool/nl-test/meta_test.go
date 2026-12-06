package nltest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type contractExecutor struct {
	verdict Status
	calls   []string
	prompts map[string]string
	cancel  context.CancelFunc
}

func (e *contractExecutor) Execute(_ context.Context, req ExecRequest) (ExecResponse, error) {
	e.calls = append(e.calls, req.Rule.ID)
	if e.prompts == nil {
		e.prompts = map[string]string{}
	}
	e.prompts[req.Rule.ID] = req.Prompt
	if req.Rule.Meta {
		if e.cancel != nil {
			e.cancel()
		}
		if !strings.Contains(req.Prompt, "Do NOT execute their business specifications") {
			return ExecResponse{}, fmt.Errorf("missing definition-only instruction")
		}
		if e.verdict == StatusError {
			return ExecResponse{}, fmt.Errorf("contract unavailable")
		}
		return agentWritesBoard(req, ExecResponse{Verdict: e.verdict}, nil)
	}
	return agentWritesBoard(req, ExecResponse{Verdict: StatusPass}, nil)
}
func contractFixture(t *testing.T) (string, string, []Rule) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "nl-tests")
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	suite := func(id string) string {
		return fmt.Sprintf("version: \"1\"\ndefaults:\n  box: whitebox\ntests:\n  - id: %s\n    spec: Verify the observable project contract.\n", id)
	}
	writeSuiteFile(t, dir, "meta.nltest.yaml", suite("root-meta"))
	writeSuiteFile(t, filepath.Join(dir, "nested"), "meta.nltest.yaml", suite("nested-meta"))
	writeSuiteFile(t, dir, "root.yaml", suite("root-test"))
	writeSuiteFile(t, filepath.Join(dir, "nested"), "child.yaml", suite("child-test"))
	rules, err := LoadRules(dir)
	if err != nil {
		t.Fatal(err)
	}
	return root, dir, rules
}
func TestProjectContractScopeAndSelection(t *testing.T) {
	root, _, rules := contractFixture(t)
	exec := &contractExecutor{verdict: StatusPass}
	runner, err := NewRunner(RunnerConfig{RepoRoot: root, Executor: exec, Only: map[string]bool{"child-test": true}, Concurrency: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range rules {
		if rule.Meta {
			want := 2
			if rule.ID == "nested-meta" {
				want = 1
			}
			if len(rule.MetaFiles) != want {
				t.Fatalf("scope %s: %v", rule.ID, rule.MetaFiles)
			}
		}
	}
	report, err := runner.Run(context.Background(), rules)
	if err != nil || !report.Success() || report.Total != 3 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	if len(exec.calls) != 3 || exec.calls[2] != "child-test" {
		t.Fatalf("execution order %v", exec.calls)
	}
	rootPrompt := exec.prompts["root-meta"]
	scope := rootPrompt[strings.Index(rootPrompt, "## Review Scope"):strings.Index(rootPrompt, "## Specification")]
	if !strings.Contains(scope, `"nl-tests/root.yaml"`) || !strings.Contains(scope, `"nl-tests/nested/child.yaml"`) || strings.Contains(scope, "meta.nltest.yaml") {
		t.Fatalf("root contract review scope wrong:\n%s", scope)
	}
}
func TestProjectContractFailureBlocksBusiness(t *testing.T) {
	for _, verdict := range []Status{StatusFail, StatusError} {
		t.Run(string(verdict), func(t *testing.T) {
			root, _, rules := contractFixture(t)
			exec := &contractExecutor{verdict: verdict}
			runner, _ := NewRunner(RunnerConfig{RepoRoot: root, Executor: exec, Concurrency: 1})
			report, err := runner.Run(context.Background(), rules)
			if err != nil || report.Success() || report.Skipped != 2 {
				t.Fatalf("report=%+v err=%v", report, err)
			}
			for _, id := range exec.calls {
				if strings.HasSuffix(id, "test") {
					t.Fatalf("business executed: %v", exec.calls)
				}
			}
		})
	}
}
func TestCancelledProjectContractRunBlocksBusiness(t *testing.T) {
	root, _, rules := contractFixture(t)
	exec := &contractExecutor{verdict: StatusPass}
	runner, _ := NewRunner(RunnerConfig{RepoRoot: root, Executor: exec, Concurrency: 1})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report, err := runner.Run(ctx, rules)
	if err != nil || report.Success() || report.Errors != 2 || report.Skipped != 2 || len(exec.calls) != 0 {
		t.Fatalf("report=%+v err=%v calls=%v", report, err, exec.calls)
	}
}

func TestActiveContractCancellationBlocksBusiness(t *testing.T) {
	root, _, rules := contractFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exec := &contractExecutor{verdict: StatusPass, cancel: cancel}
	runner, _ := NewRunner(RunnerConfig{RepoRoot: root, Executor: exec, Concurrency: 1})
	report, err := runner.Run(ctx, rules)
	if err != nil || report.Success() || report.Errors == 0 || report.Skipped != 2 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	for _, id := range exec.calls {
		if strings.HasSuffix(id, "test") {
			t.Fatalf("business executed: %v", exec.calls)
		}
	}
}
func TestOnlyExplainsRetainedContracts(t *testing.T) {
	root, _, rules := contractFixture(t)
	exec := &contractExecutor{verdict: StatusPass}
	runner, err := NewRunner(RunnerConfig{RepoRoot: root, Executor: exec, Only: map[string]bool{"child-test": true}, Concurrency: 1})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), rules)
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range report.Results {
		explained := strings.Contains(res.SelectionReason, "governing --only child-test")
		if res.RuleID == "child-test" && res.SelectionReason != "" || res.RuleID != "child-test" && !explained {
			t.Fatalf("%s selection reason %q", res.RuleID, res.SelectionReason)
		}
	}
	var out strings.Builder
	if err := FormatReport(&out, report, "text"); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "included: mandatory project NL Test contract") != 2 {
		t.Fatalf("text report does not explain retained contracts:\n%s", out.String())
	}
}
func TestOnlyRejectsUnknownID(t *testing.T) {
	root, _, rules := contractFixture(t)
	exec := &contractExecutor{verdict: StatusPass}
	runner, _ := NewRunner(RunnerConfig{RepoRoot: root, Executor: exec, Only: map[string]bool{"child-test": true, "typo-test": true}, Concurrency: 1})
	_, err := runner.Run(context.Background(), rules)
	if err == nil || !strings.Contains(err.Error(), "typo-test") || len(exec.calls) != 0 {
		t.Fatalf("err=%v calls=%v", err, exec.calls)
	}
}
