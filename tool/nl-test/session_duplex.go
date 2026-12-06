package nltest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	smsdk "github.com/bojiang/sessionman/sdk"
	smsession "github.com/bojiang/sessionman/sdk/session"
)

// ContextUsage reports provider-measured single-turn request-context token usage.
// When Available is false, callers must not treat an estimator as measured context.
type ContextUsage struct {
	Tokens    int    `json:"tokens,omitempty"`
	Available bool   `json:"available"`
	Source    string `json:"source"`
}

// SteerResult reports the outcome of a live mid-turn steer attempt.
type SteerResult struct {
	Delivered   bool   `json:"delivered"`
	Disposition string `json:"disposition"`
	Error       string `json:"error,omitempty"`
}

// SteerableSession represents an active agent turn that can receive live mid-turn steers.
type SteerableSession interface {
	Steer(ctx context.Context, message string) SteerResult
}

// SessionExecutor is an optional Executor extension supporting live mid-turn
// steering via an onStart callback invoked once the prompt is accepted.
type SessionExecutor interface {
	Executor
	ExecuteWithSession(ctx context.Context, req ExecRequest, onStart func(SteerableSession)) (ExecResponse, error)
}

type turnSink struct {
	mu        sync.Mutex
	rawLines  []string
	liveUsage ContextUsage
	liveSID   string
}

func (s *turnSink) snapshot() (lines []string, usage ContextUsage, sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rawLines...), s.liveUsage, s.liveSID
}

type sdkSteerableHandle struct {
	sess *smsession.Handle
}

func (h *sdkSteerableHandle) Steer(ctx context.Context, message string) SteerResult {
	if strings.TrimSpace(message) == "" {
		return SteerResult{Disposition: "unsupported", Error: "empty steer message"}
	}
	disp, err := h.sess.Steer(ctx, message)
	if err != nil {
		return SteerResult{Delivered: false, Disposition: "error", Error: err.Error()}
	}
	return SteerResult{
		Delivered:   disp == smsdk.Steered,
		Disposition: disp,
	}
}

// ExecuteWithSession runs one turn over a sessionman/sdk/session.Handle,
// supporting live mid-turn Steer and real-time OnUsage/OnLine tracking.
func (e SDKExecutor) ExecuteWithSession(ctx context.Context, req ExecRequest, onStart func(SteerableSession)) (ExecResponse, error) {
	agent := req.Agent
	if agent == "" {
		agent = e.DefaultAgent
	}
	if agent == "" {
		agent = "pi"
	}

	sink := &turnSink{}
	turn, err := smTurnRequest(agent, req)
	if err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	turn.OnLine = func(line string) {
		sink.mu.Lock()
		sink.rawLines = append(sink.rawLines, line)
		sink.mu.Unlock()
	}
	turn.OnSession = func(id string) {
		if id == "" {
			return
		}
		sink.mu.Lock()
		sink.liveSID = id
		sink.mu.Unlock()
	}
	turn.OnUsage = func(u json.RawMessage) {
		if parsed, ok := parseProviderUsageJSON(agent, u, agent+".live"); ok {
			sink.mu.Lock()
			sink.liveUsage = parsed
			sink.mu.Unlock()
			if req.OnLiveUsage != nil {
				req.OnLiveUsage(parsed)
			}
		}
	}
	sess, err := smsession.Open(turn)
	if err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	defer sess.Close()
	if sid, err := sess.Start(ctx); err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	} else if sid != "" {
		sink.mu.Lock()
		sink.liveSID = sid
		sink.mu.Unlock()
	}
	handle := &sdkSteerableHandle{sess: sess}

	res, err := sess.Turn(ctx, req.Prompt, func() {
		if onStart != nil {
			onStart(handle)
		}
	})

	capturedLines, capturedUsage, capturedSID := sink.snapshot()
	procPID := sess.PID()
	if res.SessionID != "" {
		capturedSID = res.SessionID
	}

	if err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error(), Text: res.Text, SessionID: capturedSID, ProcessPID: procPID}, err
	}
	if res.Cancelled {
		return ExecResponse{Verdict: StatusError, Summary: "agent turn cancelled", Text: res.Text, SessionID: capturedSID, ProcessPID: procPID}, fmt.Errorf("%s turn cancelled", agent)
	}
	if res.Failure != "" {
		return ExecResponse{Verdict: StatusError, Summary: res.Failure, Text: res.Text, SessionID: capturedSID, ProcessPID: procPID}, fmt.Errorf("%s turn failed: %s", agent, res.Failure)
	}

	resp := ExecResponse{Text: res.Text, SessionID: capturedSID, ProcessPID: procPID}
	if capturedUsage.Available {
		resp.Usage = capturedUsage
	} else {
		resp.Usage = resolveNativeContextUsage(agent, capturedLines, res.Usage)
	}
	return resp, nil
}

