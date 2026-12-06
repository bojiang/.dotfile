package nltest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	smsdk "github.com/bojiang/sessionman/sdk"
)

// ExecRequest describes a single test verification task sent to an Executor.
type ExecRequest struct {
	Rule         Rule
	RepoRoot     string
	WorkDir      string
	ContextFiles []string
	ReviewScope  []string
	BoardDir     string
	Agent        string
	Model        string
	Mode         string
	Prompt       string
	OnLiveUsage  func(ContextUsage) `json:"-"`
}

// ExecResponse is the outcome of executing a test. Executors report only
// errors in Verdict; the runner reads PASS/FAIL from result.json.
type ExecResponse struct {
	Verdict    Status       `json:"verdict"`
	Summary    string       `json:"summary"`
	Evidence   []string     `json:"evidence,omitempty"`
	Text       string       `json:"text,omitempty"`
	SessionID  string       `json:"session_id,omitempty"`
	ProcessPID int          `json:"process_pid,omitempty"`
	Usage      ContextUsage `json:"usage,omitempty"`
}

// Executor runs a natural-language verification prompt against a workspace.
type Executor interface {
	Execute(ctx context.Context, req ExecRequest) (ExecResponse, error)
}

// ResolveExecutor selects an execution backend by name ("auto", "sdk", "sm").
func ResolveExecutor(name, defaultAgent string) (Executor, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "auto", "sdk":
		return SDKExecutor{DefaultAgent: defaultAgent}, nil
	case "sm":
		return SMExecutor{DefaultAgent: defaultAgent}, nil
	default:
		return nil, fmt.Errorf("unknown executor %q (want auto|sdk|sm)", name)
	}
}

// isolatedDir keeps evaluation configuration and sessions separate from personal agent data.
func isolatedDir(name string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve HOME for nl-test %s dir: %w", name, err)
	}
	dir := filepath.Join(home, ".local", "state", "nl-test", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create nl-test %s dir %s: %w", name, dir, err)
	}
	return dir, nil
}

// smTurnRequest builds the base sm request shared by every SDK call site.
func smTurnRequest(agent string, req ExecRequest) (smsdk.TurnRequest, error) {
	configDir, err := isolatedDir("config")
	if err != nil {
		return smsdk.TurnRequest{}, err
	}
	sessionDir, err := isolatedDir("sessions")
	if err != nil {
		return smsdk.TurnRequest{}, err
	}
	return smsdk.TurnRequest{
		Agent:      agent,
		Cwd:        req.WorkDir,
		Model:      req.Model,
		Mode:       req.Mode,
		ConfigDir:  configDir,
		SessionDir: sessionDir,
	}, nil
}

// SDKExecutor runs verification prompts via SessionMan's Go SDK
// (github.com/bojiang/sessionman/sdk), using native headless transports
// (ACP for agy, stream-json for claude, app-server for codex, rpc for pi)
// without requiring the `sm` binary.
type SDKExecutor struct {
	DefaultAgent string
}

func (e SDKExecutor) Execute(ctx context.Context, req ExecRequest) (ExecResponse, error) {
	agent := req.Agent
	if agent == "" {
		agent = e.DefaultAgent
	}
	if agent == "" {
		agent = "pi"
	}

	turn, err := smTurnRequest(agent, req)
	if err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	turn.Prompt = req.Prompt
	var rawLines []string
	turn.OnLine = func(line string) {
		rawLines = append(rawLines, line)
	}
	res, err := smsdk.RunTurn(ctx, turn)
	if err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error(), Text: res.Text, SessionID: res.SessionID}, err
	}
	if res.Cancelled {
		return ExecResponse{Verdict: StatusError, Summary: "agent turn cancelled", Text: res.Text, SessionID: res.SessionID}, fmt.Errorf("%s turn cancelled", agent)
	}
	if res.Failure != "" {
		return ExecResponse{Verdict: StatusError, Summary: res.Failure, Text: res.Text, SessionID: res.SessionID}, fmt.Errorf("%s turn failed: %s", agent, res.Failure)
	}
	return ExecResponse{
		Text:      res.Text,
		SessionID: res.SessionID,
		Usage:     resolveNativeContextUsage(agent, rawLines, res.Usage),
	}, nil
}

