package nltest

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockSteerable struct {
	exec   *mockSessionExec
	ruleID string
}

func (m *mockSteerable) Steer(_ context.Context, msg string) SteerResult {
	m.exec.mu.Lock()
	if m.exec.steers == nil {
		m.exec.steers = map[string][]string{}
	}
	m.exec.steers[m.ruleID] = append(m.exec.steers[m.ruleID], msg)
	m.exec.mu.Unlock()
	return SteerResult{Delivered: true, Disposition: "steered"}
}

type mockSessionExec struct {
	mu        sync.Mutex
	active    int
	maxActive int
	calls     map[string]int
	boards    map[string]string
	steers    map[string][]string
	hold      time.Duration
	preStart  []int
	onReq     func(ctx context.Context, req ExecRequest) (ExecResponse, error)
}

func (m *mockSessionExec) Execute(ctx context.Context, req ExecRequest) (ExecResponse, error) {
	return m.ExecuteWithSession(ctx, req, nil)
}

func (m *mockSessionExec) ExecuteWithSession(ctx context.Context, req ExecRequest, onStart func(SteerableSession)) (ExecResponse, error) {
	m.mu.Lock()
	m.active++
	if m.active > m.maxActive {
		m.maxActive = m.active
	}
	if m.calls == nil {
		m.calls = map[string]int{}
		m.boards = map[string]string{}
	}
	m.calls[req.Rule.ID]++
	m.boards[req.Rule.ID] = boardFile(req.BoardDir)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.active--
		m.mu.Unlock()
	}()

	sess := &mockSteerable{exec: m, ruleID: req.Rule.ID}
	for _, tokens := range m.preStart {
		req.OnLiveUsage(ContextUsage{Tokens: tokens, Available: true, Source: "mock.prestart"})
	}
	if onStart != nil {
		onStart(sess)
	}
	if m.hold > 0 {
		time.Sleep(m.hold)
	}
	resp := ExecResponse{Verdict: StatusPass, Summary: "ok"}
	var err error
	if m.onReq != nil {
		resp, err = m.onReq(ctx, req)
	}
	return agentWritesBoard(req, resp, err)
}

func agentRule(id string) Rule {
	return Rule{ID: id, Title: id, Box: BoxWhite, Isolation: IsolationReadOnly, Body: "check", Judgment: Judgment{Mode: JudgmentBoolean, Runs: 1}}
}

func TestCompactNudgeFiresOnEachFreshCrossing(t *testing.T) {
	n := &compactNudge{threshold: 100}
	seq := []struct {
		u    ContextUsage
		want bool
	}{
		{ContextUsage{Tokens: 50, Available: true}, false},
		{ContextUsage{Tokens: 100, Available: true}, false},
		{ContextUsage{Tokens: 101, Available: true}, true},
		{ContextUsage{Tokens: 150, Available: true}, false},
		{ContextUsage{Tokens: 500, Available: false}, false},
		{ContextUsage{Tokens: 200, Available: true}, false},
		{ContextUsage{Tokens: 80, Available: true}, false},
		{ContextUsage{Tokens: 120, Available: true}, true},
		{ContextUsage{Tokens: 130, Available: true}, false},
	}
	for i, step := range seq {
		if got := n.observe(step.u); got != step.want {
			t.Fatalf("step %d (%+v): got %v want %v", i, step.u, got, step.want)
		}
	}
}

func TestCompactSteerSentOnCrossingOnly(t *testing.T) {
	exec := &mockSessionExec{onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
		for _, tokens := range []int{100, 400, 500, 200, 350, 360} {
			req.OnLiveUsage(ContextUsage{Tokens: tokens, Available: true, Source: "mock"})
		}
		return ExecResponse{Verdict: StatusPass, Summary: "ok"}, nil
	}}
	runner, err := NewRunner(RunnerConfig{RepoRoot: t.TempDir(), Executor: exec, ContextWindow: 300})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), []Rule{agentRule("compact")})
	if err != nil || !report.Success() {
		t.Fatalf("compact steer must never fail the test: err=%v report=%+v", err, report)
	}
	steers := exec.steers["compact"]
	if len(steers) != 2 {
		t.Fatalf("expected 2 steers (two fresh crossings), got %d: %v", len(steers), steers)
	}
	want := fmt.Sprintf("Your context is now about 400 tokens, above the suggested 300. Consider running /compact; your progress is in your board.md at %s.", exec.boards["compact"])
	if steers[0] != want {
		t.Fatalf("steer = %q, want %q", steers[0], want)
	}
	for _, s := range steers {
		if strings.HasPrefix(s, "/") {
			t.Fatalf("steer must not look like a slash command: %q", s)
		}
	}
	if exec.calls["compact"] != 1 {
		t.Fatalf("crossing must not retire or restart the session, calls=%d", exec.calls["compact"])
	}
}

