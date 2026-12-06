package nltest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Status represents the verification outcome of a test.
type Status string

const (
	StatusPass  Status = "PASS"
	StatusFail  Status = "FAIL"
	StatusSkip  Status = "SKIP"
	StatusError Status = "ERROR"
)

// Result holds the execution outcome for one test.
type Result struct {
	PreflightDiagnostics string        `json:"preflight_diagnostics,omitempty"`
	RuleID               string        `json:"rule_id"`
	Title                string        `json:"title"`
	RulePath             string        `json:"rule_path"`
	Status               Status        `json:"status"`
	Summary              string        `json:"summary,omitempty"`
	Evidence             []string      `json:"evidence,omitempty"`
	SkipReason           string        `json:"skip_reason,omitempty"`
	SelectionReason      string        `json:"selection_reason,omitempty"`
	Agent                string        `json:"agent,omitempty"`
	Duration             time.Duration `json:"duration_ns"`
	DurationMS           int64         `json:"duration_ms"`
}

// Report aggregates results across all tests in a run.
type Report struct {
	RepoRoot   string   `json:"repo_root"`
	Total      int      `json:"total"`
	Passed     int      `json:"passed"`
	Failed     int      `json:"failed"`
	Skipped    int      `json:"skipped"`
	Errors     int      `json:"errors"`
	DurationMS int64    `json:"duration_ms"`
	Results    []Result `json:"results"`
}

// Success reports true when no tests failed or errored.
func (r Report) Success() bool {
	return r.Failed == 0 && r.Errors == 0
}

// RunnerConfig configures test execution.
type RunnerConfig struct {
	RepoRoot      string
	Executor      Executor
	Agent         string
	Model         string
	Mode          string
	Concurrency   int
	ContextWindow int
	DryRun        bool
	DiffBase      string
	Only          map[string]bool
	Timeout       time.Duration
}

// Runner runs one agent session per test, in parallel up to Concurrency.
type Runner struct {
	cfg      RunnerConfig
	slots    chan struct{}
	diffFile string
}

// NewRunner creates a Runner.
func NewRunner(cfg RunnerConfig) (*Runner, error) {
	if cfg.RepoRoot == "" {
		cfg.RepoRoot = "."
	}
	absRoot, err := filepath.Abs(cfg.RepoRoot)
	if err != nil {
		return nil, err
	}
	cfg.RepoRoot = absRoot
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = DefaultConcurrency
	}
	if cfg.ContextWindow <= 0 {
		cfg.ContextWindow = DefaultContextWindow
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 3 * time.Minute
	}
	if cfg.DryRun {
		cfg.Executor = DryRunExecutor{}
	} else if cfg.Executor == nil {
		cfg.Executor = SDKExecutor{DefaultAgent: cfg.Agent}
	}
	return &Runner{cfg: cfg, slots: make(chan struct{}, cfg.Concurrency)}, nil
}

// Run executes the selected tests respecting depends_on and parallel_group.
// Project contracts run first and gate ordinary tests.
func (r *Runner) Run(ctx context.Context, rules []Rule) (Report, error) {
	start := time.Now()
	r.diffFile = ""
	if r.cfg.DiffBase != "" && !r.cfg.DryRun {
		path, err := writeDiffFile(r.cfg.RepoRoot, r.cfg.DiffBase)
		if err != nil {
			return Report{}, err
		}
		defer os.Remove(path)
		r.diffFile = path
	}

	if err := r.checkOnly(rules); err != nil {
		return Report{}, err
	}
	var contracts, ordinary []Rule
	reasons := make(map[string]string)
	for _, rule := range rules {
		ok, reason := r.selected(rule, rules)
		if !ok {
			continue
		}
		reasons[rule.ID] = reason
		if rule.Meta {
			contracts = append(contracts, rule)
		} else {
			ordinary = append(ordinary, rule)
		}
	}
	metaReport := r.runRules(ctx, contracts, "")
	for i := range metaReport.Results {
		metaReport.Results[i].SelectionReason = reasons[metaReport.Results[i].RuleID]
	}
	if ctx.Err() != nil && metaReport.Success() && len(metaReport.Results) > 0 {
		result := &metaReport.Results[0]
		if result.Status == StatusSkip {
			metaReport.Skipped--
		} else if result.Status == StatusPass {
			metaReport.Passed--
		}
		result.Status = StatusError
		result.Summary = ctx.Err().Error()
		result.SkipReason = ""
		metaReport.Errors++
	}
	skipReason := ""
	if !metaReport.Success() {
		skipReason = "project NL Test contract failed"
	}
	report := r.runRules(ctx, ordinary, skipReason)
	report.Results = append(metaReport.Results, report.Results...)
	report.Total += metaReport.Total
	report.Passed += metaReport.Passed
	report.Failed += metaReport.Failed
	report.Skipped += metaReport.Skipped
	report.Errors += metaReport.Errors
	report.DurationMS = time.Since(start).Milliseconds()
	sort.Slice(report.Results, func(i, j int) bool { return report.Results[i].RuleID < report.Results[j].RuleID })
	return report, nil
}

