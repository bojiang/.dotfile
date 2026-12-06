package nltest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// result.json keys owned by nl-test; every other key is preserved.
const (
	resultVerdict     = "verdict"
	resultSummary     = "summary"
	resultLastVerdict = "last_verdict"
	resultPreflight   = "preflight"
	verdictTODO       = "TODO"

	boardFileName  = "board.md"
	resultFileName = "result.json"
)

// boardDir keys boards by a hash of the test id so any id maps to a distinct,
// safe directory name.
func boardDir(repoRoot, ruleID string) string {
	sum := sha256.Sum256([]byte(ruleID))
	return filepath.Join(repoRoot, ".nl-test", "board", hex.EncodeToString(sum[:]))
}

func boardFile(dir string) string  { return filepath.Join(dir, boardFileName) }
func resultFile(dir string) string { return filepath.Join(dir, resultFileName) }

// result keeps raw values so unknown keys round-trip unchanged.
type result map[string]json.RawMessage

func parseResult(data []byte) (result, error) {
	var r result
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if r == nil {
		return nil, errors.New("not a JSON object")
	}
	return r, nil
}

func (r result) str(key string) (string, bool) {
	raw, ok := r[key]
	if !ok {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func (r result) setStr(key, value string) {
	raw, _ := json.Marshal(value)
	r[key] = raw
}

func readResult(path string) (result, error) {
	data, err := os.ReadFile(path)
	logf("result_read path=%q content=%q err=%v", path, data, err)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("result %s is missing", path)
		}
		return nil, fmt.Errorf("read result %s: %w", path, err)
	}
	r, err := parseResult(data)
	if err != nil {
		return nil, fmt.Errorf("result %s: %w", path, err)
	}
	return r, nil
}

func writeResult(path string, r result) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("render result %s: %w", path, err)
	}
	return writeFileAtomic(path, append(data, '\n'))
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// readVerdict is the only source of an agent verdict.
func readVerdict(path string) (Status, string, error) {
	r, err := readResult(path)
	if err != nil {
		return "", "", err
	}
	v, ok := r.str(resultVerdict)
	if !ok {
		return "", "", fmt.Errorf("result %s: verdict is missing or not a string", path)
	}
	summary, ok := r.str(resultSummary)
	if _, present := r[resultSummary]; present && !ok {
		return "", "", fmt.Errorf("result %s: summary is not a string", path)
	}
	switch v {
	case string(StatusPass):
		return StatusPass, summary, nil
	case string(StatusFail):
		return StatusFail, summary, nil
	case verdictTODO:
		return "", "", fmt.Errorf("result %s: agent left the verdict as TODO", path)
	default:
		return "", "", fmt.Errorf("result %s: verdict %q is not PASS or FAIL", path, v)
	}
}

func setVerdict(path string, v Status) error {
	r, err := readResult(path)
	if err != nil {
		return err
	}
	r.setStr(resultVerdict, string(v))
	return writeResult(path, r)
}

// boardRun tracks one test's board across a run so ERROR can restore result.json.
type boardRun struct {
	dir          string
	priorResult  []byte // nil when no valid result.json existed before the run
	createdBoard bool
}

func freshResult() result {
	r := result{resultPreflight: json.RawMessage("{}")}
	r.setStr(resultLastVerdict, "")
	return r
}

// beginBoard prepares the board directory for a new run. board.md is only
// created when missing; result.json is reset to TODO.
func beginBoard(dir string) (*boardRun, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create board dir %s: %w", dir, err)
	}
	run := &boardRun{dir: dir}
	f, err := os.OpenFile(boardFile(dir), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	switch {
	case err == nil:
		run.createdBoard = true
		if err := f.Close(); err != nil {
			return nil, fmt.Errorf("create %s: %w", boardFile(dir), err)
		}
	case !os.IsExist(err):
		return nil, fmt.Errorf("create %s: %w", boardFile(dir), err)
	}

	path := resultFile(dir)
	data, err := os.ReadFile(path)
	logf("result_begin dir=%q prior=%q err=%v", dir, data, err)
	var r result
	switch {
	case os.IsNotExist(err):
		r = freshResult()
	case err != nil:
		return nil, fmt.Errorf("read result %s: %w", path, err)
	default:
		var parseErr error
		if r, parseErr = parseResult(data); parseErr != nil {
			// A hand-corrupted result must not block every later run.
			moved := fmt.Sprintf("%s.corrupt-%s", path, time.Now().UTC().Format("20060102T150405.000000000Z"))
			renameErr := os.Rename(path, moved)
			logf("result_corrupt path=%q moved_to=%q parse_err=%q rename_err=%v", path, moved, parseErr, renameErr)
			if renameErr != nil {
				return nil, fmt.Errorf("move corrupt result %s: %w", path, renameErr)
			}
			r = freshResult()
			break
		}
		run.priorResult = data
		if prev, ok := r.str(resultVerdict); ok && prev != verdictTODO {
			r.setStr(resultLastVerdict, prev)
		}
		if _, ok := r[resultLastVerdict]; !ok {
			r.setStr(resultLastVerdict, "")
		}
		if _, ok := r[resultPreflight]; !ok {
			r[resultPreflight] = json.RawMessage("{}")
		}
	}
	r.setStr(resultVerdict, verdictTODO)
	r.setStr(resultSummary, "")
	if err := writeResult(path, r); err != nil {
		return nil, fmt.Errorf("write result %s: %w", path, err)
	}
	return run, nil
}

// restore puts back the pre-run result.json, because an ERROR verified
// nothing. board.md belongs to the agent and is kept unless this run created
// it and nobody wrote to it.
func (r *boardRun) restore() error {
	path := resultFile(r.dir)
	if r.priorResult != nil {
		if err := writeFileAtomic(path, r.priorResult); err != nil {
			return fmt.Errorf("restore result %s: %w", path, err)
		}
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove result %s: %w", path, err)
	}
	if !r.createdBoard {
		return nil
	}
	if info, err := os.Stat(boardFile(r.dir)); err == nil && info.Size() == 0 {
		os.Remove(boardFile(r.dir))
		os.Remove(r.dir) // only succeeds when nothing else is left
	}
	return nil
}

// record stores a preflight-decided outcome so the next run's last_verdict
// reflects it.
func (r *boardRun) record(v Status) error {
	return setVerdict(resultFile(r.dir), v)
}

// copyDir copies the regular files of src into a new dst directory.
func copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// persistCopy moves a run copy's files over the board directory.
func persistCopy(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if err := os.Rename(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
