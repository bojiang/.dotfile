package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bojiang/nl-test"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	switch sub {
	case "run":
		os.Exit(cmdRun(args))
	case "list":
		os.Exit(cmdList(args))
	case "clean":
		os.Exit(cmdClean(args))
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "nl-test: unknown subcommand %q\n", sub)
		printUsage()
		os.Exit(2)
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `NL Test — Natural-language rule & spec verifier powered by coding agents.

Usage:
  nl-test run    [--dir nl-tests] [--repo .] [--agent pi] [--model ...] [--executor auto|sdk|sm] [--concurrency 3] [--context-window 25000] [--diff-base origin/main] [--dry-run] [--format text|json|junit|github] [--only id1,id2]
  nl-test list   [--dir nl-tests] [--json]
  nl-test clean  [--repo .]`)
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("dir", "nl-tests", "Directory containing NL Test YAML files")
	repo := fs.String("repo", ".", "Repository root")
	agent := fs.String("agent", "", "Override agent (pi|claude|codex|agy)")
	model := fs.String("model", "", "Override model")
	mode := fs.String("mode", "", "Execution mode (normal|yolo)")
	executorName := fs.String("executor", "auto", "Execution backend (auto|sdk|sm)")
	concurrency := fs.Int("concurrency", nltest.DefaultConcurrency, "Maximum concurrently running agent sessions (one per test)")
	contextWindow := fs.Int("context-window", nltest.DefaultContextWindow, "Suggested per-agent context length in tokens; crossing it steers the agent to consider /compact")
	diffBase := fs.String("diff-base", "", "Optional git ref; the working-tree diff against it is passed to preflights as $NLTEST_DIFF_FILE")
	dryRun := fs.Bool("dry-run", false, "Plan and simulate without invoking any agent")
	format := fs.String("format", "text", "Output format: text, json, junit, github")
	only := fs.String("only", "", "Comma-separated rule IDs to run")
	timeout := fs.Duration("timeout", 3*time.Minute, "Default per-rule timeout")
	_ = fs.Parse(args)

	rules, err := nltest.LoadRules(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nl-test: %v\n", err)
		return 1
	}
	execImpl, err := nltest.ResolveExecutor(*executorName, *agent)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nl-test: %v\n", err)
		return 1
	}
	runner, err := nltest.NewRunner(nltest.RunnerConfig{
		RepoRoot:      *repo,
		Executor:      execImpl,
		Agent:         *agent,
		Model:         *model,
		Mode:          *mode,
		Concurrency:   *concurrency,
		ContextWindow: *contextWindow,
		DryRun:        *dryRun,
		DiffBase:      *diffBase,
		Only:          parseCSV(*only),
		Timeout:       *timeout,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "nl-test: %v\n", err)
		return 1
	}
	report, err := runner.Run(context.Background(), rules)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nl-test: %v\n", err)
		return 1
	}
	if err := nltest.FormatReport(os.Stdout, report, *format); err != nil {
		fmt.Fprintf(os.Stderr, "nl-test: %v\n", err)
		return 1
	}
	if !report.Success() {
		return 1
	}
	return 0
}

func cmdList(args []string) int {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	dir := fs.String("dir", "nl-tests", "Directory containing NL Test YAML files")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	rules, err := nltest.LoadRules(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nl-test: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rules)
		return 0
	}
	for _, r := range rules {
		fmt.Printf("%-32s %s\n", r.ID, r.Title)
	}
	return 0
}

func cmdClean(args []string) int {
	fs := flag.NewFlagSet("clean", flag.ExitOnError)
	repo := fs.String("repo", ".", "Repository root")
	_ = fs.Parse(args)

	boardDir := filepath.Join(*repo, ".nl-test")
	if err := os.RemoveAll(boardDir); err != nil {
		fmt.Fprintf(os.Stderr, "nl-test: %v\n", err)
		return 1
	}
	fmt.Println("Cleared", boardDir)
	return 0
}

func parseCSV(s string) map[string]bool {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	out := make(map[string]bool)
	for _, part := range strings.Split(s, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out[t] = true
		}
	}
	return out
}
