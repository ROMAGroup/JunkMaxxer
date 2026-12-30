# Architecture

JunkMaxxer's software side is one Go binary, `jm`, built to serve the directive in [`DIRECTIVE.md`](DIRECTIVE.md) (locked in `internal/directive`). Its jobs: govern and measure agent builds/tests (`env`, `exec`, `tune`, `bench`), measure the machine itself (`probe`, `hwtest`), plan and bound large work against declared machine budgets (`plan`, `run`, `size`, `clean`), run exams the agent can't cheat, and produce signed receipts that prove what was graded.

## Core design principle: understand the cause, attack data movement

JunkMaxxer is not a surface-level “make it feel faster” toolkit. For each inefficiency it targets the mechanism: measure/declare the constraint, understand *why* the hardware stalls (CPU compute vs memory latency/cache misses vs RAM exhaustion -> swap thrash vs disk I/O wait vs network latency), then enforce a fix at that level.

The main limiter on weak machines is usually **data movement**, not raw CPU: cache misses, RAM latency/bandwidth, extra copies, poor locality, swap/pagefile churn, and storage/network I/O stalls. JunkMaxxer treats "minimize bytes moved, distance moved, and how often moved" as a first-class constraint.

How this is built in:
- **Avoid thrash (distance = RAM -> disk).** Policy RAM/scratch/output budgets gate plans; infeasible work is refused before running. Chunk concurrency is capped by declared budgets.
- **Bound working sets.** Chunked execution keeps peak scratch near `chunk input + chunk output` per running chunk (ledger-enforced), instead of whole-input working sets.
- **Make copies visible.** `jm plan`/verdicts report when `jm` must copy input into scratch (`split=files|bytes`) and how much (`jm_copy_bytes`), and note when `split=none` reads in place (no jm-side copy).
- **Prefer streaming/bounded I/O.** Size scans stream directories and keep only top-N largest files; anti-cheat scans are line/buffer bounded; chunk byte copies stream (`io.Copy`/`SectionReader`), not whole-file loads.
- **Reuse, don't redo.** Journaled resume skips finished chunks when outputs still exist; manifests are hashed to prevent mixing outputs from different definitions.
- **Locality is operator-controlled.** Source/scratch/output locations are explicit paths; protected paths prevent unsafe placement. JunkMaxxer does not guess disk type/OS layout.

Limits: these are safeguards/visibility, not proof of speedup. No cache-miss/throughput benchmark baseline has been recorded in this repo session.

## Portability / no OS-specific code

The codebase is intentionally portable: no OS-specific Go files, no build tags, no `runtime.GOOS`/`GOARCH` switches, and no per-OS probes. Host differences are handled by configuration and by the Go toolchain's normal cross-compilation:

- `JM_HOME` selects the JunkMaxxer home. If unset, `os.UserConfigDir()` is used with a `junkmaxxer` subdirectory.
- `policy.json` in `JM_HOME` declares machine budgets and protected paths.
- Sign-in launchers (`internal/autostart`) are chosen by what is found on the machine (a Startup folder, `systemctl`, `launchctl`), not by an OS switch, the same way `internal/cache` detects tools. Each is data: one file and the launcher's own commands.
- Timeouts use `context` cancellation and stop the command with everything it started (`proc.Command`). Which programs those are is asked of the system's own tool, whichever is there (`taskkill` or `ps`). Limits: a program whose own starter had already ended is not found, and where neither tool exists only the command itself ends.

OpenFang is treated as an example integration host, like any other MCP-capable host. There is no OpenFang-specific or OS-specific code path.

## Components

```
cmd/jm/                 CLI (setup, deploy, join, devices, remote, report, judge, box, lab, on, off, agent, daemon, evolve, check, directive, env, exec, tune, bench, probe, hwtest, cache, version, context, policy, status, size, prepare, grade, verify, plan, run, clean, work, queue, msg, mcp)
internal/directive/     the directive and its rules; SHA-256 lock + doc-quote + no-dependency tests
internal/govern/        job/thread-pool caps for build/test tools, derived from the policy RAM budget
internal/meter/         run one command: log to file (capped), keep tail in memory, wall/CPU time, diagnosis
internal/bench/         append-only JSONL before/after ledger per workload; median/spread summaries
internal/tune/          job-count sweep for one workload (rising, stops past the turn); saved profiles
internal/probe/         timed micro-workloads: CPU scaling, sustained-load decay, memory latency, disk write/fsync
internal/hwtest/        the full hardware test: phases, plan, worker processes, report, recommended policy
internal/cache/         catalog of caches that take up RAM (OS file cache, VM cache, build daemons, language servers) and how to maintain each
internal/policy/        operator-declared budgets, protected paths, device characteristics (policy.json)
internal/brief/         agent-facing context: what JM is, policy/device, root-cause method, optimization guidance
internal/proc/          runs one command with timeout and capped log
internal/leftover/      for tests only: ends the child that a tested command left behind
internal/sizeguard/     streaming size scan, top-N largest files, budgets
internal/seal/          SHA-256 manifests, glob matching, baseline diffs (case-insensitive matching)
internal/exam/          exam.json loader and validation
internal/store/         JM_HOME layout, run IDs, signing key
internal/anticheat/     forbidden-pattern and leaked-answer scanner
internal/grade/         prepare / grade / verify pipeline, receipts
internal/task/          task manifest, validation, feasibility verdict (plan)
internal/chunk/         split source, run chunks with journal/resume, budget/claim enforcement, reduce step
internal/planner/       assesses a task against policy, runs it if feasible
internal/share/         one RAM budget for all governed commands at once: ledger, waiting in order, leases
internal/work/          experiment areas: protected by default, explicit disposable marking, token-confirmed cleanup
internal/coord/         coordination board: task queue with leases, dependencies, messages
internal/mcp/           MCP stdio server; agent and operator roles
internal/rules/         the decision core as pure integer/boolean functions; mirrored in Lean under proofs/
internal/control/       control.json: the master switch, the agent switch, service settings, the job throttle
internal/daemon/        the always-running service loop: single instance, heartbeat, stop request, one cycle
internal/watch/         detection: a timed micro-sample plus JunkMaxxer's own records -> findings
internal/evolve/        correction: closed action list, bounds, canary keep/rollback, signed journal
internal/agent/         one-question model client: subscription CLI, Messages API, any harness as a command, or an OpenAI-compatible endpoint; no tools where the preset can switch them off (Claude); daily call limit
internal/autostart/     per-user sign-in launchers as data (Windows Startup, systemd user, launchd agent)
internal/report/        jm report: one snapshot of JM_HOME rendered as an ASCII dashboard, a self-contained HTML page, JSON, or a columnar delta format for models
internal/tui/           jm ui: which section is open, what each key does, which rows to draw; pure, no terminal needed to test it
internal/term/          single-key input through a one-shot host helper (PowerShell or stty), as data; refuses anything that is not a terminal
internal/sandbox/       where judged commands run: directly, or each in a container that never sees JM_HOME
internal/judge/         file spool between agents and the judge; lab and gate runs routed through the sandbox
internal/stats/         how timings are compared everywhere: robust statistic, permutation test, sequential plan, equivalence, power estimate
internal/advise/        jm advise: context pack for an agent, software and hardware advice (rules + model), env allowlist, screening
internal/link/          the paired connection between two computers: code, TLS bound to it, framed messages
internal/remote/        jm remote: the device's service calls this computer; commands, checked and undoable file writes, log, update
internal/deploy/        jm deploy / join / devices: per-platform binaries, chunked resumable transfer, stick, ssh, crash-safe install, closed task list
internal/lab/           jm lab: targets, profile -> inefficiencies, sequential A/B experiments, queue planning, signed history
internal/gate/          jm check: seal, scans, proof audit, vectors, parallel runs, signed receipt
proofs/                 Lean 4 project: Budget, Ledger, Switch, Evolve, Lease, Transfer, Install, Session, Remote, Share; Vectors (generator); Audit
tools/mutate/           breaks the decision core in small ways and counts which breaks the checks miss
tools/gzipchunk/        example chunk command (gzip every file in {in} into {out})
```