func (r *Runner) checkOnly(rules []Rule) error {
	known := make(map[string]bool, len(rules))
	for _, rule := range rules {
		known[rule.ID] = true
	}
	var unknown []string
	for id := range r.cfg.Only {
		if !known[id] {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("--only: unknown test ID(s): %s", strings.Join(unknown, ", "))
	}
	return nil
}

// selected reports whether rule runs; the reason is set only when --only did
// not name the rule but a contract gate pulled it in.
func (r *Runner) selected(rule Rule, rules []Rule) (bool, string) {
	if len(r.cfg.Only) == 0 || r.cfg.Only[rule.ID] {
		return true, ""
	}
	if !rule.Meta {
		return false, ""
	}
	var governed []string
	for _, target := range rules {
		if target.Meta || !r.cfg.Only[target.ID] {
			continue
		}
		for _, path := range rule.MetaFiles {
			if path == target.Path {
				governed = append(governed, target.ID)
				break
			}
		}
	}
	if len(governed) == 0 {
		return false, ""
	}
	return true, "mandatory project NL Test contract (meta.nltest.yaml) governing --only " + strings.Join(governed, ", ")
}

// runRules skips every rule with skipReason when it is non-empty.
func (r *Runner) runRules(ctx context.Context, rules []Rule, skipReason string) Report {
	start := time.Now()
	byID := make(map[string]int, len(rules))
	for i, rule := range rules {
		byID[rule.ID] = i
	}

	results := make([]Result, len(rules))
	done := make([]chan struct{}, len(rules))
	for i := range rules {
		done[i] = make(chan struct{})
	}

	groupLocks := make(map[string]*sync.Mutex)
	for _, rule := range rules {
		if rule.ParallelGroup != "" && groupLocks[rule.ParallelGroup] == nil {
			groupLocks[rule.ParallelGroup] = &sync.Mutex{}
		}
	}

	skipped := func(rule Rule, reason string) Result {
		return Result{
			RuleID:     rule.ID,
			Title:      rule.Title,
			RulePath:   rule.Path,
			Status:     StatusSkip,
			SkipReason: reason,
			Agent:      r.effectiveAgent(rule),
		}
	}

	var wg sync.WaitGroup
	for i, rule := range rules {
		if skipReason != "" {
			results[i] = skipped(rule, skipReason)
			close(done[i])
			continue
		}

		wg.Add(1)
		go func(idx int, rule Rule) {
			defer wg.Done()
			defer close(done[idx])

			for _, depID := range rule.DependsOn {
				depIdx, ok := byID[depID]
				if !ok {
					continue
				}
				select {
				case <-done[depIdx]:
				case <-ctx.Done():
					results[idx] = Result{
						RuleID:   rule.ID,
						Title:    rule.Title,
						RulePath: rule.Path,
						Status:   StatusError,
						Summary:  ctx.Err().Error(),
					}
					return
				}
				depStatus := results[depIdx].Status
				if depStatus == StatusFail || depStatus == StatusError {
					results[idx] = skipped(rule, fmt.Sprintf("dependency %q %s", depID, depStatus))
					return
				}
			}
			results[idx] = r.executeOne(ctx, rule, groupLocks[rule.ParallelGroup])
		}(i, rule)
	}
	wg.Wait()

	report := Report{
		RepoRoot:   r.cfg.RepoRoot,
		Total:      len(results),
		DurationMS: time.Since(start).Milliseconds(),
		Results:    results,
	}
	for _, res := range results {
		switch res.Status {
		case StatusPass:
			report.Passed++
		case StatusFail:
			report.Failed++
		case StatusSkip:
			report.Skipped++
		case StatusError:
			report.Errors++
		}
	}
	sort.Slice(report.Results, func(i, j int) bool {
		return report.Results[i].RuleID < report.Results[j].RuleID
	})
	return report
}

func (r *Runner) executeOne(ctx context.Context, rule Rule, groupMu *sync.Mutex) Result {
	agent := r.effectiveAgent(rule)
	model := r.effectiveModel(rule)
	mode := r.cfg.Mode
	if mode == "" {
		mode = rule.Mode
	}
	timeout := r.cfg.Timeout
	if rule.Timeout > 0 {
		timeout = rule.Timeout
	}

	// The parallel_group lock is taken before the concurrency slot; slot holders
	// never wait on group locks, so this ordering cannot deadlock.
	if groupMu != nil {
		groupMu.Lock()
		defer groupMu.Unlock()
	}

	ruleCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	resultAgent := agent
	var preflightDiagnostics string
	decidedByPreflight := false
	var board *boardRun

	executeIn := func(workDir string) (ExecResponse, error) {
		if rule.Preflight != nil && !r.cfg.DryRun {
			action, out, preErr := r.runPreflight(ruleCtx, workDir, rule, board.dir)
			preflightDiagnostics = out.Stderr
			if preErr != nil {
				resultAgent = "preflight"
				return ExecResponse{Verdict: StatusError, Summary: preErr.Error()}, preErr
			}
			switch action {
			case PreflightPass:
				resultAgent, decidedByPreflight = "preflight", true
				return ExecResponse{Verdict: StatusPass, Summary: "preflight passed"}, nil
			case PreflightFail:
				resultAgent, decidedByPreflight = "preflight", true
				return ExecResponse{
					Verdict:  StatusFail,
					Summary:  "preflight failed",
					Evidence: tailLines(strings.TrimSpace(out.Stdout+"\n"+out.Stderr), 20),
				}, nil
			case PreflightSkip:
				resultAgent, decidedByPreflight = "preflight", true
				return ExecResponse{Verdict: StatusSkip, Summary: "preflight skipped"}, nil
			}
		}

		contextFiles, err := resolveContextFiles(r.cfg.RepoRoot, rule.Context)
		if err != nil {
			return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
		}
		var reviewScope []string
		if rule.Meta {
			reviewScope, err = r.repoRelative(rule.MetaFiles)
			if err != nil {
				return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
			}
		}
		req := ExecRequest{
			Rule:         rule,
			RepoRoot:     r.cfg.RepoRoot,
			WorkDir:      workDir,
			ContextFiles: contextFiles,
			ReviewScope:  reviewScope,
			Agent:        agent,
			Model:        model,
			Mode:         mode,
		}

		runs := rule.Judgment.Runs
		if runs < 1 || r.cfg.DryRun {
			runs = 1
		}
		if runs == 1 {
			if board != nil {
				req.BoardDir = board.dir
			}
			return r.runAgent(ruleCtx, req)
		}
		return r.runAgentRepeated(ruleCtx, req, runs, board.dir)
	}

	var resp ExecResponse
	var err error
	if !r.cfg.DryRun {
		board, err = beginBoard(boardDir(r.cfg.RepoRoot, rule.ID))
		if err != nil {
			resp = ExecResponse{Verdict: StatusError, Summary: err.Error()}
		}
	}
	switch {
	case err != nil:
	case rule.Isolation == IsolationWorktree && !r.cfg.DryRun:
		err = withWorktree(r.cfg.RepoRoot, rule.ID, func(workDir string) error {
			var execErr error
			resp, execErr = executeIn(workDir)
			return execErr
		})
	case rule.Isolation == IsolationTempDir && !r.cfg.DryRun:
		err = withTempDir(func(workDir string) error {
			var execErr error
			resp, execErr = executeIn(workDir)
			return execErr
		})
	default:
		resp, err = executeIn(r.cfg.RepoRoot)
	}

	status := resp.Verdict
	summary := resp.Summary
	if err != nil {
		status = StatusError
		if summary == "" {
			summary = err.Error()
		}
	}
	if board != nil && status != StatusError && decidedByPreflight {
		if recErr := board.record(status); recErr != nil {
			status = StatusError
			summary = recErr.Error()
		}
	}
	if board != nil && status == StatusError {
		if restoreErr := board.restore(); restoreErr != nil {
			summary += "; " + restoreErr.Error()
		}
	}
	elapsed := time.Since(start)
	result := Result{
		PreflightDiagnostics: preflightDiagnostics,
		RuleID:               rule.ID,
		Title:                rule.Title,
		RulePath:             rule.Path,
		Status:               status,
		Summary:              summary,
		Evidence:             resp.Evidence,
		Agent:                resultAgent,
		Duration:             elapsed,
		DurationMS:           elapsed.Milliseconds(),
	}
	if status == StatusSkip {
		result.SkipReason = summary
	}
	return result
}

// runAgentRepeated gives every run its own copy of the post-preflight board
// directory, then persists the first copy carrying the merged verdict.
func (r *Runner) runAgentRepeated(ctx context.Context, req ExecRequest, runs int, dir string) (ExecResponse, error) {
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".runs-*")
	if err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	defer os.RemoveAll(tmp)

	attempts := make([]ExecResponse, 0, runs)
	for k := 1; k <= runs; k++ {
		copyDirPath := filepath.Join(tmp, fmt.Sprintf("run-%d", k))
		if err := copyDir(dir, copyDirPath); err != nil {
			return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
		}
		req.BoardDir = copyDirPath
		resp, err := r.runAgent(ctx, req)
		if err != nil {
			return resp, err
		}
		attempts = append(attempts, resp)
	}
	merged := aggregateResponses(attempts, req.Rule.Judgment)
	first := filepath.Join(tmp, "run-1")
	if err := setVerdict(resultFile(first), merged.Verdict); err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	if err := persistCopy(first, dir); err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	return merged, nil
}

