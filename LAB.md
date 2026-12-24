# The lab: optimizing software for this hardware

`jm lab` works on any program that has a command exercising it: a build, a test suite, a batch
job, a consumer app's start-up. It lists what the program wastes on this machine, and it judges
proposed fixes in as few runs as an honest answer needs.

```
jm lab add -name wordcount -dir ./app -build "go build -o app.exe ." -same-output -- ./app.exe
jm lab profile wordcount          # about seven runs: timings, inefficiencies, what to try
jm lab plan wordcount             # put the hypotheses on the queue for agents
jm lab try wordcount -label fix-map -dir ../app-copy      # judge a modified copy
jm lab try wordcount -label one-thread -env GOMAXPROCS=1  # or just different settings
jm lab history wordcount          # signed verdicts
```

## A target

| Field | Meaning |
|---|---|
| `-dir` | the program's folder. The baseline runs here and is never modified by the lab. |
| the command after `--` | the workload that is timed. Make it at least a few tenths of a second. |
| `-build` | run once in a tree before it is timed (baseline and variants alike) |
| `-check` | must exit 0 on a variant for it to count (the program's own tests, usually) |
| `-same-output` | a variant must print byte-for-byte what the baseline prints |

## What the profile reports

Measured, with no OS counters: the first run against later ones, run-to-run spread, how many
cores the process keeps busy, the time when held to one thread, and output volume.

| Inefficiency | Evidence | Mechanism |
|---|---|---|
| `cold-start` | first run over 1.3x the slowest later run | files read from disk and caches filled on first use |
| `waiting` | CPU busy under half of the run time | I/O, locks, sleeps or child processes, not computation |
| `single-threaded` | about one core busy on a multi-core machine | work not split; or one hot loop |
| `oversubscribed` | faster when held to one thread | more threads than this machine can use |
| `chatty-output` | over 20 MB or 5 MB/s of output | formatting and writing output is work |
| `noisy` | spread over 15% | the machine or the program is unpredictable; small effects cannot be seen |
| `too-short` | a run under 0.2 s | start-up and clock resolution dominate |

Each comes with the changes worth trying. When timings are noisy, findings that depend on small
time differences are withheld rather than guessed.

## How a verdict is reached

The statistics are JunkMaxxer's shared core (`internal/stats`), the same ones `jm bench show` and
the service's canary use.

- **What is compared.** Interference only adds time, so the slow tail of each side is ignored. On
  a machine whose timings have such a tail, each side is summarized by its fastest run; on a
  quiet one, by the mean of its faster half. The choice is made from all the runs pooled with
  their labels hidden, so it cannot favour either side.
- **How "faster" is established.** A permutation test: if the change did nothing, the labels
  "baseline" and "variant" are arbitrary, so the observed difference is compared with what
  reshuffling the labels produces. It assumes nothing about the shape of the noise.
- **Stopping early without cheating.** The runs are examined at planned points only: 5, 7 and 10
  a side by default (`-max-runs` extends this to 14, 20, 28, 40 ...). The error budget is split
  between the looks, so the chance of *ever* calling a difference that is not there is at most 5%
  (`-alpha`) for the whole experiment.
- **"No difference" is tested too.** It is declared only when the variant is shown to be neither
  more than 2% faster nor more than 2% slower (`-margin`).
- **Otherwise the answer is `inconclusive`**, with the interval the runs are compatible with. On
  a noisy machine that is often the true answer for a small change, and it is not a pass.

Verdicts: `faster`, `slower`, `no-difference`, `inconclusive`, `broken`.

## Why an experiment is cheap

- **Correctness first.** Build and check run before any timing; a broken variant costs one or two
  commands.
- **Early stop.** A clear win or loss ends at the first look: five timed runs a side.
- **Interleaved and mirrored** (baseline, variant, variant, baseline, ...) so heat and other
  programs land on both sides.
- **Baseline reuse.** An unchanged baseline timed in the last 20 minutes is not timed again. A
  fingerprint of the tree (paths, sizes, modification times; no file is read) detects change.
- **One run at a time**, and the first run of each side is thrown away as warm-up.

Five a side is the floor because of arithmetic, not caution: with four, even two sets of runs
that do not overlap at all could arise by chance one time in 35, which is not enough to promise
5% over several looks.

Measured on the demo (a 4 s workload on a laptop whose runs of the same program ranged from 3.7
to 6.4 s):

| Experiment | Verdict | Commands run |
|---|---|---:|
| replace a linear search with a map | faster, 98% (p = 0.008) | 14 |
| a variant that prints a different answer | broken | 4 |
| a setting that does nothing, baseline reused | inconclusive after 10 a side: between -2.5% and +7.9% | 16 |

What that noise costs, from replaying the recorded runs: with up to 20 runs a side a real 5%
speed-up is found about two times in three, and a 10% one three times in four; on a quiet
machine (0.3% jitter) a 1% speed-up is found at the first look every time. `jm lab profile`
prints a rough "smallest speed-up an experiment here should catch" for each target.

## How agents work together on it

An agent starting on a target reads `jm_advise` first (`jm advise N -context` from a shell): the
machine, the profile, every past verdict and the current advice in one call. See `ADVISE.md`.

JunkMaxxer does not hold a conversation with other agents. That would cost tokens while nothing
is being measured. Instead:

1. `jm lab plan` writes hypotheses from the profile. With the agent switched on (`jm agent on`) a
   model writes them from the same context as `jm advise` (machine, situation, profile, survey, past
   verdicts), so it does not propose again what the lab has already judged; otherwise the profile's built-in suggestions are used.
2. Each hypothesis becomes an item on the shared queue (`jm queue`).
3. Any agent connected over MCP (`jm mcp`) claims one with `jm_queue_claim`, makes the change in
   a **copy** of the program, and calls `jm_lab_try` with that copy.
4. The lab runs the check, does the timing, and returns the verdict with a signed record. The
   agent reports that verdict; it never reports a speed of its own.

MCP tools: `jm_lab_list`, `jm_lab_profile`, `jm_lab_try`, plus the existing `jm_queue_*` and
`jm_msg_*`.

## What keeps a result honest

- The lab times it. The proposer does not.
- The operator's check command must pass on the variant.
- With `-same-output`, a faster program that prints something else is `broken`.
- Variants cannot set `PATH` or `JM_*`, and cannot live inside JunkMaxxer's home or a protected
  path.
- Every verdict is signed; `jm lab history` refuses edited records.

Limits: the check command runs code from the variant's folder, so a variant that rewrites its own
tests can pass them. Use `-same-output`, or seal the tests with `jm check seal`, when that
matters; `JUDGE.md` covers running judged code in a container. Output comparison needs a
deterministic program (the profile says whether it is). The 5% guarantee is about calling a
difference that is not there; the printed interval is a bootstrap and only approximate at these
sample sizes. The test assumes runs are interchangeable under "no change", which interleaving
makes reasonable but a machine that degrades steadily during the experiment strains. On Windows,
CPU time covers the direct process only.
