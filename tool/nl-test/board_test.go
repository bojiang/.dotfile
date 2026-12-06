package nltest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runOne(t *testing.T, repo string, exec Executor, rule Rule) Result {
	t.Helper()
	runner, err := NewRunner(RunnerConfig{RepoRoot: repo, Executor: exec, ContextWindow: 300})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), []Rule{rule})
	if err != nil {
		t.Fatal(err)
	}
	return report.Results[0]
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeBoardFiles(t *testing.T, dir, board, res string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(boardFile(dir), []byte(board), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resultFile(dir), []byte(res), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBoardDirCreated(t *testing.T) {
	repo := t.TempDir()
	rule := agentRule("gate")
	dir := boardDir(repo, rule.ID)
	var seenBoard, seenResult string
	exec := &mockSessionExec{onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
		if req.BoardDir != dir {
			t.Errorf("agent board dir = %s, want %s", req.BoardDir, dir)
		}
		seenBoard = readFile(t, boardFile(dir))
		seenResult = readFile(t, resultFile(dir))
		return ExecResponse{Verdict: StatusPass, Summary: "ok"}, nil
	}}
	if res := runOne(t, repo, exec, rule); res.Status != StatusPass {
		t.Fatalf("first run: %+v", res)
	}
	if seenBoard != "" {
		t.Fatalf("new board.md must be empty, got %q", seenBoard)
	}
	want := "{\n  \"last_verdict\": \"\",\n  \"preflight\": {},\n  \"summary\": \"\",\n  \"verdict\": \"TODO\"\n}\n"
	if seenResult != want {
		t.Fatalf("fresh result.json:\n%s\nwant:\n%s", seenResult, want)
	}
	for _, p := range []string{boardFile(dir), resultFile(dir)} {
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("%s mode = %v (err=%v), want 0644", p, info.Mode().Perm(), err)
		}
	}
}

func TestBoardMDPreservedAndVerdictRotated(t *testing.T) {
	repo := t.TempDir()
	rule := agentRule("keep")
	dir := boardDir(repo, rule.ID)
	board := "---\nverdict: PASS\n---\r\n<!-- nl-test:begin -->\n# notes  \r\n\ttrailing\n- [x] a"
	writeBoardFiles(t, dir, board, `{"verdict":"PASS","summary":"old","last_verdict":"FAIL","preflight":{"rev":"abc","n":12345678901234567890},"owner":"me"}`)
	var seen string
	exec := &mockSessionExec{onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
		seen = readFile(t, resultFile(req.BoardDir))
		return ExecResponse{Verdict: StatusFail, Summary: "broken"}, nil
	}}
	for round := 0; round < 2; round++ {
		res := runOne(t, repo, exec, rule)
		if res.Status != StatusFail || res.Summary != "broken" {
			t.Fatalf("round %d: %+v", round, res)
		}
		if got := readFile(t, boardFile(dir)); got != board {
			t.Fatalf("round %d: board.md changed:\n%q\nwant:\n%q", round, got, board)
		}
		wantLast := []string{"PASS", "FAIL"}[round]
		r, err := parseResult([]byte(seen))
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]string{"verdict": "TODO", "summary": "", "last_verdict": wantLast, "owner": "me"} {
			if got, _ := r.str(key); got != want {
				t.Errorf("round %d: result %s = %q, want %q", round, key, got, want)
			}
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, r[resultPreflight]); err != nil || compact.String() != `{"rev":"abc","n":12345678901234567890}` {
			t.Errorf("round %d: preflight state changed: %s", round, r[resultPreflight])
		}
	}
}

func TestBoardTODONotMovedToLastVerdict(t *testing.T) {
	dir := t.TempDir()
	writeBoardFiles(t, dir, "", `{"verdict":"TODO","last_verdict":"FAIL"}`)
	if _, err := beginBoard(dir); err != nil {
		t.Fatal(err)
	}
	r, err := readResult(resultFile(dir))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := r.str(resultLastVerdict); got != "FAIL" {
		t.Fatalf("TODO must not overwrite last_verdict, got %q", got)
	}
}