func (r *Runner) repoRelative(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(r.cfg.RepoRoot, abs)
		if err != nil {
			return nil, err
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out, nil
}

// Preflight environment contract; see PROTOCOL.md.
const (
	EnvDiffFile   = "NLTEST_DIFF_FILE"
	EnvBoardFile  = "NLTEST_BOARD_FILE"
	EnvResultFile = "NLTEST_RESULT_FILE"
)

type preflightOutput struct {
	Stdout string
	Stderr string
}

func (r *Runner) runPreflight(ctx context.Context, workDir string, rule Rule, dir string) (PreflightAction, preflightOutput, error) {
	p := *rule.Preflight
	env := []string{
		EnvDiffFile + "=" + r.diffFile,
		EnvBoardFile + "=" + boardFile(dir),
		EnvResultFile + "=" + resultFile(dir),
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", p.Run)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := preflightOutput{Stdout: stdout.String(), Stderr: stderr.String()}
	logf("preflight rule=%s dir=%q run=%q env=%q stdout=%q stderr=%q err=%v", rule.ID, workDir, p.Run, env, out.Stdout, out.Stderr, err)
	if ctx.Err() != nil {
		return PreflightFail, out, ctx.Err()
	}
	action := p.IfExit0
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			return PreflightFail, out, err
		}
		action = p.IfNonZero
	}
	return action, out, nil
}

