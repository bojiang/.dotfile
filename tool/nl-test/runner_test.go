package nltest

import (
	"context"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type spyExecutor struct {
	calls   atomic.Int32
	verdict Status
	summary string
}

func (s *spyExecutor) Execute(_ context.Context, req ExecRequest) (ExecResponse, error) {
	s.calls.Add(1)
	v := s.verdict
	if v == "" {
		v = StatusPass
	}
	return agentWritesBoard(req, ExecResponse{Verdict: v, Summary: s.summary}, nil)
}

// agentWritesBoard turns a mock's intended verdict into what a real agent
// does: it writes result.json and reports no verdict itself.
func agentWritesBoard(req ExecRequest, resp ExecResponse, err error) (ExecResponse, error) {
	if err != nil || (resp.Verdict != StatusPass && resp.Verdict != StatusFail) {
		return resp, err
	}
	if fillErr := fillResult(req.BoardDir, resp.Verdict, resp.Summary); fillErr != nil {
		return ExecResponse{}, fillErr
	}
	return ExecResponse{Text: "done"}, nil
}

func fillResult(dir string, v Status, summary string) error {
	r, err := readResult(resultFile(dir))
	if err != nil {
		return err
	}
	r.setStr(resultVerdict, string(v))
	r.setStr(resultSummary, summary)
	return writeResult(resultFile(dir), r)
}

func writeSuiteFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write suite %s: %v", path, err)
	}
	return path
}

func TestIsPreflightOnlyAndParseSuiteFile(t *testing.T) {
	dir := t.TempDir()

	t.Run("pure preflight allows empty spec", func(t *testing.T) {
		p := writeSuiteFile(t, dir, "pure.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: pure-default-fail
    preflight:
      run: "true"
      if_exit_0: pass
  - id: pure-inverted
    preflight:
      run: "false"
      if_exit_0: fail
      if_nonzero: pass
`)
		rules, err := ParseSuiteFile(p)
		if err != nil {
			t.Fatalf("ParseSuiteFile failed: %v", err)
		}
		if len(rules) != 2 {
			t.Fatalf("got %d rules, want 2", len(rules))
		}
		for _, r := range rules {
			if !r.IsPreflightOnly() {
				t.Errorf("rule %q: IsPreflightOnly() = false, want true", r.ID)
			}
			if r.Body != "" {
				t.Errorf("rule %q: Body = %q, want empty", r.ID, r.Body)
			}
		}
	})

	t.Run("hybrid if_exit_0 continue requires spec", func(t *testing.T) {
		p := writeSuiteFile(t, dir, "hybrid-exit0.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: hybrid-exit0
    preflight:
      run: "true"
      if_exit_0: continue
      if_nonzero: pass
`)
		if _, err := ParseSuiteFile(p); err == nil {
			t.Fatal("expected error for hybrid if_exit_0=continue rule without spec")
		}
	})

	t.Run("hybrid if_nonzero continue requires spec", func(t *testing.T) {
		p := writeSuiteFile(t, dir, "hybrid-nonzero.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: hybrid-nonzero
    preflight:
      run: "true"
      if_exit_0: pass
      if_nonzero: continue
`)
		if _, err := ParseSuiteFile(p); err == nil {
			t.Fatal("expected error for hybrid if_nonzero=continue rule without spec")
		}
	})

	t.Run("scalar preflight requires spec", func(t *testing.T) {
		p := writeSuiteFile(t, dir, "scalar.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: scalar-preflight
    preflight: "true"
`)
		if _, err := ParseSuiteFile(p); err == nil {
			t.Fatal("expected error for scalar preflight rule without spec")
		}
	})

	t.Run("hybrid with spec parses and is not preflight-only", func(t *testing.T) {
		p := writeSuiteFile(t, dir, "hybrid-valid.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: hybrid-valid
    preflight:
      run: "true"
      if_exit_0: continue
      if_nonzero: fail
    spec: "Verify behavior."
`)
		rules, err := ParseSuiteFile(p)
		if err != nil {
			t.Fatalf("ParseSuiteFile failed: %v", err)
		}
		if rules[0].IsPreflightOnly() {
			t.Fatal("hybrid rule reported IsPreflightOnly() = true, want false")
		}
	})

	t.Run("rule without preflight requires spec", func(t *testing.T) {
		p := writeSuiteFile(t, dir, "no-preflight.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: missing-spec
`)
		if _, err := ParseSuiteFile(p); err == nil {
			t.Fatal("expected error for rule without preflight or spec")
		}
	})
}

