---
name: nl-test
description: Use nl-test to write and review natural-language tests grounded in stakeholder interests.
---

Start with whose interests the test protects. Connect the Stakeholder, their
Interest, their Expectation, and the result the test judges into a causal chain.

Apply the subject check: the stated result must be something the corresponding
Stakeholder can perceive and judge. An implementation constraint that they
cannot judge does not stand in for their expectation.

Keep the Agent's review focused on the evidence needed to judge that expectation.
Unrelated scanning increases cost without strengthening the judgment. When a
test needs focus or incremental runs, give it a preflight: it receives the diff,
the test's `board.md`, where it leaves notes or a checklist for the Agent, and
its `result.json`, where it keeps its own state under `preflight`. The Agent
records its work in `board.md` and its verdict in `result.json`.

Project meta tests express the project's rules for its test definitions.

For formats, commands, and execution semantics, read the repository's
[PROTOCOL.md](https://github.com/bojiang/nl-test/blob/main/PROTOCOL.md).