## Where state lives

`JM_HOME` (from `JM_HOME`, else `os.UserConfigDir()/junkmaxxer`):

```
policy.json                 machine budgets and protected paths (required for task/planning/status)
exams/<id>/exam.json        sealed task definition
exams/<id>/starter/         public starter files (copied into workspaces)
exams/<id>/hidden/          hidden tests (overlaid only at grading time)
runs/<run-id>/run.json      baseline manifest, attempt counter
runs/<run-id>/receipt.json  grading result
runs/<run-id>/receipt.sig   HMAC of receipt.json
runs/<run-id>/grade-N.log   operator-side test output (never shown to the agent)
key                         receipt signing key (created on first grade)
bench/<name>.jsonl          jm bench ledger: one line per measured run (append-only)
tune/<name>.json            jm tune profile: the measured job count for one workload
hwtest/<id>/                hardware test reports: report.md, report.json, phases.jsonl, worker logs
policy.json.bak             the policy before the last jm policy set
tasks/                      task run journals/scratch/output ownership metadata
work/                       experiment areas (or JM_WORK if set)
coord/                      queue/messages state
control.json                the two switches, watch interval, agent provider, canary, auto-apply
daemon/status.json          the running service: pid, token, heartbeat, last sample, findings
daemon/samples.jsonl        watch samples (bounded)
daemon/throttle.json        a temporary job cap set by the service; expires by itself
daemon/service.log          service log (rotated at 1 MB)
evolve/journal.jsonl        every proposal and outcome, hash-chained and signed
agent/calls.jsonl           model calls, for the daily limit
sandbox.json                where judged code runs (mode, engine, image, limits) and the spool path
report/                     report.html, and cursors for the agent format's deltas
lab/<target>/               target.json, profile.json, baseline.json (reusable timings), experiments.jsonl (signed)
gate/<repo>/seal.json       signed manifest of a repository's tests, proofs and CI
gate/<repo>/receipt-*.json  signed jm check verdicts
service/jm-service          the service's own copy of the binary
```

The workspace must not overlap `JM_HOME`. `prepare` refuses if it does.

## Policy (`policy.json`)

`jm policy init -ram-mb N -scratch-gb N` writes one (it refuses to guess those two numbers). `jm policy set` changes fields and keeps the previous file as `policy.json.bak`. `jm policy show` prints it, and `jm policy example` prints a template. Policy is required for `jm status`, `jm plan`, `jm run`, and `jm clean`.

```json
{
  "purpose": "short description of what this machine is for",
  "ram_budget_mb": 8192,
  "cache_reserve_mb": 1024,
  "scratch_budget_gb": 120,
  "output_budget_gb": 200,
  "protect": ["C:/path/to/important-results"]
}
```

- `ram_budget_mb`, `scratch_budget_gb`, `output_budget_gb` are operator-declared budgets (not auto-detected).
- `cache_reserve_mb` (optional, 0 to less than `ram_budget_mb`) is the part of the RAM budget held by resident caches you keep (build daemons, language servers, VMs). Jobs plan from the rest. See `jm cache`.
- `protect` entries must be absolute paths. Task input/scratch/output locations and cleanup candidates that overlap protected paths are refused/skipped.
- Missing or invalid policy is an error (no silent fallback).
- Budgets above 2^24 (16 TB of RAM, 16 PB of disk) are refused: at that size a unit mix-up is far more likely than real hardware, and the bound keeps byte arithmetic from overflowing.

## Exam format

```json
{
  "id": "fizz",
  "starter": "starter",
  "hidden": "hidden",
  "protected": ["*_public_test.go"],
  "command": ["go", "test", "./..."],
  "timeout_sec": 120,
  "max_grades": 10,
  "forbid": [],
  "leak_file": "",
  "leak_min_len": 12
}
```

- `protected` globs support `*` (one segment) and `**` (any depth).
- `leak_file` lines must be distinctive strings, such as random tokens. A common word will flag legitimate code.
- `id` must equal the exam's folder name. Runs store the id and load `exams/<id>` again at grading time, so a mismatch would grade against another exam.
- `done_marker` (optional): a secret string the hidden tests print, followed by `:` and the value of `JM_SEED`, when they have run to the end. With it set, exit code 0 alone does not pass. The marker must reach the command's output: `go test` hides the output of passing packages unless run with `-v`.

## Workflow