// SMExecutor invokes SessionMan (`sm`) to run an agent non-interactively.
type SMExecutor struct {
	SMBinary     string
	DefaultAgent string
}

// Execute runs the prompt via `sm agent exec` (for pi/agy) or
// `sm --json session continue` (for claude/codex/pi/agy).
func (e SMExecutor) Execute(ctx context.Context, req ExecRequest) (ExecResponse, error) {
	bin := e.SMBinary
	if bin == "" {
		bin = "sm"
	}
	agent := req.Agent
	if agent == "" {
		agent = e.DefaultAgent
	}
	if agent == "" {
		agent = "pi"
	}

	if agent == "pi" || agent == "agy" {
		return e.execAgentExec(ctx, bin, agent, req)
	}
	return e.execSessionContinue(ctx, bin, agent, req)
}

// ExecuteWithSession runs the turn over `sm` without live duplex steer.
// Prefer SDKExecutor (default) which uses sessionman/sdk.OpenSession for live Steer.
func (e SMExecutor) ExecuteWithSession(ctx context.Context, req ExecRequest, _ func(SteerableSession)) (ExecResponse, error) {
	return e.Execute(ctx, req)
}

func (e SMExecutor) execAgentExec(ctx context.Context, bin, agent string, req ExecRequest) (ExecResponse, error) {
	turn, err := smTurnRequest(agent, req)
	if err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	args := []string{"--session-dir", turn.SessionDir, "--config-dir", turn.ConfigDir, "agent", "exec", agent}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.WorkDir != "" {
		args = append(args, "--cwd", req.WorkDir)
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = strings.NewReader(req.Prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	logf("sm_exec rule=%s args=%q stdout=%q stderr=%q err=%v", req.Rule.ID, args, stdout.String(), stderr.String(), err)
	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		return ExecResponse{Verdict: StatusError, Summary: errMsg, Text: stdout.String()}, fmt.Errorf("sm agent exec %s: %s", agent, errMsg)
	}
	return ExecResponse{Text: stdout.String()}, nil
}

func (e SMExecutor) execSessionContinue(ctx context.Context, bin, agent string, req ExecRequest) (ExecResponse, error) {
	turn, err := smTurnRequest(agent, req)
	if err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	args := []string{"--session-dir", turn.SessionDir, "--config-dir", turn.ConfigDir, "--json", "session", "continue", agent}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Mode != "" {
		args = append(args, "--mode", req.Mode)
	}

	transcript := map[string]any{
		"protocolVersion": "2.0",
		"id":              "nl-test-" + req.Rule.ID,
		"provider":        "harness",
		"workspace":       req.WorkDir,
		"messages": []map[string]any{
			{
				"id":   "m1",
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": req.Prompt},
				},
			},
		},
	}
	payload, err := json.Marshal(transcript)
	if err != nil {
		return ExecResponse{Verdict: StatusError}, err
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	logf("sm_exec rule=%s args=%q stdout=%q stderr=%q err=%v", req.Rule.ID, args, stdout.String(), stderr.String(), err)
	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		return ExecResponse{Verdict: StatusError, Summary: errMsg, Text: stdout.String()}, fmt.Errorf("sm session continue %s: %s", agent, errMsg)
	}
	return ExecResponse{Text: stdout.String()}, nil
}

// DryRunExecutor simulates execution without calling an external agent.
type DryRunExecutor struct{}

func (DryRunExecutor) Execute(_ context.Context, req ExecRequest) (ExecResponse, error) {
	return ExecResponse{
		Verdict: StatusPass,
		Summary: fmt.Sprintf("dry-run: would verify %q (isolation=%s, mode=%s) using %s",
			req.Rule.ID, req.Rule.Isolation, req.Rule.Judgment.Mode, req.Agent),
	}, nil
}