// aggregateResponses merges verdicts; rubric runs carry only PASS/FAIL, so
// median and majority both take the majority verdict.
func aggregateResponses(attempts []ExecResponse, j Judgment) ExecResponse {
	passes := 0
	fails := 0
	for _, a := range attempts {
		switch a.Verdict {
		case StatusPass:
			passes++
		case StatusFail:
			fails++
		}
	}
	rep := attempts[0]
	if j.Aggregation == "all" {
		if passes == len(attempts) {
			rep.Verdict = StatusPass
		} else {
			rep.Verdict = StatusFail
		}
		return rep
	}
	if passes >= fails {
		rep.Verdict = StatusPass
	} else {
		rep.Verdict = StatusFail
	}
	return rep
}

func tailLines(s string, max int) []string {
	if max <= 0 {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	raw := strings.Split(s, "\n")
	for len(raw) > 0 && strings.TrimSpace(raw[len(raw)-1]) == "" {
		raw = raw[:len(raw)-1]
	}
	for len(raw) > 0 && strings.TrimSpace(raw[0]) == "" {
		raw = raw[1:]
	}
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > max {
		raw = raw[len(raw)-max:]
	}
	out := make([]string, len(raw))
	for i, line := range raw {
		out[i] = strings.TrimRight(line, " \t\r")
	}
	return out
}

func (r *Runner) effectiveAgent(rule Rule) string {
	if rule.IsPreflightOnly() {
		return "preflight"
	}
	if r.cfg.Agent != "" {
		return r.cfg.Agent
	}
	if rule.Agent != "" {
		return rule.Agent
	}
	return "pi"
}

func (r *Runner) effectiveModel(rule Rule) string {
	if r.cfg.Model != "" {
		return r.cfg.Model
	}
	return rule.Model
}