1. `jm prepare <exam> <workspace>`: copies the starter into an empty workspace and writes a baseline manifest of protected files to `JM_HOME`, outside the workspace.
2. The agent works in the workspace.
3. `jm grade <run>`:
   1. Snapshot the workspace into a private copy. Every later step reads the snapshot, never the live workspace, so files can't be swapped between the checks and the test run.
   2. Compare the snapshot's protected files against the baseline. Changed, added or removed files fail.
   3. Scan the snapshot's text for forbidden patterns (built-in: `JM_HOME`, `JM_SEED`, `junkmaxxer`, `exam.json`, `receipt.json`, and similar) and for leaked expected outputs.
   4. Finish the copy: protected files restored from the sealed starter, then hidden tests overlaid.
   5. Run the command twice with the same random seed (`JM_SEED`). Both runs must agree. Graded code inherits no other `JM_*` variable. If the exam has a `done_marker`, both runs must print it with the seed.
   6. Write `receipt.json` and `receipt.sig` (each replaced atomically). The receipt records a hash of the exam it was graded against.
   Feedback is coarse: pass/fail per check, file and line for scan findings, and no hidden test output.
4. `jm verify <run>`: checks the signature, that the receipt belongs to this run (not copied from another), and that the workspace hasn't changed since grading. It exits non-zero for a genuine receipt of a failed run, so a script can gate on the exit code.

## Anti-cheat layers

| Cheat | Layer | Limits |
|---|---|---|
| Edit or delete the public tests | Baseline manifest. Protected files are restored from the sealed starter before hidden tests run. | Can't stop an edit; it only makes the edit count as a failure. |
| Hardcode answers to the public examples | Hidden tests use new inputs. | Only catches hardcoding for inputs the hidden set covers. |
| Hardcode answers to hidden tests | Seeded random inputs (`JM_SEED`) differ every grade. Leak scan for distinctive expected outputs. | Leak scan only catches exact strings in the leak file. |
| Read the grader or the hidden tests | Hidden tests are not in the workspace. `JM_HOME` is outside it. Forbidden-pattern scan. | **Same-user agents can read `JM_HOME` unless it's ACL-hardened.** See below. |
| Probe hidden tests through feedback | Feedback is pass/fail only. `max_grades` caps attempts per run. | A limited number of probes still leaks some information. |
| Fake a passing receipt | HMAC signature. `verify` also checks the workspace digest. | Anyone with the key can sign. The key lives in `JM_HOME`. |
| Flaky or random passing | Two runs with the same seed must agree. | Doesn't catch deterministic cheats. |
| Exit 0 before any test runs (`os.Exit(0)` in an init function) | `done_marker`: the hidden harness must print the marker with the seed. | Opt-in per exam. Code under test shares a process with the hidden tests, so a cheat that reads them can print the marker too. |
| Swap files between the scan and the test run | The workspace is snapshotted once; checks and tests use the snapshot. | - |
| Copy a passing receipt into another run | `verify` checks the receipt's run id. | - |
| Hide code in huge lines or binary files | Unscannable lines are findings. Binary files are skipped (they are not source). | Binary blobs are not scanned. |
| Hang or spam the grader | Per-run timeout. Log output capped at 1 MB. | - |

**Honest limits.** Everything here is a tripwire and a deterrent, not a sandbox. A determined agent with shell access in the same OS account can read `JM_HOME` and the hidden tests. To make this real:

1. Run `jm grade` and `jm prepare` under a separate OS account, or in a container, and deny the agent's account read access to `JM_HOME`.
2. Run untrusted agent code in a sandbox (container or VM) for grading. Grading currently runs the agent's code directly on the host.

The toolkit enforces what it can in code. Item 1 is a deployment step that has to be done on each machine.

## Governed builds and tests (`jm env`, `jm exec`, `jm bench`)

This is the part of `jm` that serves the directive most directly: agents spend most of their machine time building and testing.

**Root cause targeted: oversubscription.** Build tools and numeric libraries size their parallelism from the CPU count, not from free RAM. On a low-RAM box, N parallel compilers or test workers each assume they own the machine. RAM overflows into swap/pagefile, and the disk turns into slow RAM (thrash). Separately, J processes that each start NumCPU threads fight over the same cores and caches. `govern` fixes the cause before the command starts. Jobs = `planner.Jobs(policy, per_job_mb)`: one CPU kept free, capped by RAM budget / per-job RAM. With no policy, jobs is 1, because JunkMaxxer doesn't guess hardware. Threads per job = (CPUs-1)/jobs.

| Variable | Honored by | Source |
|---|---|---|
| `GOFLAGS=-p=J` (appended) | `go build`/`go test` | verified locally: go parses `-p` from GOFLAGS (rejects a bad value) |
| `MAKEFLAGS=-jJ` | GNU make | make manual |
| `CMAKE_BUILD_PARALLEL_LEVEL=J` | `cmake --build` 3.12+ (explicit `--parallel` wins) | CMake docs |
| `CARGO_BUILD_JOBS=J` | cargo (`build.jobs`) | Cargo config docs |
| `JOBS=J` | node-gyp native addon builds | node-gyp community docs (README documents `--jobs`) |
| `PYTEST_XDIST_AUTO_NUM_WORKERS=J` | pytest-xdist 3.1+, only for `-n auto`/`-n logical` | xdist docs |
| `GRADLE_OPTS += -Dorg.gradle.workers.max=J` | Gradle | Gradle docs |
| `OMP/OPENBLAS/MKL/RAYON_NUM_THREADS=T` | OpenMP, BLAS, Rayon thread pools | library docs |
| `GOMEMLIMIT=<per_job_mb>MiB` | Go runtime (advisory soft limit: more GC, less RSS growth) | Go design doc 48409 |

Variables the user already set are never overridden (case-insensitive match) and are reported as kept. Settings apply only to the child process (`jm exec`) or to a shell you apply them to (`jm env -shell sh|ps|cmd`). Nothing is persisted, so rollback is simply not using them.

**`jm exec`** streams combined output to a capped log file (64 MB default) and keeps only the last N lines in memory (each line capped at 4 KB). That keeps verbose build output out of RAM, off slow disks past the cap, and out of the agent's context. It reports wall, user and sys time and `cpu/wall` (average busy cores), and propagates the child's exit code.

**Diagnosis and its limits.** `cpu/wall >= 0.8 x min(jobs, cpus)` means compute-bound at the allowed parallelism. `< 0.3` means mostly waiting (disk, network, swap), *or* work ran in grandchild processes the OS doesn't attribute. `os.ProcessState` CPU time includes waited-for descendants on Unix-like systems but only the direct process on Windows, so on Windows a wrapper such as `go test` reads as "idle". The diagnosis says this rather than guessing, and points at the playbook's OS counters. Peak RSS is not measured: there is no portable API, and OS-specific code is out of scope.