func TestCompactSteerDeferredUntilSessionRegisters(t *testing.T) {
	exec := &mockSessionExec{
		preStart: []int{400, 500},
		onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
			req.OnLiveUsage(ContextUsage{Tokens: 450, Available: true, Source: "mock"})
			return ExecResponse{Verdict: StatusPass, Summary: "ok"}, nil
		},
	}
	runner, err := NewRunner(RunnerConfig{RepoRoot: t.TempDir(), Executor: exec, ContextWindow: 300})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), []Rule{agentRule("early")})
	if err != nil || !report.Success() {
		t.Fatalf("err=%v report=%+v", err, report)
	}
	steers := exec.steers["early"]
	if len(steers) != 1 || !strings.Contains(steers[0], "about 400 tokens") {
		t.Fatalf("expected exactly one deferred steer for the pre-registration crossing, got %v", steers)
	}
}

func TestOneAgentPerRuleUnderConcurrencyCap(t *testing.T) {
	exec := &mockSessionExec{hold: 40 * time.Millisecond}
	runner, err := NewRunner(RunnerConfig{RepoRoot: t.TempDir(), Executor: exec, Concurrency: 2})
	if err != nil {
		t.Fatal(err)
	}
	var rules []Rule
	for i := 0; i < 5; i++ {
		rules = append(rules, agentRule(fmt.Sprintf("rule-%d", i)))
	}
	report, err := runner.Run(context.Background(), rules)
	if err != nil || !report.Success() || report.Passed != 5 {
		t.Fatalf("err=%v report=%+v", err, report)
	}
	if exec.maxActive != 2 {
		t.Fatalf("expected concurrency cap 2 to be reached and held, maxActive=%d", exec.maxActive)
	}
	for _, r := range rules {
		if exec.calls[r.ID] != 1 {
			t.Fatalf("expected exactly one agent session for %s, got %d", r.ID, exec.calls[r.ID])
		}
	}
}

func TestSchedulerSameParallelGroupNoDeadlock(t *testing.T) {
	dir := t.TempDir()
	exec := &mockSessionExec{hold: 20 * time.Millisecond}
	runner, err := NewRunner(RunnerConfig{RepoRoot: dir, Executor: exec, Concurrency: 3})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	g1, g2 := agentRule("grp-1"), agentRule("grp-2")
	g1.ParallelGroup, g2.ParallelGroup = "db", "db"
	report, err := runner.Run(ctx, []Rule{g1, g2, agentRule("free")})
	if err != nil || !report.Success() {
		t.Fatalf("same parallel_group deadlocked or failed: err=%v report=%+v", err, report)
	}
	if exec.maxActive > 2 {
		t.Fatalf("expected same parallel_group serialized (maxActive<=2), got %d", exec.maxActive)
	}

	lockFile := dir + "/preflight.lock"
	pfScript := fmt.Sprintf("if [ -f %q ]; then echo OVERLAP >&2; exit 1; fi; touch %q; sleep 0.05; rm -f %q", lockFile, lockFile, lockFile)
	pfReport, err := runner.Run(ctx, []Rule{
		{ID: "pf-grp-1", Title: "PF1", Box: BoxBlack, Isolation: IsolationReadOnly, ParallelGroup: "pf", Preflight: &Preflight{Run: pfScript, IfExit0: PreflightPass, IfNonZero: PreflightFail}},
		{ID: "pf-grp-2", Title: "PF2", Box: BoxBlack, Isolation: IsolationReadOnly, ParallelGroup: "pf", Preflight: &Preflight{Run: pfScript, IfExit0: PreflightPass, IfNonZero: PreflightFail}},
	})
	if err != nil || !pfReport.Success() {
		t.Fatalf("same parallel_group pure-preflight overlapped or failed: err=%v report=%+v", err, pfReport)
	}
}

func TestSchedulerTimeoutLatePassIsError(t *testing.T) {
	exec := &mockSessionExec{onReq: func(ctx context.Context, _ ExecRequest) (ExecResponse, error) {
		<-ctx.Done()
		// An executor that ignores cancellation and returns PASS late.
		return ExecResponse{Verdict: StatusPass, Summary: "late pass"}, nil
	}}
	runner, err := NewRunner(RunnerConfig{RepoRoot: t.TempDir(), Executor: exec, Concurrency: 1, Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), []Rule{agentRule("late-pass")})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if report.Success() || report.Errors != 1 || report.Passed != 0 {
		t.Fatalf("expected ERROR and no PASS when ruleCtx timed out before late PASS, got %+v", report)
	}
}

func TestSchedulerParentCancelLatePassIsError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	exec := &mockSessionExec{onReq: func(context.Context, ExecRequest) (ExecResponse, error) {
		cancel()
		return ExecResponse{Verdict: StatusPass, Summary: "late pass"}, nil
	}}
	runner, err := NewRunner(RunnerConfig{RepoRoot: t.TempDir(), Executor: exec, Concurrency: 1})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(ctx, []Rule{agentRule("parent-cancel")})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if report.Success() || report.Errors != 1 || report.Passed != 0 {
		t.Fatalf("expected ERROR and no PASS when parent cancelled, got %+v", report)
	}
}

func TestParseProviderUsageCodexNoDoubleCount(t *testing.T) {
	u, ok := parseProviderUsageJSON("codex", []byte(`{"inputTokens":1000,"cachedInputTokens":800,"outputTokens":200}`), "test")
	if !ok || u.Tokens != 1200 {
		t.Fatalf("codex usage got %+v ok=%v, want 1200", u, ok)
	}
}