func TestPreflightAgentReporting(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	suitePath := writeSuiteFile(t, repo, "suite.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: 01-pure-pass
    preflight:
      run: "true"
      if_exit_0: pass
  - id: 02-pure-fail
    preflight:
      run: "exit 1"
      if_exit_0: pass
  - id: 03-pure-dep-skip
    depends_on: ["02-pure-fail"]
    preflight:
      run: "true"
      if_exit_0: pass
  - id: 04-hybrid-short-pass
    preflight:
      run: "exit 1"
      if_exit_0: continue
      if_nonzero: pass
    spec: "Only needed on exit 0"
  - id: 05-hybrid-short-fail
    preflight:
      run: "exit 1"
      if_exit_0: continue
      if_nonzero: fail
    spec: "Only needed on exit 0"
  - id: 06-hybrid-continue
    preflight:
      run: "echo free-form notes"
      if_exit_0: continue
      if_nonzero: fail
    spec: "Evaluated by agent"
`)
	rules, err := ParseSuiteFile(suitePath)
	if err != nil {
		t.Fatalf("ParseSuiteFile: %v", err)
	}

	spy := &spyExecutor{verdict: StatusPass, summary: "agent ok"}
	runner, err := NewRunner(RunnerConfig{
		RepoRoot:    repo,
		Agent:       "claude",
		Executor:    spy,
		Concurrency: 2,
	})
	if err != nil {
		t.Fatal(err)
	}

	report, err := runner.Run(context.Background(), rules)
	if err != nil {
		t.Fatal(err)
	}

	if got := spy.calls.Load(); got != 1 {
		t.Fatalf("expected executor to be invoked once (for 06-hybrid-continue), got %d", got)
	}

	byID := make(map[string]Result, len(report.Results))
	for _, res := range report.Results {
		byID[res.RuleID] = res
	}

	want := map[string]struct {
		status Status
		agent  string
	}{
		"01-pure-pass":         {StatusPass, "preflight"},
		"02-pure-fail":         {StatusFail, "preflight"},
		"03-pure-dep-skip":     {StatusSkip, "preflight"},
		"04-hybrid-short-pass": {StatusPass, "preflight"},
		"05-hybrid-short-fail": {StatusFail, "preflight"},
		"06-hybrid-continue":   {StatusPass, "claude"},
	}
	for id, exp := range want {
		res, ok := byID[id]
		if !ok {
			t.Fatalf("missing result for %s", id)
		}
		if res.Status != exp.status {
			t.Errorf("%s: status = %s, want %s", id, res.Status, exp.status)
		}
		if res.Agent != exp.agent {
			t.Errorf("%s: agent = %q, want %q", id, res.Agent, exp.agent)
		}
	}

}

func TestPreflightFailEvidenceTail20Lines(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	suitePath := writeSuiteFile(t, repo, "tail.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: tail-fail
    preflight:
      run: 'i=1; while [ "$i" -le 30 ]; do echo "line $i"; i=$((i+1)); done; echo ""; echo ""; exit 1'
      if_exit_0: pass
`)
	rules, err := ParseSuiteFile(suitePath)
	if err != nil {
		t.Fatalf("ParseSuiteFile: %v", err)
	}

	runner, err := NewRunner(RunnerConfig{
		RepoRoot: repo,
		Executor: &spyExecutor{},
	})
	if err != nil {
		t.Fatal(err)
	}

	report, err := runner.Run(context.Background(), rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(report.Results))
	}
	res := report.Results[0]
	if res.Status != StatusFail {
		t.Fatalf("status = %s, want FAIL", res.Status)
	}
	if len(res.Evidence) != 20 {
		t.Fatalf("len(Evidence) = %d, want 20; got %v", len(res.Evidence), res.Evidence)
	}
	for idx := 0; idx < 20; idx++ {
		want := fmt.Sprintf("line %d", idx+11)
		if res.Evidence[idx] != want {
			t.Errorf("Evidence[%d] = %q, want %q", idx, res.Evidence[idx], want)
		}
	}

	// Direct unit check on tailLines edge cases.
	if got := tailLines("  \n\n\t\r\n", 20); got != nil {
		t.Errorf("tailLines(blank) = %v, want nil", got)
	}
	got := tailLines("\n  a  \r\n  b\t\r\n\n", 20)
	if len(got) != 2 || got[0] != "  a" || got[1] != "  b" {
		t.Errorf("tailLines trimming got %q, want [\"  a\" \"  b\"]", strings.Join(got, "|"))
	}
}

type promptExecutor struct {
	mu       sync.Mutex
	prompts  map[string]string
	boards   map[string]string // board.md content the agent saw
	results  map[string]string // result.json content the agent saw
	verdicts map[string]Status
}