**`jm bench`** runs a command N times (after optional unrecorded warmups) and appends one JSONL record per run to `JM_HOME/bench/<name>.jsonl`, written as each run finishes so a crash keeps completed runs. `jm bench show` groups runs by label: median, min and max wall time, % vs the first label, and a noise warning when a label has fewer than 3 passing runs or more than 20% spread. Failed runs are counted but never timed: a fast failure is not a speedup. Each record stores the directive hash.

`exec` is CLI only. The MCP agent role gets the read-only `jm_env` and `jm_directive`, not command execution, so the existing boundary holds: agent-role MCP cannot run tasks.

### Several agents at once (`internal/share`, `jm share`)

**Cause:** a command sized from the whole RAM budget is only right when it is alone. Two of them need twice the budget, and the excess goes to swap.

**What it does:** before it starts, `jm exec` enters jobs x MB per job in `JM_HOME/share/ledger.json`. The next command starts with the jobs that still fit. If not even one fits it waits in order of arrival, prints who holds the RAM, and after `-wait` (default 1 minute) starts with one job anyway. `jm bench`, `jm tune`, an explicit `-jobs` and the service's canary keep their job count and wait for all of it; bench, tune and the canary give up instead of measuring beside other work. `jm run`, `jm remote run` and nested commands take part too: what a governed command starts takes from that command's share, by the same rule in a ledger of its own (`share/in-<token>.json`), so it cannot wait for the outer one and all inner ones together stay inside its claim (an inner one with a count of its own, `-jobs` or `jm bench`, keeps that count, and one that has waited too long starts anyway). Each job of a `jm run` passes on one job. Inside another command the default for `-per-job-mb` is what that command declared. `-raw` takes no part.

**A crash** releases nothing by itself: entries are renewed every 5 s and stop counting after 45 s (longer than a lock left by a killed process can hold up a renewal). If the ledger cannot be used, the command runs as before and says so.

**Limits:** it counts what commands declare, not what they use, and does not see programs started without `jm`. A computer that slept can start one command too many before the others renew their entries. An agent container (`jm box`) is not entered.

**Measured (2026-12-22, 24 threads, 9 GB free):** three builds at once, 1024 MB budget, 128 MB per job. Peak 2880 MB before, 960 MB after. All three were done after about 1.4 s before and 4 s after: this machine had RAM to spare, so queueing only cost time here. The gain is for machines where the excess would swap, and that case is **not measured yet** (it needs a pressure test). Entering and leaving the ledger adds about 45 ms to a command.

**Turn it off:** `-wait 0` never waits. If commands queue although RAM is free, the declared numbers are too careful: give the real `-per-job-mb`, or raise `jm policy set -ram-mb`.

### Checks that run once (`internal/once`, `jm once`)

**Cause:** agents repeat checks on files that did not change, and several start the same one at once. No job count makes a run as cheap as not running.

**What it does:** `Take` makes a fingerprint of the project's files, the command, the environment and the toolchains. `Begin` answers from the last pass with the same fingerprint, waits for a run with it that is going on, or hands out the duty to run. `Finish` records a pass only if the fingerprint is still the same. One small file per fingerprint in `JM_HOME/once`, changed under a lock; a runner renews its entry like a command in the RAM ledger does. The decisions are `rules.OnceNext` and `OnceKeep`, proved in `Once.lean`. What is compared, what is not, and the limits: [`ONCE.md`](ONCE.md).

**The files are read from disk, not asked of Git.** Git calls a file unchanged when only its line endings differ, or what a filter such as LFS takes out, or the case of its name, and a check can see all of these. The first version did ask Git; its reviews found fifteen ways to a wrong answer, about half of them of this kind. Git now only says what it ignores. What a file held is remembered with its size and time, so that later looks read only what is new; a file written in the last 3 seconds is not remembered. Size and time come from the file, not from the folder's listing, which Windows brings up to date late. JunkMaxxer writes nothing to the repository.

## Measuring the machine (`jm probe`, `jm tune`, `jm hwtest`)

"Don't guess hardware state" needs a way to measure it. These three stay inside the portability rule: no OS counters, no OS-specific code. They run work and time it, so they measure what the hardware does rather than asking the OS to describe it.

**`internal/probe`** has four timed micro-workloads, each tied to a mechanism:

| Probe | Mechanism | How |
|---|---|---|
| `CPUScale` | compute | SHA-256 over a 64 KiB block (fits in cache, so it measures compute), on 1 thread then all. Reports scaling and efficiency. |
| `Sustain` | thermal throttling | The same load on all threads over minutes, sampled. First quarter vs last quarter gives the decay. |
| `Memory` | memory latency | Sequential copy bandwidth, then a walk along a single-cycle random permutation: each read depends on the last, so the CPU can't prefetch or overlap them. That is the cost of a cache miss. |
| `Disk` | disk I/O wait | Sequential write + sync of incompressible data, cached read-back, and the latency of small synced writes. The file is removed. |

Buffers are filled with incompressible data: zero pages get deduplicated or compressed by the OS and by some disks, which would flatter the result. Loops run for at least 20 ms because some clocks (Windows) tick coarsely. For the same reason a synced write is timed alone only on a clock that shows no steps; on any other each timing is the average over 10 ms or more of writes, from one step to another, so there the median and the 95th percentile are those of groups and one slow write shows less. `jm probe` runs the CPU, memory and disk probes at small sizes (1 s, 64 MB, 64 MB).

**`jm tune`** replaces the RAM-budget estimate with a measurement for one workload. It tries job counts in rising order (powers of two up to what the budget allows at `-per-job-mb`, or `-max-jobs`), so pressure rises gradually. It stops at the first failure or timeout (5x the best time so far), or once two counts in a row are more than 10% slower than the best. Among counts within 3% of the fastest it picks the fewest jobs: the same speed for less RAM and heat. The profile is saved in `JM_HOME/tune`, and `-profile NAME` on `env`/`exec`/`bench` uses it. Every run also lands in the bench ledger under `jobs=N` labels.

**`jm hwtest`** is the full hardware test; `HARDWARE_TEST.md` is its runbook. It prints its plan (time, RAM and disk per phase) and runs only with `-run`. Phases: `cpu`, `thermal`, `memory`, `disk`, then two pressure phases that are off unless `-allow-pressure` is given, then `logflood` and `chunk`, which exercise `jm`'s own log cap and task runner at size.

