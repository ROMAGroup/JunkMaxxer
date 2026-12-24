# Advice: what to change in a program, and how to run it here

`jm advise NAME` answers two different questions about one program, and keeps them apart:

| Section | Question | Kind of change | Who it helps |
|---|---|---|---|
| **Software** | What should this program stop doing? | The program does less work: fewer instructions, bytes moved, files opened, waits, start-up steps, memory held. | Every user, on every machine. |
| **Hardware** | How should it be run on *this* machine? | The same work, reshaped to fit: worker counts, memory limits, where files live. | This machine only. Never ship these as defaults. |

Why one tool does both: a low-spec machine stands in for the program's slowest users. Waste that
is invisible on a developer's workstation is measurable here, so the same measurements serve both
the person tuning this box and the person shipping the program.

Every item carries what the repository asks of tuning advice: what it does, the root-cause
mechanism, the exact change, how to verify it with the lab, how to roll it back, and a risk label.
Each item also says what it rests on: **measured problem** (an inefficiency in the profile) or
**unmeasured idea** (a hypothesis until the lab judges it).

## Use

```
jm lab add -name app -dir ./app -same-output -- ./app --batch input.dat
jm lab profile app            # measure first: advice follows the measurements
jm advise app                 # built-in rules, plus the configured agent if it is on
jm advise app -rules          # built-in rules only: no model call
jm advise app -include src/hot.go   # also show the agent these files (up to 8 kB each, 24 kB in all)
jm advise app -explore        # let the agent read the program's folder itself (read-only)
jm advise app -try 2          # have the lab time up to 2 of the untried settings experiments (1..4)
jm advise app -show           # the stored advice again, with any lab verdicts; no model call
jm advise app -context        # the context pack an agent would be given, as JSON
```

The loop it is built for, measured on a real run (a small Go word counter on a 24-thread laptop):

| Step | Command | Lab verdict |
|---|---|---|
| Hardware item: one runtime thread | `jm advise wordcount -try 1` | FASTER -7.8% (95% interval -9.8% to -5.7%) |
| Software item: read a file once instead of per word, in a copy | `jm lab try wordcount -label s3 -dir <copy>` | FASTER -87.3% (95% interval -87.5% to -86.3%) |

A verdict changes nothing by itself. A faster setting still has to be set where the program is
started; a faster copy still has to be applied to the program. `jm advise NAME -show` says so
until it is done, and after adopting anything: `jm lab profile NAME`, then `jm advise NAME` again.

## The agent

Without an agent the advice comes from built-in rules: one per inefficiency the profile can
report, written for the program's stack (Go, Rust and Cargo, Node, Python, make and CMake builds, OpenMP). With an agent
a model is given the context pack and writes advice specific to the program. Any of these works:

```
jm agent set -provider subscription                   # a signed-in Claude Code CLI; usage goes to that plan
jm agent set -provider api -api-key-env ANTHROPIC_API_KEY -model claude-opus-5-6
jm agent set -harness codex                           # another agent harness: claude, codex, gemini, opencode
jm agent set -provider command -command "my-agent --print"   # any CLI that reads the prompt from stdin
jm agent set -provider http -url http://localhost:11434/v1 -model NAME  # an OpenAI-compatible endpoint; -api-key-env if it needs a key
jm agent on
jm agent test                                         # one real call
```

Give a command the prompt on stdin. `{prompt}` in a command puts it on the command line instead,
which holds 6000 characters: enough for `jm agent test`, not for advice. On Windows it is refused
for `.cmd` and `.bat` programs, because cmd.exe would run parts of the text. Choosing another
`-provider` drops the command stored for the old one.

Only the Claude Code preset has been run by this project, with its tools off. The other presets
run with whatever tools that program allows itself, so they may read files outside the empty
folder they start in. In one real `-explore` run (2026-12-24), Claude Code did not follow a `CLAUDE.md`
in the program's folder that told it to answer something else. One run is no proof: use `-explore`
on code you trust.

An API key is read from the named environment variable and never written to disk. Each advice
request is one model call, counted against `max_calls_per_day` (`jm agent set -max-calls N`). The
background service never asks for advice: it is only produced when someone runs the command. The
service's own calls come from the same limit, and it leaves half of them for commands you run.

If the agent cannot be used (switched off, no calls left, signed out), advice it wrote earlier is kept and shown
with the reason. Without any, the built-in rules answer. `-rules` always replaces what is stored.
An agent that explores gets at least ten minutes, because it takes many turns; anything else gets
`jm agent set -timeout SEC`.