// resolveNativeContextUsage extracts single-turn request-context token usage
// from provider-specific raw usage payloads or live stream lines.
// Never synthesizes an estimate when real usage is absent.
func resolveNativeContextUsage(agent string, rawLines []string, sdkUsage json.RawMessage) ContextUsage {
	if len(sdkUsage) > 0 && string(bytes.TrimSpace(sdkUsage)) != "null" {
		if u, ok := parseProviderUsageJSON(agent, sdkUsage, "sdk.turn_result"); ok {
			return u
		}
	}

	for i := len(rawLines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(rawLines[i])
		if line == "" {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &obj) != nil {
			continue
		}
		if uRaw, ok := obj["usage"]; ok {
			if u, ok := parseProviderUsageJSON(agent, uRaw, agent+".stream.usage"); ok {
				return u
			}
		}
		if msgRaw, ok := obj["message"]; ok {
			var msg struct {
				Role       string          `json:"role"`
				StopReason string          `json:"stopReason"`
				Usage      json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(msgRaw, &msg) == nil && msg.Role == "assistant" && msg.StopReason != "aborted" && msg.StopReason != "error" && len(msg.Usage) > 0 {
				if u, ok := parseProviderUsageJSON(agent, msg.Usage, "pi.stream.assistant.usage"); ok {
					return u
				}
			}
		}
	}

	return ContextUsage{Available: false, Source: "unavailable"}
}

func parseProviderUsageJSON(agent string, raw json.RawMessage, prefix string) (ContextUsage, bool) {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return ContextUsage{}, false
	}

	intVal := func(keys ...string) (int, bool) {
		for _, k := range keys {
			if v, ok := m[k]; ok {
				if f, ok := v.(float64); ok {
					return int(f), true
				}
			}
		}
		return 0, false
	}

	switch agent {
	case "pi":
		if total, ok := intVal("totalTokens"); ok && total > 0 {
			return ContextUsage{Tokens: total, Available: true, Source: prefix + "(pi.totalTokens)"}, true
		}
		in, okIn := intVal("input")
		cr, _ := intVal("cacheRead")
		cw, _ := intVal("cacheWrite")
		out, _ := intVal("output")
		if okIn && in+cr+cw+out > 0 {
			return ContextUsage{Tokens: in + cr + cw + out, Available: true, Source: prefix + "(pi.input+cache+output)"}, true
		}
	case "claude":
		in, okIn := intVal("input_tokens")
		cr, _ := intVal("cache_read_input_tokens")
		cw, _ := intVal("cache_creation_input_tokens")
		out, _ := intVal("output_tokens")
		if okIn && in+cr+cw+out > 0 {
			return ContextUsage{Tokens: in + cr + cw + out, Available: true, Source: prefix + "(claude.result.usage)"}, true
		}
	case "codex":
		if total, ok := intVal("totalTokens", "total_tokens"); ok && total > 0 {
			return ContextUsage{Tokens: total, Available: true, Source: prefix + "(codex.tokenUsage.last)"}, true
		}
		in, okIn := intVal("inputTokens", "input_tokens")
		out, _ := intVal("outputTokens", "output_tokens")
		// cachedInputTokens is a subset of inputTokens; do not add it again.
		if okIn && in+out > 0 {
			return ContextUsage{Tokens: in + out, Available: true, Source: prefix + "(codex.tokenUsage.last.input+output)"}, true
		}
	}

	if total, ok := intVal("totalTokens", "total_tokens"); ok && total > 0 {
		return ContextUsage{Tokens: total, Available: true, Source: prefix + ".totalTokens"}, true
	}
	if in, ok := intVal("input", "input_tokens", "inputTokens"); ok && in > 0 {
		out, _ := intVal("output", "output_tokens", "outputTokens")
		return ContextUsage{Tokens: in + out, Available: true, Source: prefix + ".input+output"}, true
	}
	return ContextUsage{}, false
}