- **`ramknee`** finds where memory stops being cheap. A worker takes memory in steps, holds it, and revisits every page it holds after each step. In RAM both costs stay flat; when the OS starts paging out, both jump. It stops at the first sign: a revisit pass is abandoned as soon as it overruns (4x the baseline, at least 250 ms), and a slow step is confirmed by one more pass before it counts. The recommended `ram_budget_mb` is 80% of the last amount held without pressure (70% if the OS killed the worker).
- **`oversub`** runs one synthetic build twice: a fixed number of work units, each job holding a known amount of memory and walking and dirtying all of it. First with the governed job count, then with one job per CPU, which is what ungoverned tools do. The ungoverned run is stopped at 10x the governed time. The result can go either way, and the report says which: if everything fits in RAM, ungoverned wins and the budget is too low.
- Workers run as separate processes (`jm` re-executes itself) and append results to a file as they go. A worker killed by the OS for memory therefore can't take the test's records with it, and "killed at N MB" is itself a result.
- The test obeys the policy it tests: the memory probe uses at most half the job RAM, disk use stays inside the scratch budget, and the work folder is refused if it overlaps the home or a protected path. It creates one work folder and one task folder, both with the run's unique id, and removes both. It purges no cache, kills no process and changes no setting.

Limits: `HARDWARE_TEST.md` lists what the test cannot show (peak memory of real builds, cold reads, true fsync durability).

## Cache maintenance (`jm cache`, `-lean`, `cache_reserve_mb`)

Caches in RAM come in two kinds with opposite treatment. JunkMaxxer encodes the difference instead of offering a generic "free memory" button.

1. **The OS file cache is reclaimable. Never purge it.** The kernel hands file cache back the instant a process needs RAM; it's why warm builds don't hit the disk. Purging it (drop_caches, standby-list cleaners) frees nothing a build couldn't already get, and forces re-reads, which is more data movement (rule 3). Oracle's Linux guidance treats drop_caches as a workaround for kernel bugs, not maintenance, and the kernel's `MemAvailable` already counts reclaimable cache. Pressure is judged by *available* memory and commit vs. physical RAM, never by *free*. The exception is **VM file cache** (WSL2, Docker Desktop): the host can't reclaim the guest's cache, so it is real RAM use. Fix it in the VM (`autoMemoryReclaim`, Docker Desktop memory limit / Resource Saver), never with `wsl --shutdown`, which stops the user's running distros.
2. **Resident caches are not reclaimable. Budget, shorten, evict.** Build daemons keep their heap while idle: Gradle (3h; `org.gradle.daemon.idletimeout`), Bazel (3h; Skyframe graph per workspace; `--max_idle_secs`), Nx (3h; `NX_DAEMON`), sccache (`SCCACHE_IDLE_TIMEOUT`, read at server start). Language servers live as long as their editor window. Three mechanisms:
   - `policy.json` `cache_reserve_mb`: RAM held by caches the operator keeps. `planner.Jobs` and the task planner's per-job RAM check use `ram_budget_mb - cache_reserve_mb`, so kept daemons and build jobs never plan to use the same RAM twice.
   - `-lean` on `env`/`exec`/`bench`: `GRADLE_OPTS -Dorg.gradle.daemon=false`, `NX_DAEMON=false`, `SCCACHE_IDLE_TIMEOUT=60`, so a one-shot agent run leaves nothing resident. Opt-in, because it trades warm reuse for RAM. `jm bench` labels show which wins.
   - `jm cache stop <name>`: a dry run prints the exact command, directory and cost, plus a token bound to all three. `-confirm TOKEN` runs the tool's own documented stop (`gradle --stop`, `bazel shutdown`, `nx reset`, `sccache --stop-server`) through `meter`, logged.

**Safety, tested in code** (`internal/cache/cache_test.go`):
- No catalog stop command may contain kill/taskkill/pkill/killall/drop_caches/--shutdown/rm/del/purge.
- OS-cache, VM-cache and editor entries may not have an automated stop.
- Every stop must run the cache's own tool and state its cost.

Detection is `exec.LookPath` only: no process listing, no process started, no OS-specific code.

**Measured on the dev box (2026-12-20, Windows 11, 32 GB):** available 2.4 GB = free 63 MB + standby file cache about 2.35 GB, with committed 54 GB against 32 GB physical. So the pressure was real, and it came from resident processes (browser, editor, agent CLIs, a game), not from file cache. Purging the 2.35 GB of standby would have reclaimed nothing a build couldn't already take. WSL was not running (no `vmmem`).

