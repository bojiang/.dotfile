package nltest

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"
)

const (
	// DefaultConcurrency is the default cap on concurrently running agent sessions.
	DefaultConcurrency = 3
	// DefaultContextWindow is the default suggested per-agent context length in tokens.
	DefaultContextWindow = 25000
)

// The steer must never start with "/" or the agent would run it as a command.
const compactSteerFormat = "Your context is now about %d tokens, above the suggested %d. Consider running /compact; your progress is in your board.md at %s."

// compactNudge detects fresh upward crossings of the suggested context length.
type compactNudge struct {
	mu        sync.Mutex
	threshold int
	above     bool
}

// observe reports true only when usage moves from <= threshold to > threshold.
func (c *compactNudge) observe(u ContextUsage) bool {
	if !u.Available {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	above := u.Tokens > c.threshold
	crossed := above && !c.above
	c.above = above
	return crossed
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[nl-test] "+format+" ts=%s\n", append(args, time.Now().UTC().Format(time.RFC3339Nano))...)
}

// runAgent runs one agent session under the global concurrency cap. The
// compact steer is only a suggestion: compliance is never checked or enforced.
func (r *Runner) runAgent(ctx context.Context, req ExecRequest) (ExecResponse, error) {
	// select picks randomly among ready cases, so check cancellation first.
	if err := ctx.Err(); err != nil {
		return ExecResponse{Verdict: StatusError, Summary: err.Error()}, err
	}
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return ExecResponse{Verdict: StatusError, Summary: ctx.Err().Error()}, ctx.Err()
	}
	defer func() { <-r.slots }()

	var (
		sessMu  sync.Mutex
		session SteerableSession
		pending *ContextUsage // crossing seen before the session registered
		steers  sync.WaitGroup
	)
	steer := func(s SteerableSession, u ContextUsage) {
		msg := fmt.Sprintf(compactSteerFormat, u.Tokens, r.cfg.ContextWindow, boardFile(req.BoardDir))
		steers.Add(1)
		go func() {
			defer steers.Done()
			res := s.Steer(ctx, msg)
			logf("compact_steer rule=%s tokens=%d source=%q message=%q delivered=%v disposition=%q err=%q",
				req.Rule.ID, u.Tokens, u.Source, msg, res.Delivered, res.Disposition, res.Error)
		}()
	}
	nudge := &compactNudge{threshold: r.cfg.ContextWindow}
	req.OnLiveUsage = func(u ContextUsage) {
		if !nudge.observe(u) {
			return
		}
		sessMu.Lock()
		s := session
		if s == nil {
			pending = &u
		}
		sessMu.Unlock()
		if s == nil {
			logf("compact_steer rule=%s tokens=%d source=%q deferred=no_session_yet", req.Rule.ID, u.Tokens, u.Source)
			return
		}
		steer(s, u)
	}
	register := func(s SteerableSession) {
		sessMu.Lock()
		session = s
		p := pending
		pending = nil
		sessMu.Unlock()
		if p != nil {
			steer(s, *p)
		}
	}
	req.Prompt = BuildPrompt(req)

	logf("agent_start rule=%s agent=%s model=%q", req.Rule.ID, req.Agent, req.Model)
	var resp ExecResponse
	var err error
	if se, ok := r.cfg.Executor.(SessionExecutor); ok {
		resp, err = se.ExecuteWithSession(ctx, req, register)
	} else {
		resp, err = r.cfg.Executor.Execute(ctx, req)
	}
	steers.Wait()

	if ctx.Err() != nil {
		err = ctx.Err()
		resp.Verdict = StatusError
		resp.Summary = ctx.Err().Error()
	}
	if err != nil && resp.Verdict == "" {
		resp.Verdict = StatusError
		resp.Summary = err.Error()
	}
	logf("agent_end rule=%s pid=%d session=%q usage=%d source=%q available=%v text=%q err=%v",
		req.Rule.ID, resp.ProcessPID, resp.SessionID, resp.Usage.Tokens, resp.Usage.Source, resp.Usage.Available, resp.Text, err)
	if err != nil || r.cfg.DryRun {
		return resp, err
	}
	// result.json is the only verdict source: the final message can be replaced
	// by a later turn (e.g. one triggered by the compact steer).
	verdict, summary, resultErr := readVerdict(resultFile(req.BoardDir))
	if resultErr != nil {
		resp.Verdict = StatusError
		resp.Summary = resultErr.Error()
		return resp, resultErr
	}
	resp.Verdict = verdict
	resp.Summary = summary
	logf("agent_verdict rule=%s result=%q verdict=%s summary=%q", req.Rule.ID, resultFile(req.BoardDir), verdict, summary)
	return resp, nil
}