func (e *promptExecutor) Execute(_ context.Context, req ExecRequest) (ExecResponse, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.prompts == nil {
		e.prompts = map[string]string{}
		e.boards = map[string]string{}
		e.results = map[string]string{}
	}
	e.prompts[req.Rule.ID] = req.Prompt
	board, _ := os.ReadFile(boardFile(req.BoardDir))
	e.boards[req.Rule.ID] = string(board)
	res, _ := os.ReadFile(resultFile(req.BoardDir))
	e.results[req.Rule.ID] = string(res)
	v := e.verdicts[req.Rule.ID]
	if v == "" {
		v = StatusPass
	}
	return agentWritesBoard(req, ExecResponse{Verdict: v, Summary: "agent"}, nil)
}

func preflightRule(id, run string, exit0, nonzero PreflightAction) Rule {
	return Rule{ID: id, Title: id, Box: BoxWhite, Isolation: IsolationReadOnly, Body: "check",
		Judgment:  Judgment{Mode: JudgmentBoolean, Runs: 1},
		Preflight: &Preflight{Run: run, IfExit0: exit0, IfNonZero: nonzero}}
}

func TestPreflightBoardEnvAndInPlaceEdit(t *testing.T) {
	repo := t.TempDir()
	// The preflight edits both files in place; stdout is only a diagnostic.
	edit := `case "$NLTEST_BOARD_FILE" in /*/board.md) ;; *) exit 9;; esac; ` +
		`case "$NLTEST_RESULT_FILE" in /*/result.json) ;; *) exit 9;; esac; ` +
		`echo stdout-is-not-forwarded; printf '## 待核查\n- [ ] diff=[%s]\n' "$NLTEST_DIFF_FILE" >> "$NLTEST_BOARD_FILE"; ` +
		`sed -i.bak 's/"preflight": {}/"preflight": {"rev": "abc"}/' "$NLTEST_RESULT_FILE" && rm "$NLTEST_RESULT_FILE.bak"`
	rules := []Rule{
		preflightRule("fwd", edit, PreflightContinue, PreflightFail),
		preflightRule("skip", `echo nothing to review; exit 3`, PreflightContinue, PreflightSkip),
		preflightRule("pre-pass", `true`, PreflightPass, PreflightFail),
		preflightRule("pre-fail", `exit 1`, PreflightContinue, PreflightFail),
	}
	exec := &promptExecutor{}
	runner, err := NewRunner(RunnerConfig{RepoRoot: repo, Executor: exec})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), rules)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Result{}
	for _, res := range report.Results {
		byID[res.RuleID] = res
	}
	if byID["fwd"].Status != StatusPass || byID["skip"].Status != StatusSkip || byID["pre-pass"].Status != StatusPass || byID["pre-fail"].Status != StatusFail {
		t.Fatalf("unexpected statuses: %+v", report.Results)
	}
	if byID["skip"].Agent != "preflight" || byID["skip"].SkipReason == "" {
		t.Fatalf("skip result: %+v", byID["skip"])
	}
	if _, ok := exec.prompts["skip"]; ok {
		t.Fatal("skip action must not invoke an agent")
	}

	dir := boardDir(repo, "fwd")
	prompt := exec.prompts["fwd"]
	if strings.Contains(prompt, "stdout-is-not-forwarded") || strings.Contains(prompt, "Preflight Output") {
		t.Fatalf("preflight stdout leaked into the prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "board.md: "+boardFile(dir)) || !strings.Contains(prompt, "result.json: "+resultFile(dir)) {
		t.Fatalf("prompt lacks the board paths:\n%s", prompt)
	}
	if got := exec.boards["fwd"]; got != "## 待核查\n- [ ] diff=[]\n" {
		t.Fatalf("agent did not see the preflight's board.md edit: %q", got)
	}
	if got := exec.results["fwd"]; !strings.Contains(got, `"rev": "abc"`) {
		t.Fatalf("agent did not see the preflight's result.json edit:\n%s", got)
	}

	for id, want := range map[string]string{"fwd": "PASS", "skip": "SKIP", "pre-pass": "PASS", "pre-fail": "FAIL"} {
		r, err := readResult(resultFile(boardDir(repo, id)))
		if err != nil {
			t.Fatalf("result %s: %v", id, err)
		}
		if v, _ := r.str(resultVerdict); v != want {
			t.Errorf("result %s should record verdict %s, got %q", id, want, v)
		}
	}
	if got := readFile(t, resultFile(dir)); !strings.Contains(got, `"preflight": {`+"\n"+`    "rev": "abc"`) {
		t.Fatalf("preflight state lost after the run:\n%s", got)
	}
}