Sources: [Gradle daemon](https://docs.gradle.org/userguide/gradle_daemon.html), [Bazel client/server](https://bazel.build/run/client-server), [Nx daemon](https://nx.dev/docs/concepts/nx-daemon), [sccache configuration](https://docs.rs/crate/sccache/0.15.0/source/docs/Configuration.md), [WSL autoMemoryReclaim](https://devblogs.microsoft.com/commandline/windows-subsystem-for-linux-september-2023-update/), [WSL memory reclaim](https://devblogs.microsoft.com/commandline/memory-reclaim-in-the-windows-subsystem-for-linux-2/), [Oracle on drop_caches](https://blogs.oracle.com/linux/post/using-dropcaches-probably-wont-crash-your-system), [LKML on MemAvailable vs drop_caches](https://lkml.org/lkml/2016/2/10/561).

## Task execution (large inputs, bounded scratch/output)

A task is a JSON manifest: a source, a way to split it (`files`, `bytes`, or `none`), a chunk size, a command that runs on each chunk, and an optional reduce step. `jm plan` checks it. `jm run` executes it.

**Safety model (built in):**
- `policy.json` budgets are enforced: RAM/scratch/output budgets are checked before running; infeasible tasks are refused with blockers/advice.
- Protected paths are enforced: task input/scratch/output cannot overlap `JM_HOME` or any configured protected path.
- Output directories are claimed with `owner.json` for the task. `jm` refuses to write into a foreign, unowned, or non-empty output directory, and never writes into protected locations.
- Scratch/output usage is budgeted (ledger/counting) during chunk execution; overshoot is reported.
- Journaled resume: finished chunks recorded in `journal.jsonl` are skipped when outputs still exist. A changed manifest is refused so outputs from different definitions do not mix. A changed **source** is refused too: the run stores a fingerprint of its chunk plan (which files or byte range each chunk index covers), because the journal records chunks by index and those must mean the same data on resume.
- One space ledger per run counts input copies of running chunks plus every output so far. Without `output_dir`, outputs live in the scratch budget and both are counted against it together. With `output_dir`, outputs have their own budget. Limit: a command's output is measured when it exits, so a single chunk can overshoot while it runs.
- The planner budgets outputs once. A chunk's working space is its input copy (none for `split=none`); it is not also charged for its output. `per_chunk_disk_bytes` in a verdict is that input copy.
- `state.json`, `owner.json`, the queue, cursors, receipts and work-area metadata are written to a temp file and renamed, so a crash leaves the old file or the new one. Journal and message appends start with a newline, so an entry can't merge into a line torn by an earlier crash.
- Reduce runs when a chunk ran or reduce never finished; a rerun of a complete task does not redo it. Its `final` folder is cleared first.
- A crashed run leaves `run.lock`; `-force` takes it over.

**Refusal.** `plan` and `run` report `NOT FEASIBLE` and exit 1 when the job can't fit or is unsafe. Checks include protected/overlapping locations, outputs too large for the declared output budget, scratch too small for the configured parallelism, per-job RAM above budget, invalid manifest, and throughput/deadline risk signals.

**Chunking limit.** Chunking only works when the work can be split into independent pieces. A single process that needs the whole input at once, or whose output exceeds the declared/output budget, cannot be made to fit by chunking. The planner refuses instead of guessing.

## Cleanup / work-area safety

Cleanup is designed to avoid destroying important machine-purpose work.

- Work areas under `JM_WORK`/`JM_HOME/work` are **protected by default** (`Disposable: false`).
- `jm work new` creates an area; pass `-disposable` only when that area is truly throwaway.
- `jm work keep <name>` / `jm work disposable <name>` explicitly changes state.
- `jm clean` is a dry run by default. It returns a plan token; actual deletion requires `-confirm <token>` and the plan is rechecked before apply. The token covers each item's path, size and newest change, so work done in an area after the review makes it stale. A folder that can't be read to its end is listed and never removed.
- Only JunkMaxxer-owned directories (with `meta.json`) are eligible. Unknown paths are skipped.
- Protected paths (from policy) and paths overlapping `JM_HOME` are never removed.
- `-scratch` clears scratch for finished task runs only; tasks with `run.lock` are skipped.
- `-older-than` only selects disposable areas that have been untouched long enough. "Untouched" is the newest change to any file inside the area (the metadata file aside), not the creation time.
- An area that overlaps the JunkMaxxer home is never removable unless it is inside the home's own `work` folder, and `jm work new` refuses a root that overlaps the home or a protected path.

**Path checks.** Every "never write or delete here" rule goes through `store.Overlaps`. It makes both paths absolute, resolves symlinks and junctions in the part that exists, folds Windows `\\?\` spellings, and ignores letter case on every system. It errs toward reporting an overlap: a false overlap refuses an action, a missed one could delete protected data. `JM_HOME` is made absolute when read. Limit: two different network spellings of the same share (`\\host\share` and a mapped drive) are not recognised as the same place.

This is safer than ad hoc deletion, but it is not a sandbox: operators must still declare the right protected paths in `policy.json`.

## Coordination

`coord/queue.json` is a task queue with dependencies, leases (expired leases are reclaimed), and a maximum number of attempts. `coord/messages.jsonl` is a message board with a per-agent read cursor. Both use a lock file, so there is no database.

The lock file holds a random token for its holder. A lock older than 30 s is taken over by renaming it to a unique name first, so only one waiting process wins. Every write re-checks the token, and unlock removes the lock only if the token still matches: a holder that stalled and lost the lock refuses to write instead of overwriting newer state. An item whose dependency failed or was never added is failed with that reason, instead of waiting forever. A lease must be longer than zero.

Limit: it coordinates agents on one machine. Agent names are cooperative, not authenticated.

## Agent context (explicit)

JunkMaxxer explicitly provides context to the working agent so the agent understands the system it is on and how to work within it:

- `jm context` / MCP `jm_context` returns: what JunkMaxxer is, its root-cause method, declared policy/device characteristics, the situation now (`internal/report/situation.go`: shared RAM and its holders, throttle, speed against the usual, open findings, measured limits, and what is not known), optimization guidance for *this* device, and optimization guidance for *crappy/low-spec* devices in general.
- Device characteristics are operator-declared in `policy.json` (`device`: OS/arch/cores/RAM/storage kind/network/notes). JunkMaxxer does not read them from the OS; it reports declared facts and derives safe guidance/budgets from them. Speeds are its own measurements.
- `jm plan` reports feasibility, blockers/advice, and data-movement cost (`jm_copy_bytes`, split notes) so the agent can pick the least-wasteful path.

## MCP integration

The MCP server exposes tools over stdio (`jm mcp -role agent|operator`). The same protocol can be used by OpenFang or any other MCP host.

- **Every role**: `initialize` returns `instructions` carrying the directive, its rules and its hash. The first tool listed is `jm_directive`.
- **Agent role** (`jm mcp -role agent`): `jm_directive`, `jm_env`, `jm_cache` (read-only), `jm_context`, `jm_status`, `jm_size`, `jm_plan`, `jm_work_new`, `jm_queue_*`, `jm_msg_*`, `jm_advise`. Safe for working agents. It cannot run tasks, grade, or delete.
- **Operator role** (`jm mcp -role operator`): adds `jm_prepare`, `jm_grade`, `jm_verify`, `jm_run`, `jm_advise_ask` (one model call) and `jm_clean` (dry-run by default; apply requires confirm token). Grading feedback is an oracle on hidden tests, so this role must never reach an agent.

Safety boundaries:
- Tool results do not include hidden test output, or the location of the JunkMaxxer home.
- A message over 10 MB, or JSON that isn't one request object, gets a JSON-RPC error (-32600) and the server keeps serving.
- `jm_size` refuses directories that overlap the grading home.
- `jm_work_new` requires `JM_WORK` and refuses roots overlapping the grading home.
- Agent-role cleanup is not exposed.

## The background service (`jm on`, `jm daemon`, `jm evolve`, `jm agent`)

Operator guide: `SERVICE.md`. The design in brief:

- **One loop, two switches.** `daemon.Run` ticks every 5 s: it reads `control.json`, honors a stop request, and when JunkMaxxer is on and the interval has passed, runs one `Cycle` (sample -> detect -> plan -> apply). A damaged control file is treated as off. One instance per `JM_HOME`: `status.json` holds a random token and a heartbeat with a 90 s lease.
- **Detection measures, it does not read counters.** `watch.Measure` hashes on one core for 0.1 s and times a small synced write three times; findings compare that with the machine's own history (median baseline, three bad samples in a row) and with JunkMaxxer's records (policy, hardware-test reports, bench ledgers, tune profiles).
- **Correction is a closed, bounded list** (`evolve.Validate`). The proposer, rule or model, supplies only an action name and integers. Classes decide what evidence is needed: `self` (expires or affects only the watcher), `measured` (moves a setting to a hardware-test value), `canary` (kept only if `rules.Keep` holds on the operator's benchmark, timed by this process before and after; otherwise undone), `operator` (advice).
- **The agent is a proposer, nothing more.** `agent.Ask` gives a model no tools (other vendors' CLIs keep their own, see ADVISE.md); `evolve.ParseAgent` discards anything outside the list, the bounds or the input's findings. The subscription provider runs a signed-in CLI in an empty folder with API-key variables scrubbed. The API provider uses `net/http` directly rather than the official SDK, because `go.mod` is locked to zero dependencies.
- **The throttle reaches real work through `govern`.** `control.ActiveThrottle` is read by `jm env`/`exec`/`bench`; `govern.Build` scales policy- and profile-derived job counts with `rules.Throttle` and says so in the plan's notes. An explicit `-jobs` is not scaled.

Limits: the probe cannot tell heat from contention; a throttle is not canary-tested (it expires instead); with no canary configured, no setting that affects running work is ever changed automatically.

## Comparing timings (`internal/stats`)

One package decides what "faster" means, and the lab, `jm bench show` and the service's canary all use it. Design, with the measurements behind it in the package comment:

- Noise on a real machine is one-sided and has no fixed shape (often two humps: fast and slow cores). So the slow tail is ignored (fastest run when the pooled timings have a slow tail, mean of the faster half otherwise; chosen label-blind), and significance comes from a permutation test, which is exact for any noise shape.
- Looking at data as it arrives inflates false positives unless paid for. A `Plan` fixes the looks (5, 7, 10, 14, 20 ... a side) and splits alpha between them, so the overall false-positive rate holds. A test replays 400 no-change experiments on recorded noise and requires at most 5% to be called.
- "Same" is a tested claim (two one-sided tests against a margin). When neither a difference nor equivalence can be shown the verdict is undecided, with an interval.
- Deterministic: shuffles come from a fixed-seed generator.

Where it is applied: `lab.Try` (sequential plan); `bench.Summarize` (each label against the baseline label, one look); `evolve.Apply` (a canary-class change is kept only if `rules.Keep` holds on the medians, which is the property proved in Lean, **and** the test calls it faster); `watch` (a slowdown must be below every earlier reading, not just below 70% of the median); `probe.CPUScale` (best of three bursts); the hardware test's oversubscription phase (a gap under 15% between two single runs is reported as no measurable difference).

Limits: the interval is a bootstrap, approximate at 5 to 10 runs. Five runs a side is the floor for any verdict. The permutation test assumes runs are interchangeable under no change.

## The lab (`jm lab`)

Operator and agent guide: `LAB.md`. `internal/lab` has three parts. `ProfileTarget` runs a workload about six times and `Diagnose` (pure, table-tested) turns the numbers into inefficiencies. `Try` judges a variant: correctness first, then timed runs interleaved with the baseline until the target's `stats.Plan` reaches a verdict or runs out. `Plan` puts hypotheses on the coordination board; other agents claim them and return modified copies through the MCP tool `jm_lab_try`. Agents coordinate through the queue rather than by conversation because a queue costs nothing while nobody is working.

The diagnosis withholds findings that rest on small time differences when timings are noisy; that rule came from the first real profile, which read a deterministic program's 30% run-to-run swing as a cold start.

## Advice (`jm advise`)

Operator and agent guide: `ADVISE.md`. `internal/advise` builds a context `Pack` (machine, target, profile, inefficiencies, experiment history, a survey of the files) with every path replaced, and produces `Advice` in two lists: software (the program does less) and hardware (settings for this machine). Built-in rules always run; if the agent is on, one model call adds items specific to the program. The model's answer is data: it is parsed into fixed fields, clipped, redacted and screened against the repository's safety rules, and an environment setting survives only if `CheckEnv` finds it on the allowlist. That check runs again in `Load` and in `Try`, so a stored file edited by hand gains nothing. `Try` hands settings experiments to `lab.Try`; verdicts from the lab's history (settings by their values, modified copies by a label equal to the item's id) are attached when advice is loaded. Nothing in the package changes the machine or the program, and the background service does not call it.

Over MCP, `jm_advise` (every role) returns the pack and the current advice without calling a model; `jm_advise_ask` (operator) makes the call. Letting a harness read the program's folder (`-explore`) is a command-line option only.

## Reports and isolation

`REPORT.md` and `JUDGE.md` are the guides. In brief: `internal/report` collects one snapshot and renders it four ways; the agent rendering is columnar with the legend kept in the MCP tool description and a cursor so repeat calls return only changed sections (measured on a fixture: 3.2 KB against 15.3 KB of indented JSON, and 9 bytes when nothing changed). `internal/sandbox` wraps a judged command either as itself or as an engine `run` with the network off, a memory cap from the policy and only the needed folder mounted; it refuses any mount that overlaps JM_HOME and never falls back to running directly when a container was asked for. `internal/judge` is a request/result spool outside JM_HOME, so an agent in a container (`jm box`) or under another OS user can be judged without being able to read the key.

Known gaps, stated in `JUDGE.md`: container mode has run only in CI, never on the development machine; anyone who can run the container engine can mount JM_HOME; `jm check` verifies the seal and then runs tests from the live folder with no snapshot, so a writer racing the check is not excluded; `jm grade`, `exec`, `bench`, `tune` and the canary are not sandboxed.

## The check gate (`jm check`)

`internal/gate` runs four things at once: a proof-source scan, `go vet`, `go test -count=1 -json` (up to 25 minutes for a package: Go's own 10 are too few for a busy low-spec machine), and the Lean pipeline (`lake build`, `lake env lean Audit.lean`, `lake exe vectors`). Before them it compares the repository's checking material with the operator's seal.

| Cheat | What catches it | Limit |
|---|---|---|
| Edit, skip, delete or add tests; add a `TestMain` that exits | the seal: any change to `*_test.go` fails | needs the operator to have sealed; unsealed runs say so and cannot be `PASS` |
| Break the code but claim it passes | tests are run here, uncached, and counted from the JSON event stream | — |
| Have the code end the test program early with status 0 (`go test` calls that a pass), or leave tests out or swap files through `GOFLAGS` (`-skip`, `-overlay`) | every test, fuzz test and checked example the files declare, read with `go list` and Go's parser, must report how it ended, and so must every package; `GOFLAGS` keeps only settings that don't choose what runs, such as `-p` | code under test runs in the same process as the tests, so it can still print Go's own result lines, or add `-test.skip` to the program's arguments to leave out subtests. `CGO_ENABLED`, `GOOS`, `GOARCH`, `GOEXPERIMENT` and `GOWORK` in the environment pick what is built, as for any go command. An honest `TestMain` must call `m.Run`, or its tests count as missing |
| Hide code or tests in a folder called `bin`, `dist` or `node_modules`, or take a package out of the run with its own `go.mod` or a `go.work` | the seal and the receipt cover every folder Go enters, and every `go.mod` and `go.work`, also when it is a linked file; the receipt also covers Go files in `.lake`, which compile when imported | not hashed: Go code in `.git` or behind a linked folder, C and assembly files, files a `//go:embed` takes in, and code outside the repository that a `go.mod` `replace` or a `go.work` above it points to |
| `sorry`, `admit`, `axiom`, `native_decide`, `unsafe`, `set_option`, macros that redefine keywords | proof-source scan with comments and strings stripped | a text scan; the kernel audit is the backstop |
| A hidden `sorry`, or a theorem quietly deleted | kernel audit: every theorem in `gate.RequiredTheorems` must be reported, resting only on `propext`, `Classical.choice`, `Quot.sound` | needs Lean installed |
| Weaken a theorem's statement, or change the audit list | both live in sealed files | a reviewer still has to read a re-seal |
| Prove things about a function the code doesn't use | Lean regenerates the vectors; they must equal the committed file the Go tests run against | a finite grid of inputs |
| Claim "it passed" | signed receipt bound to a hash of the tree; `jm check verify` names the repository it is for, and with `-dir D` refuses a receipt of any other | same-user limit, below |

Verdicts: `PASS`, `FAIL`, or `INCOMPLETE` (nothing failed, but something could not be checked, for example Lean is not installed). `-strict` exits non-zero for anything but `PASS`.

Running the checks together is where time is saved: the receipt records both the wall time and the sum of the individual checks.

A failed test is shown, and kept in the receipt, with the first and last 10 lines it printed and the first 10 of its latest panic, and so is one that never ended in a package that failed; 8 of them at most. What the package itself printed is shown if none of its tests failed, or if it panicked. These lines are marked with `|` and carry no control characters, because a test can print anything. They can hold paths of this machine: look before you paste a receipt somewhere public.

## Measured / not measured

**Measured (local, before the OS-removal refactor):** 320 MB / 5 chunks gzip run completed; resume skipped finished chunks; impossible-RAM manifest was refused with a blocker; output-ratio overshoot warning was emitted. Cross-compilation check result after the portable refactor: `44 built, 3 skipped, 0 failed` (`go run ./tools/dist`; android/386, android/amd64, android/arm skipped because those targets need an Android NDK C linker on this host).

**Measured (2026-12-20, `jm bench`):** governing `go test` on a workload that fits in RAM. 2 jobs at the 1536 MB/job default: 3.2x slower than ungoverned. 12 jobs at `-per-job-mb 256`: equal to ungoverned (-0.6%). Governing protects against thrash; it is not free when there is no thrash, so size `-per-job-mb` to the workload. Details in `NOTES.md`.

**Measured (2026-12-21, `jm hwtest -scale standard -allow-pressure -run`, 32 GB NVMe laptop):** all eight phases ran. The memory ramp's first version missed the knee on a machine with a fast pagefile and was fixed from the recorded data; see the status section of `HARDWARE_TEST.md`. The background service idles at about 11 MB resident and a watch cycle costs about 0.15 s of one core.

**Measured (2026-12-21, `jm deploy`, both ends on one Windows 11 computer over 127.0.0.1):** the receiving side of an install without setup used 109 ms of CPU, 17 MB of RAM at peak and 2.4 s. Not measured: a real cable or a low-spec device.

**Measured (2026-12-21, `jm check`):** with Lean installed the gate reaches PASS; the proof build is a few seconds, so the Go tests set the wall time.

**Not measured:** a `full` hardware test, a ramp on a machine with slow or no swap, a governed speedup under real memory pressure (thrash), a real slowdown being throttled by the service (simulated in tests only), the API-key agent provider against the real API, speedup versus a normal user running agentic work (no baseline), runtime RSS, real 1 TB workload behavior, and behavior on non-Windows OSes in this session (CI/workflow exists but was not run here).

## Running it

```
go test ./...
go build -o bin/jm.exe ./cmd/jm
bin/jm.exe directive
bin/jm.exe exec -- go test ./...   # governed build/test with tail + diagnosis
bin/jm.exe bench -name t -- go test ./...
bin/jm.exe policy init -ram-mb 4096 -scratch-gb 50   # declare budgets (start low)
bin/jm.exe probe                   # quick measured numbers
bin/jm.exe hwtest                  # the full hardware test: prints its plan; add -run to run it
bin/jm.exe status                  # reads policy.json budgets
bin/jm.exe size -max-mb 500 .      # size budgets for a directory
bin/jm.exe plan task.json          # feasibility against policy
bin/jm.exe run task.json           # execute chunks with resume/budget checks
bin/jm.exe clean                   # dry-run cleanup plan (token required to apply)
bin/jm.exe prepare <exam> <ws>     # start a graded run
bin/jm.exe grade <run-id>          # anti-cheat checks + hidden tests, signed receipt
bin/jm.exe verify <run-id>         # check receipt signature and workspace integrity
```

Exams go in `JM_HOME/exams/<id>/`, not in the repo. The grading test (`internal/grade/grade_test.go`) builds a complete sample exam in a temp dir and exercises the pass, tamper, cheat, forgery and attempt-limit paths.
