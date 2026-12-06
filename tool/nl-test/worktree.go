package nltest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// withWorktree runs fn in a temporary detached git worktree of repoRoot.
func withWorktree(repoRoot, ruleID string, fn func(workDir string) error) error {
	parent, err := os.MkdirTemp("", "nl-test-wt-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(parent)

	safeID := strings.NewReplacer("/", "-", "\\", "-", " ", "-").Replace(ruleID)
	wtDir := filepath.Join(parent, safeID)

	addCmd := exec.Command("git", "worktree", "add", "--detach", wtDir, "HEAD")
	addCmd.Dir = repoRoot
	if out, err := addCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree add: %w: %s", err, strings.TrimSpace(string(out)))
	}
	defer func() {
		rmCmd := exec.Command("git", "worktree", "remove", "--force", wtDir)
		rmCmd.Dir = repoRoot
		_ = rmCmd.Run()
	}()

	return fn(wtDir)
}

// withTempDir runs fn in a clean temporary directory.
func withTempDir(fn func(workDir string) error) error {
	dir, err := os.MkdirTemp("", "nl-test-tmp-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	return fn(dir)
}

// writeDiffFile writes the diff of the working tree (staged, unstaged and
// untracked files) against baseRef to a temp file and returns its path.
func writeDiffFile(repoRoot, baseRef string) (string, error) {
	var diff bytes.Buffer
	tracked, err := runGit(repoRoot, false, "diff", "--binary", baseRef)
	if err != nil {
		return "", err
	}
	diff.Write(tracked)

	// nl-test's own boards under .nl-test/ are not a project change.
	untracked, err := runGit(repoRoot, false, "ls-files", "-z", "--others", "--exclude-standard", "--", ".", ":(exclude).nl-test")
	if err != nil {
		return "", err
	}
	for _, path := range strings.Split(string(untracked), "\x00") {
		if path == "" {
			continue
		}
		// --no-index exits 1 whenever the files differ, which is always here.
		out, err := runGit(repoRoot, true, "diff", "--binary", "--no-index", "--", "/dev/null", path)
		if err != nil {
			return "", err
		}
		diff.Write(out)
	}

	f, err := os.CreateTemp("", "nl-test-diff-*.patch")
	if err != nil {
		return "", err
	}
	if _, err := f.Write(diff.Bytes()); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	fmt.Fprintf(os.Stderr, "[nl-test] diff_file base=%q path=%q bytes=%d\n", baseRef, f.Name(), diff.Len())
	return f.Name(), nil
}

func runGit(dir string, allowExit1 bool, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); ok && allowExit1 && exitErr.ExitCode() == 1 {
		err = nil
	}
	fmt.Fprintf(os.Stderr, "[nl-test] git dir=%q args=%q stdout_bytes=%d stderr=%q err=%v\n", dir, args, stdout.Len(), stderr.String(), err)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
