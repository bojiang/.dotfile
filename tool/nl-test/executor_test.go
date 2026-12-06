package nltest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	smsession "github.com/bojiang/sessionman/sdk/session"
)

func TestResolveExecutor(t *testing.T) {
	for _, name := range []string{"", "auto", "sdk"} {
		ex, err := ResolveExecutor(name, "pi")
		if err != nil {
			t.Fatalf("ResolveExecutor(%q) error: %v", name, err)
		}
		if _, ok := ex.(SDKExecutor); !ok {
			t.Fatalf("ResolveExecutor(%q) = %T, want SDKExecutor", name, ex)
		}
	}
	ex, err := ResolveExecutor("sm", "pi")
	if err != nil {
		t.Fatalf("ResolveExecutor(sm) error: %v", err)
	}
	if _, ok := ex.(SMExecutor); !ok {
		t.Fatalf("ResolveExecutor(sm) = %T, want SMExecutor", ex)
	}
	if _, err := ResolveExecutor("invalid", "pi"); err == nil {
		t.Fatal("expected error for unknown executor")
	}
}

func TestSDKExecutorAGYACP(t *testing.T) {
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "agy")
	script := `#!/bin/sh
printf '%s\n' "$SM_SESSION_DIR" "$@" > "$NLTEST_CAPTURE_CHILD"
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}\n' "$id"
      ;;
    *'"method":"session/new"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"sess-1"}}\n' "$id"
      ;;
    *'"method":"session/set_model"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"VERDICT: PASS"}}}}\n'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      ;;
  esac
done
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	home := t.TempDir()
	t.Setenv("HOME", home)
	capture := filepath.Join(home, "child")
	t.Setenv("NLTEST_CAPTURE_CHILD", capture)

	req := ExecRequest{Agent: "agy", Model: "gemini-flash", WorkDir: dir, Prompt: "verify"}
	for _, persistent := range []bool{false, true} {
		var resp ExecResponse
		var err error
		if persistent {
			resp, err = (SDKExecutor{}).ExecuteWithSession(context.Background(), req, nil)
		} else {
			resp, err = (SDKExecutor{}).Execute(context.Background(), req)
		}
		if err != nil {
			t.Fatalf("SDKExecutor persistent=%v failed: %v", persistent, err)
		}
		if resp.Verdict != "" || !strings.Contains(resp.Text, "VERDICT: PASS") {
			t.Fatalf("executor must only relay text: %+v", resp)
		}
		data, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(home, ".local", "state", "nl-test", "sessions")
		if !strings.HasPrefix(string(data), want+"\n") || !strings.Contains(string(data), "--app_data_dir=") {
			t.Fatalf("SDK persistent=%v did not isolate session: %s", persistent, data)
		}
	}

}

func TestSMTurnRequestUsesIsolatedDirectories(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	want := filepath.Join(home, ".local", "state", "nl-test", "config")

	req := ExecRequest{WorkDir: home, Model: "deepseek/deepseek-flash", Mode: "yolo"}
	turn, err := smTurnRequest("pi", req)
	if err != nil {
		t.Fatalf("smTurnRequest: %v", err)
	}
	if turn.ConfigDir != want {
		t.Fatalf("ConfigDir = %q, want %q", turn.ConfigDir, want)
	}
	wantSessions := filepath.Join(home, ".local", "state", "nl-test", "sessions")
	if turn.SessionDir != wantSessions {
		t.Fatalf("SessionDir = %q, want %q", turn.SessionDir, wantSessions)
	}
	if info, err := os.Stat(wantSessions); err != nil || !info.IsDir() {
		t.Fatalf("sessions directory missing: %v", err)
	}
	if turn.Agent != "pi" || turn.Model != req.Model || turn.Mode != req.Mode || turn.Cwd != req.WorkDir {
		t.Fatalf("request fields not carried: %+v", turn)
	}
	entries, err := os.ReadDir(want)
	if err != nil {
		t.Fatalf("config dir not created: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("config dir not empty: %v", entries)
	}
}

func TestSMTurnRequestFailsWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	if _, err := smTurnRequest("pi", ExecRequest{}); err == nil {
		t.Fatal("expected error when HOME is unresolvable")
	}
}

func TestSMExecutorIsolatesSessionsForEveryAgent(t *testing.T) {
	for _, agent := range []string{"pi", "agy", "claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			argsPath := filepath.Join(home, "args")
			t.Setenv("NLTEST_CAPTURE_ARGS", argsPath)
			bin := filepath.Join(home, "sm")
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$NLTEST_CAPTURE_ARGS\"\ncat >/dev/null\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			_, err := (SMExecutor{SMBinary: bin}).Execute(context.Background(), ExecRequest{Agent: agent, WorkDir: home, Prompt: "verify"})
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSpace(string(data)), "\n")
			want := filepath.Join(home, ".local", "state", "nl-test", "sessions")
			if len(args) < 4 || args[0] != "--session-dir" || args[1] != want || args[2] != "--config-dir" || args[3] != filepath.Join(home, ".local", "state", "nl-test", "config") {
				t.Fatalf("missing isolated session directory: %q", args)
			}
		})
	}
}

func TestSDKSessionStoresStayOutsideNativeDirectories(t *testing.T) {
	for _, agent := range []string{"pi", "codex", "claude", "agy"} {
		t.Run(agent, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			for _, key := range []string{"PI_CODING_AGENT_DIR", "CODEX_HOME", "CODEX_SQLITE_HOME", "CLAUDE_CONFIG_DIR", "GEMINI_DIR", "SM_SESSION_DIR", "SM_CONFIG_DIR"} {
				t.Setenv(key, "")
				t.Setenv("SM_NATIVE_"+key, "")
			}
			nativeCodex := filepath.Join(home, ".codex")
			if err := os.MkdirAll(nativeCodex, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(nativeCodex, "auth.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			binDir := filepath.Join(home, "bin")
			if err := os.MkdirAll(binDir, 0o700); err != nil {
				t.Fatal(err)
			}
			capture := filepath.Join(home, "child")
			t.Setenv("NLTEST_CAPTURE_CHILD", capture)
			script := `#!/bin/sh