func TestResultErrorsRestoreOldResult(t *testing.T) {
	for name, agent := range map[string]func(path string) error{
		"todo":          func(string) error { return nil },
		"missing":       os.Remove,
		"invalid-json":  func(p string) error { return os.WriteFile(p, []byte(`{"verdict":"PASS"`), 0o644) },
		"not-object":    func(p string) error { return os.WriteFile(p, []byte(`"PASS"`), 0o644) },
		"invalid-value": func(p string) error { return os.WriteFile(p, []byte(`{"verdict":"PASSED"}`), 0o644) },
		"non-string":    func(p string) error { return os.WriteFile(p, []byte(`{"verdict":true}`), 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			rule := agentRule("err")
			dir := boardDir(repo, rule.ID)
			old := `{"verdict":"PASS","summary":"kept"}`
			writeBoardFiles(t, dir, "notes\n", old)
			exec := &mockSessionExec{onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
				f, err := os.OpenFile(boardFile(req.BoardDir), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				f.WriteString("agent work\n")
				f.Close()
				if err := agent(resultFile(req.BoardDir)); err != nil {
					t.Fatal(err)
				}
				return ExecResponse{Text: "VERDICT: PASS ```json\n{\"verdict\":\"PASS\"}\n```"}, nil
			}}
			res := runOne(t, repo, exec, rule)
			if res.Status != StatusError || !strings.Contains(res.Summary, "result") {
				t.Fatalf("final text must not be a verdict source: %+v", res)
			}
			if got := readFile(t, resultFile(dir)); got != old {
				t.Fatalf("ERROR must restore the pre-run result.json, got:\n%s", got)
			}
			if got := readFile(t, boardFile(dir)); got != "notes\nagent work\n" {
				t.Fatalf("board.md is the agent's and must not be restored, got %q", got)
			}
		})
	}
}

func TestResultErrorOnNewBoardDir(t *testing.T) {
	for name, write := range map[string]bool{"board-untouched": false, "board-written": true} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			res := runOne(t, repo, &mockSessionExec{onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
				if write {
					os.WriteFile(boardFile(req.BoardDir), []byte("findings\n"), 0o644)
				}
				return ExecResponse{}, nil
			}}, agentRule("fresh"))
			if res.Status != StatusError {
				t.Fatalf("unfilled result must be ERROR: %+v", res)
			}
			dir := boardDir(repo, "fresh")
			if _, err := os.Stat(resultFile(dir)); !os.IsNotExist(err) {
				t.Fatalf("result.json created by an ERROR run must not persist: %v", err)
			}
			_, err := os.Stat(boardFile(dir))
			if write && err != nil {
				t.Fatalf("board.md the agent wrote must be kept: %v", err)
			}
			if !write && !os.IsNotExist(err) {
				t.Fatalf("untouched new board.md must be removed: %v", err)
			}
		})
	}
}

func TestResultCorruptBeforeRunIsRenamed(t *testing.T) {
	repo := t.TempDir()
	rule := agentRule("corrupt")
	dir := boardDir(repo, rule.ID)
	corrupt := "verdict: PASS\n{"
	writeBoardFiles(t, dir, "notes\n", corrupt)
	var seen string
	exec := &mockSessionExec{onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
		seen = readFile(t, resultFile(req.BoardDir))
		return ExecResponse{Verdict: StatusPass, Summary: "ok"}, nil
	}}
	if res := runOne(t, repo, exec, rule); res.Status != StatusPass {
		t.Fatalf("corrupt result must be recovered, not ERROR: %+v", res)
	}
	if r, err := parseResult([]byte(seen)); err != nil || string(r[resultVerdict]) != `"TODO"` || string(r[resultLastVerdict]) != `""` {
		t.Fatalf("agent must see a fresh result.json, got %q (err=%v)", seen, err)
	}
	moved, _ := filepath.Glob(resultFile(dir) + ".corrupt-*")
	if len(moved) != 1 || readFile(t, moved[0]) != corrupt {
		t.Fatalf("corrupt result.json must be kept aside unchanged: %v", moved)
	}
	if got := readFile(t, boardFile(dir)); got != "notes\n" {
		t.Fatalf("board.md changed: %q", got)
	}
}