// BuildPrompt formats the natural-language specification and context for the agent.
func BuildPrompt(req ExecRequest) string {
	rule := req.Rule

	var b strings.Builder
	b.WriteString("You are verifying a project test/rule in a repository.\n")
	b.WriteString("Inspect the repository in the workspace and verify the specification below.\n")
	if rule.Isolation == IsolationReadOnly {
		b.WriteString("Do NOT modify repository files; write only to your board.md and result.json.\n")
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "Test ID: %s\n", rule.ID)
	fmt.Fprintf(&b, "Title: %s\n", rule.Title)
	fmt.Fprintf(&b, "Workspace: %s\n", req.WorkDir)
	fmt.Fprintf(&b, "Box: %s\n", rule.Box)
	fmt.Fprintf(&b, "Isolation: %s\n", rule.Isolation)
	if rule.Meta {
		b.WriteString("Project NL Test contract: review only the ordinary NL Test definitions in the review scope below against this contract. Do NOT execute their business specifications, preflights, or nested nl-test commands. Other meta.nltest.yaml files are excluded from this review.\n")
	}
	if rule.Box == BoxBlack {
		b.WriteString("Approach: BLACK-BOX — verify behavior via CLI commands, outputs, docs, and preflight results; do NOT inspect internal source files.\n")
	} else if rule.Box == BoxWhite {
		b.WriteString("Approach: WHITE-BOX — inspect internal implementation source files and code paths directly.\n")
	}
	if len(rule.GoalChain) > 0 {
		fmt.Fprintf(&b, "Goal Chain: %s -> %s\n", strings.Join(rule.GoalChain, " -> "), rule.ID)
	}

	if rule.Origin != nil {
		b.WriteString("\n## Origin\n")
		if rule.Origin.Date != "" {
			fmt.Fprintf(&b, "- Date: %s\n", rule.Origin.Date)
		}
		if rule.Origin.Ref != "" {
			fmt.Fprintf(&b, "- Reference: %s\n", rule.Origin.Ref)
		}
		if rule.Origin.Quote != "" {
			fmt.Fprintf(&b, "- Quote: %s\n", rule.Origin.Quote)
		}
	}

	if len(req.ContextFiles) > 0 {
		b.WriteString("Required context files (read these first):\n")
		for _, f := range req.ContextFiles {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}

	if rule.Meta {
		b.WriteString("\n## Review Scope\nGoverned ordinary NL Test definitions (workspace-relative). Decide what to read.\n")
		for _, path := range req.ReviewScope {
			encoded, _ := json.Marshal(path)
			fmt.Fprintf(&b, "- %s\n", encoded)
		}
	}

	b.WriteString("\n## Specification\n\n")
	b.WriteString(rule.Body)

	if rule.Judgment.Mode == JudgmentRubric {
		b.WriteString("\n\n## Rubric Scoring Criteria\n")
		fmt.Fprintf(&b, "Record each criterion's 0-100 score and the weighted score in board.md; nl-test reads only the verdict. Set PASS iff the weighted score >= %d.\n", rule.Judgment.MinScore)
		for _, c := range rule.Judgment.Criteria {
			fmt.Fprintf(&b, "- %s (weight %d): %s\n", c.Name, c.Weight, c.Desc)
		}
	}

	b.WriteString("\n\n## Board\n\n")
	fmt.Fprintf(&b, "- board.md: %s\n", boardFile(req.BoardDir))
	fmt.Fprintf(&b, "- result.json: %s\n\n", resultFile(req.BoardDir))
	b.WriteString("board.md is your working record: keep your plan, checklist and findings there. After a context compaction, re-read board.md to resume.\n\n")
	b.WriteString("Before you finish, write result.json with `verdict` set to \"PASS\" if the specification is satisfied or \"FAIL\" if any violation is found, and `summary` as a one-line explanation. Keep its other keys.\n")
	return b.String()
}
