# NL Test (`nl-test`)

Natural-language test & rule verifier powered by coding agents, with parallel scheduling, scriptable preflights, and CI-native reporting.

## Features

- **Markdown + YAML frontmatter** -> **YAML**: Write high-level architectural, behavioral, or acceptance tests in plain language (`nl-tests/**/*.nltest.yaml`).
- **Scriptable preflights**: A per-test shell preflight decides `continue | pass | fail | skip`, receives the `--diff-base` diff, and can focus the agent by editing the test's `board.md`. Incremental policies live in the preflight, not in nl-test.
- **Board directory per test**: `.nl-test/board/<sha256 of id>/` holds `board.md`, the agent's free working notes, and `result.json`, the verdict and preflight state; the verdict is read only from `result.json`, so it survives context compaction.
- **Parallel execution & worktree isolation**: One agent session per test, up to `--concurrency` at once, with optional per-test temporary `git worktree` isolation.
- **CI integration**: Supports `text`, `json`, `junit` (JUnit XML), and `github` (`::error` annotations + `GITHUB_STEP_SUMMARY`) output formats.
- **SessionMan (`sm`) native**: Built-in `SDKExecutor` dispatches tests through `github.com/bojiang/sessionman/sdk` and `sdk/session` across `pi`, `agy`, `claude`, and `codex`, with a live mid-turn steer suggesting `/compact` when a session crosses the suggested `--context-window`.

Agent configuration and evaluation sessions stay under `~/.local/state/nl-test/config` and `~/.local/state/nl-test/sessions` for both SDK and CLI execution, separate from personal agent sessions.

## Quick Start

```bash
go install github.com/bojiang/nl-test/cmd/nl-test@latest

nl-test list --dir nl-tests
nl-test run --dir nl-tests --concurrency 3 --context-window 25000
nl-test run --dir nl-tests --format junit > nl-test-junit.xml
```

## Agent Skill

Install the [`nl-test` skill](skills/nl-test/SKILL.md) so coding agents know how to write and run `nl-tests/**/*.nltest.yaml`:

```bash
npx skills add bojiang/nl-test
```

Or copy `skills/nl-test` manually into your agent's skills directory (for example `~/.agents/skills/nl-test` or `~/.claude/skills/nl-test`).

## Preflights

```yaml
preflight:
  run: ./scripts/nltest-scope.sh
  if_exit_0: continue   # continue | pass | fail | skip
  if_nonzero: fail
```

The command runs via `sh -c` in the workspace with these environment variables:

- `NLTEST_DIFF_FILE`: path to the working-tree diff (including untracked files)
  against `--diff-base`; empty on a full run.
- `NLTEST_BOARD_FILE`: absolute path to this test's `board.md`. The preflight
  may append checklists to it for the agent.
- `NLTEST_RESULT_FILE`: absolute path to this test's `result.json`. The
  preflight may keep its own state under the `preflight` key.

The agent records its work in `board.md` and sets `verdict` (`"PASS"` or
`"FAIL"`) and `summary` in `result.json`; nl-test never parses the agent's
final message.
Preflight stdout and stderr are diagnostics only. See
[the protocol](PROTOCOL.md#2-schema-version-1) for the board lifecycle.

## Project NL Test Contracts

Place a standard suite at `nl-tests/meta.nltest.yaml` to define rules for the
project's NL Test definitions. Applicable contracts run before ordinary tests;
failure blocks execution, including when selecting ordinary tests with `--only`.
`--only` always runs the contracts governing the named tests; the report marks
each such contract with an `included:` line saying why it ran. An unknown
`--only` ID is an error.
Nested meta suites apply to their directory and descendants. Each contract runs
in one agent session that receives the governed test paths as its review scope.

Start by copying [`templates/meta.nltest.yaml`](templates/meta.nltest.yaml) to
`nl-tests/meta.nltest.yaml` and edit the criteria for your project. Contracts
review definitions rather than execute the tests they govern.
See [the protocol](PROTOCOL.md#6-project-nl-test-contracts) for scope.

## Test / Rule Format

Use YAML suites with `version: "1"`, optional `defaults`, and `tests` containing
an `id`, `box`, and `spec` (or a deterministic preflight). See the complete
[protocol and example](PROTOCOL.md#2-schema-version-1).

## Local Development

Run `make test` for the Go test suite. Run `make install` to install this checkout
into `~/.local/bin`; override `GOBIN` when using a different executable directory.