func TestBoardRunsGetCopiesAndMergedVerdict(t *testing.T) {
	repo := t.TempDir()
	rule := agentRule("multi")
	rule.Judgment.Runs = 3
	verdicts := []Status{StatusFail, StatusPass, StatusPass}
	var dirs []string
	exec := &mockSessionExec{onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
		k := len(dirs)
		dirs = append(dirs, req.BoardDir)
		if strings.Contains(readFile(t, boardFile(req.BoardDir)), "note from run") {
			t.Errorf("run %d saw another run's notes", k+1)
		}
		f, err := os.OpenFile(boardFile(req.BoardDir), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(f, "note from run %d\n", k+1)
		f.Close()
		return ExecResponse{Verdict: verdicts[k], Summary: fmt.Sprintf("run %d", k+1)}, nil
	}}
	res := runOne(t, repo, exec, rule)
	if res.Status != StatusPass {
		t.Fatalf("majority of FAIL,PASS,PASS must be PASS: %+v", res)
	}
	dir := boardDir(repo, rule.ID)
	if len(dirs) != 3 || dirs[0] == dirs[1] || dirs[0] == dir {
		t.Fatalf("each run needs its own board dir copy: %v", dirs)
	}
	if got := readFile(t, boardFile(dir)); got != "note from run 1\n" {
		t.Fatalf("persisted board.md must be run 1's copy, got %q", got)
	}
	r, err := readResult(resultFile(dir))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := r.str(resultVerdict); v != "PASS" {
		t.Fatalf("persisted result.json must carry the merged verdict, got %q", v)
	}
	if s, _ := r.str(resultSummary); s != "run 1" {
		t.Fatalf("persisted result.json must be run 1's copy, got summary %q", s)
	}
	entries, _ := os.ReadDir(filepath.Dir(dir))
	if len(entries) != 1 {
		t.Fatalf("run copies left behind: %d entries", len(entries))
	}
}

// A compact steer landing after the verdict makes pi run another turn whose
// text replaces the final message; the result.json verdict must still hold.
func TestSteerAfterVerdictKeepsResultVerdict(t *testing.T) {
	repo := t.TempDir()
	exec := &mockSessionExec{onReq: func(_ context.Context, req ExecRequest) (ExecResponse, error) {
		if err := fillResult(req.BoardDir, StatusFail, "one violation"); err != nil {
			t.Fatal(err)
		}
		req.OnLiveUsage(ContextUsage{Tokens: 500, Available: true, Source: "mock"})
		return ExecResponse{Text: "Compacted. Re-read board.md; VERDICT: PASS"}, nil
	}}
	res := runOne(t, repo, exec, agentRule("late-steer"))
	if res.Status != StatusFail || res.Summary != "one violation" {
		t.Fatalf("result.json verdict lost after the extra turn: %+v", res)
	}
	steers := exec.steers["late-steer"]
	if len(steers) != 1 || !strings.Contains(steers[0], "board.md") || strings.HasPrefix(steers[0], "/") {
		t.Fatalf("expected one steer naming board.md: %v", steers)
	}
}

func TestPromptPointsAtBoardFiles(t *testing.T) {
	p := BuildPrompt(ExecRequest{Rule: agentRule("p"), BoardDir: "/abs/dir"})
	for _, want := range []string{"board.md: /abs/dir/board.md", "result.json: /abs/dir/result.json", "re-read board.md to resume", "`verdict` set to \"PASS\"", "`summary`", "Keep its other keys"} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "```json") || strings.Contains(p, "final message") || strings.Contains(p, "front matter") {
		t.Fatalf("prompt must not ask for a verdict in the final message or front matter:\n%s", p)
	}
}