What the agent is given (`jm advise NAME -context` shows it exactly): the directive, the method,
the machine's numbers, its situation now, the target, its profile and measured inefficiencies, every past experiment
with its verdict, a survey of the program's files (counts, languages, build files, largest files,
the text of build files), and the settings the lab will run.

The situation is who holds the shared RAM, any job throttle, the machine's speed against its usual,
what the service has found, what the hardware test and `jm tune` measured, and what is not known.
`jm context` and `jm_context` show the same.

**What it has seen matters.** By default the agent sees file names and build files, not source. It
is told not to describe code it has not read, and the advice carries a note saying its software
items are things to look for. To get advice from the code itself, use `-include FILE` or
`-explore`.

`-explore` starts the agent inside the program's folder with read-only file tools. With the
Claude Code CLI this is `--tools Read,Grep,Glob --restricted`, which was checked against the real
CLI: reads outside the start folder are refused. For any other harness you supply the command
(`jm agent set -explore-command "..."`), and **you are then responsible for it being read-only and
confined**: JunkMaxxer cannot verify another tool's sandbox. `-explore` is available from the
command line only, never over MCP.

## What keeps the advice safe

A model's answer is data from an untrusted source, and so is the codebase it read.

- **Fixed shape.** The answer is parsed into fixed fields, clipped in length, and anything not in
  the agreed shape is left out and counted in a note.
- **Settings allowlist.** An item may carry environment settings only from this list, with plain
  values: `GOMAXPROCS GOFLAGS GOGC GOMEMLIMIT CARGO_BUILD_JOBS RAYON_NUM_THREADS
  TOKIO_WORKER_THREADS MAKEFLAGS CMAKE_BUILD_PARALLEL_LEVEL OMP_NUM_THREADS OPENBLAS_NUM_THREADS
  MKL_NUM_THREADS NUMEXPR_NUM_THREADS VECLIB_MAXIMUM_THREADS UV_THREADPOOL_SIZE NODE_OPTIONS
  JULIA_NUM_THREADS MALLOC_ARENA_MAX`. Anything else (`LD_PRELOAD`, `PATH`, ...) is never run. The
  list is checked when the answer is read, again when the stored advice is loaded, and again
  before the lab runs it.
- **Screening against this repository's rules.** Text that suggests turning off security tooling,
  ending processes, deleting files or caches, or system-wide settings is marked **risky** with a
  CAUTION line. Firmware, BIOS and overclocking suggestions are dropped. The check covers the
  agent's explanation as well as its instructions, and is repeated when stored advice is loaded.
- **Claims are checked.** An item may only say it attacks a measured problem if the profile
  contains that problem; otherwise it is labelled an unmeasured idea.
- **Nothing leaves that should not.** Paths are replaced (`TARGET`, `JM_HOME`, `HOME`), so they
  give away no user name. Files with secret-looking names (`.env`, keys, credentials) are
  never read; included text, the workload's command line and the settings of past experiments are
  redacted for tokens, keys, authors and e-mail addresses. That is a net, not a proof: check with
  `-context`. A file outside the
  program's folder (including through a link) is refused.
- **Nothing drives your terminal.** Control characters are taken out of the answer before it is
  stored, and again when stored advice is read or printed.
- **The lab judges.** Advice never reports a speed-up. Only `jm lab try` / `jm advise -try` do,
  with a confidence interval, and settings are applied to the lab's own runs only.

Risk labels: every built-in item is **safe/reversible** (a per-program setting, or a change made
in a copy). Nothing `jm advise` does changes the machine or the program.

## For agents (MCP)

| Tool | Role | What it does |
|---|---|---|
| `jm_advise` | agent, operator | Context pack plus the current advice. Never calls a model. `include` adds file text; `full` adds build-file text. |
| `jm_advise_ask` | operator | Asks the configured agent for fresh advice and stores it. Never explores. |
| `jm_lab_try` | agent, operator | Judges a modified copy or a settings change. |

An agent working on a program reads `jm_advise`, makes one change in a copy, has `jm_lab_try`
judge it, and reports the lab's verdict.

## Limits

- Stack-specific rules exist for the stacks listed above; other programs get the general rules.
- An "unmeasured idea" is exactly that. The profile sees wall time, CPU use, output size and the
  one-thread timing; it cannot see allocation rates, cache misses or which function is hot. The
  NEXT section names a profiler that is already installed for Go, Python, Node and Cargo programs.
- Each section shows at most 8 items; a note says how many were left out.
- Advice written before the program was last profiled is marked as possibly out of date.
- The `codex`, `gemini` and `opencode` presets and the `http` provider follow those tools'
  documented command lines but have not been run against the real tools here. `jm agent test`
  checks yours.