printf '%s\n' "$PI_CODING_AGENT_DIR" "$CODEX_HOME" "$CLAUDE_CONFIG_DIR" "$SM_SESSION_DIR" "$@" > "$NLTEST_CAPTURE_CHILD"
cat >/dev/null
`
			if err := os.WriteFile(filepath.Join(binDir, agent), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			turn, err := smTurnRequest(agent, ExecRequest{WorkDir: home})
			if err != nil {
				t.Fatal(err)
			}
			handle, err := smsession.Open(turn)
			if err != nil {
				t.Fatal(err)
			}
			handle.Close()
			data, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(string(data), "\n")
			sessions := filepath.Join(home, ".local", "state", "nl-test", "sessions")
			if lines[3] != sessions {
				t.Fatalf("child session root = %q, want %q", lines[3], sessions)
			}
			if agent != "agy" {
				index := map[string]int{"pi": 0, "codex": 1, "claude": 2}[agent]
				want := filepath.Join(sessions, agent)
				if lines[index] != want {
					t.Fatalf("agent home = %q, want %q", lines[index], want)
				}
				store := map[string]string{"pi": "sessions", "codex": "sessions", "claude": "projects"}[agent]
				marker := filepath.Join(want, store, "evaluation-marker")
				if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, []byte("isolated"), 0o600); err != nil {
					t.Fatal(err)
				}
				resolved, err := filepath.EvalSymlinks(marker)
				if err != nil {
					t.Fatal(err)
				}
				resolvedRoot, err := filepath.EvalSymlinks(sessions)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(resolved, resolvedRoot+string(os.PathSeparator)) {
					t.Fatalf("store escaped isolated root: %s", resolved)
				}
			} else {
				var geminiDir, appData string
				for _, arg := range lines[4:] {
					if strings.HasPrefix(arg, "--gemini_dir=") {
						geminiDir = strings.TrimPrefix(arg, "--gemini_dir=")
					}
					if strings.HasPrefix(arg, "--app_data_dir=") {
						appData = strings.TrimPrefix(arg, "--app_data_dir=")
					}
				}
				if geminiDir == "" || appData == "" || filepath.Clean(filepath.Join(geminiDir, appData)) != filepath.Join(sessions, "agy") {
					t.Fatalf("AGY session flags do not select isolated store: %q", lines[4:])
				}
			}
			if os.Getenv("SM_SESSION_DIR") != "" {
				t.Fatal("SDK changed parent session directory")
			}
		})
	}
}