func TestDiffBaseSuppliesDiffFile(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := osexec.Command("git", append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "a.txt")
	git("commit", "-q", "-m", "base")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "新.txt"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pathLog := filepath.Join(t.TempDir(), "diff-path")
	check := fmt.Sprintf(`echo "$NLTEST_DIFF_FILE" > %q; grep -q '^+changed' "$NLTEST_DIFF_FILE" && grep -q '^+untracked' "$NLTEST_DIFF_FILE"`, pathLog)
	rules := []Rule{preflightRule("diff", check, PreflightPass, PreflightFail)}

	runner, err := NewRunner(RunnerConfig{RepoRoot: repo, Executor: &spyExecutor{}, DiffBase: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), rules)
	if err != nil || !report.Success() {
		t.Fatalf("diff file missing tracked or untracked changes: err=%v report=%+v", err, report)
	}
	diffPath, _ := os.ReadFile(pathLog)
	if p := strings.TrimSpace(string(diffPath)); p == "" {
		t.Fatal("NLTEST_DIFF_FILE was empty with --diff-base")
	} else if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("diff file not cleaned up: %s", p)
	}

	full, err := NewRunner(RunnerConfig{RepoRoot: repo, Executor: &spyExecutor{}})
	if err != nil {
		t.Fatal(err)
	}
	report, err = full.Run(context.Background(), []Rule{preflightRule("full", `[ -z "$NLTEST_DIFF_FILE" ]`, PreflightPass, PreflightFail)})
	if err != nil || !report.Success() {
		t.Fatalf("full run must leave NLTEST_DIFF_FILE empty: err=%v report=%+v", err, report)
	}
}

func TestPreflightActionValidation(t *testing.T) {
	dir := t.TempDir()
	skipOnly := writeSuiteFile(t, dir, "skip.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: skip-only
    preflight:
      run: "true"
      if_exit_0: skip
`)
	rules, err := ParseSuiteFile(skipOnly)
	if err != nil || !rules[0].IsPreflightOnly() {
		t.Fatalf("skip/fail preflight must be preflight-only: err=%v", err)
	}
	bad := writeSuiteFile(t, dir, "bad.nltest.yaml", `
version: "1"
defaults:
  box: blackbox
tests:
  - id: bad
    spec: "x"
    preflight:
      run: "true"
      if_exit_0: skp
`)
	if _, err := ParseSuiteFile(bad); err == nil {
		t.Fatal("expected error for unknown preflight action")
	}
}

func TestBoardDirsAreDistinctPerID(t *testing.T) {
	repo := t.TempDir()
	ids := []string{"a/b", "a-b", "foo", "foo.next", "..", "."}
	var rules []Rule
	for i, id := range ids {
		rules = append(rules, preflightRule(id, fmt.Sprintf(`printf 'mark-%d\n' >> "$NLTEST_BOARD_FILE"`, i), PreflightPass, PreflightFail))
	}
	runner, err := NewRunner(RunnerConfig{RepoRoot: repo, Executor: &spyExecutor{}})
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		report, err := runner.Run(context.Background(), rules)
		if err != nil || !report.Success() {
			t.Fatalf("round %d: err=%v report=%+v", round, err, report)
		}
	}
	root := filepath.Join(repo, ".nl-test", "board")
	for i, id := range ids {
		dir := boardDir(repo, id)
		if filepath.Dir(dir) != root {
			t.Fatalf("board for %q escaped the board root: %s", id, dir)
		}
		got, err := os.ReadFile(boardFile(dir))
		want := fmt.Sprintf("mark-%d\nmark-%d\n", i, i)
		if err != nil || string(got) != want {
			t.Errorf("board for %q = %q (err=%v), want %q", id, got, err, want)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 2 {
			t.Errorf("board dir for %q should hold only board.md and result.json, got %d entries", id, len(entries))
		}
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != len(ids) {
		t.Fatalf("expected %d board dirs and no leftovers, got %d", len(ids), len(entries))
	}
}

func TestSuiteRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"top":       "version: \"1\"\ndefaults:\n  box: blackbox\n  watch: [\"**\"]\ntests:\n  - id: x\n    spec: s\n",
		"rule":      "version: \"1\"\ndefaults:\n  box: blackbox\ntests:\n  - id: x\n    ignore: [a]\n    spec: s\n",
		"preflight": "version: \"1\"\ndefaults:\n  box: blackbox\ntests:\n  - id: x\n    spec: s\n    preflight:\n      run: \"true\"\n      if_exit0: pass\n",
		"origin":    "version: \"1\"\ndefaults:\n  box: blackbox\ntests:\n  - id: x\n    spec: s\n    origin:\n      quot: q\n",
	} {
		p := writeSuiteFile(t, dir, name+".nltest.yaml", body)
		if _, err := ParseSuiteFile(p); err == nil {
			t.Errorf("%s: expected unknown-field error", name)
		}
	}
}
