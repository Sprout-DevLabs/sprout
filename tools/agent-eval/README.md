# Agent evaluation

Does Sprout help a coding agent answer questions about how code fits
together? This runs Claude Code headless on questions whose answers come from
each language's own tooling (the ground truth in
[`tools/accuracy`](../accuracy/README.md), not from Sprout), with and without
Sprout's MCP server.

```sh
python3 tools/agent-eval/tasks.py        # questions and answers -> tasks.json (kept fixed once written)
python3 tools/agent-eval/run.py --sprout ./sprout [--runs 3]   # -> results.jsonl
python3 tools/agent-eval/summarize.py    # tables
```

Needs Go, Node, Python 3.11+ and a signed-in Claude Code (`claude`). Runs use
that account; a full pass of 14 questions in three arms costs about $1.60.

## The questions

Fourteen, on a Python app (FastAPI template backend), a TypeScript library
(ky) and a Rust workspace (ripgrep), each answered with a list of files:

- **importers**: which files directly depend on `FILE`?
- **tests**: which test files import `FILE`, directly or through other files?

Test files are what each language names as tests (`test_*.py`, `*.test.ts`,
`_test.go`, Rust's `tests/*.rs`); helpers in test folders don't count.

## The arms

The prompt is the same in each and never mentions Sprout. The agent only has
read tools.

| Arm | Tools |
|---|---|
| baseline | Read, Grep, Glob |
| sprout | the same, plus Sprout's MCP server |
| sprout-hint | the same, plus one line in the system prompt saying Sprout is there and what for, as a project's CLAUDE.md would |

Each run records the files listed, recall and precision against the answer,
which tools were called, tokens, turns, time and cost.

## Results

Sprout 0.8.0, December 2026, Claude Sonnet, three runs per question and arm
(`results.jsonl`):

| Arm | Recall | Precision | All files right | Used Sprout | Input tokens (median) | Time (median) | Cost |
|---|---:|---:|---:|---:|---:|---:|---:|
| baseline | 100% | 93% | 33/42 | 0/42 | 54,338 | 8 s | $1.93 |
| sprout | 100% | 93% | 33/42 | 37/42 | 77,996 | 8 s | $1.49 |
| sprout-hint | 100% | 93% | 33/42 | 42/42 | 72,598 | 8 s | $1.39 |

- **Sprout made no difference to the answers.** Every arm listed the same
  files on every question. The agent finds them all with grep, so these
  questions can't show whether Sprout helps on harder ones.
- **It cost about a quarter less with Sprout**, and was cheaper on 10 of the
  14 questions (95% interval for the saving, over questions: $0.003 to $0.019
  a run). Most of that is ripgrep's test questions, at about half the price.
  It reads more tokens, not fewer, and takes as long.
- **Agents now choose Sprout unprompted**: 37 of 42 runs, up from 7 of 14 with
  0.3.0.
- The nine answers counted wrong in each arm are the same three questions, and
  can be defended: the extra files use what `FILE` declares through a
  re-export, which the ground truth doesn't follow.

Claude Code also lets the agent run read-only shell commands, which the
baseline used for some of its searches.

Fourteen questions on three small repositories is a pilot, not a benchmark.
Bigger repositories and questions where text search is hard (Go packages
imported by path, re-exports, aliases) are the next step.

### Sprout 0.3.0

One run per question and arm:

| Arm | Recall | Precision | All files right | Used Sprout | Time (median) | Cost |
|---|---:|---:|---:|---:|---:|---:|
| baseline | 100% | 94% | 12/14 | 0/14 | 12 s | $0.72 |
| sprout | 100% | 98% | 13/14 | 7/14 | 9 s | $0.58 |
| sprout-hint | 100% | 95% | 12/14 | 13/14 | 9 s | $0.62 |

In the first pilot, before the server sent instructions (#42), the unhinted
agent never called a Sprout tool (0/14). The pilot also found that agents
copied `conftest.py` and test helpers from `impact` into lists of tests (#43).
