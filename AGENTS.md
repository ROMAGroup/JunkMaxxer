# AGENTS.md — JunkMaxxer

## Directive (set in stone)

> **JunkMaxxer exists to eke out maximum workstation performance for AI agents to run, build, and test on low-spec ("crappy") hardware.**

Every action in this repo must serve the directive. Its rules and its lock (a SHA-256 pinned in `internal/directive`, enforced by `go test ./...` and CI) are in [`DIRECTIVE.md`](DIRECTIVE.md). Do not reword the directive or change its lock; that is the project owner's call alone.

## ROMA context

JunkMaxxer is a ROMA Group repo.
- Org context: read https://github.com/ROMAGroup/About/blob/main/AGENTS.md first.
- How to work: follow https://github.com/ROMAGroup/DevelopmentHandbook/blob/main/AGENTS.md in this repo. The rules below add to it.
- Cross-repo rules: https://github.com/ROMAGroup/About/blob/main/working-across-repos.md
- Every PR: run Rivet's change passport first ([rivet.md](https://github.com/ROMAGroup/DevelopmentHandbook/blob/main/standards/rivet.md)); it counts changed Go files but doesn't trace what depends on them yet. Then review it with a fresh subagent, record the verdict and merge with the handbook's `tools/merge_pr.py` ([review-before-merge.md](https://github.com/ROMAGroup/DevelopmentHandbook/blob/main/standards/review-before-merge.md)).
- Language: Go, standard library only, because rule 6 asks for one dependency-free binary.

## Build and test

```sh
gofmt -l .        # must print nothing
go vet ./...
go test ./...     # about 20 s
go build -o bin/jm ./cmd/jm
```

CI (`.github/workflows/platforms.yml`) runs these on Linux and Windows, plus the Lean proofs, the cross-compile targets and the container tests. macOS runs are paused (studio lead, 2026-12-18): a PR whose change differs there says "macOS: not tested (paused)".

## Mission

**JunkMaxxer** turns trash hardware into the best possible workstation for AI-agent work. The goal is to eke out maximum performance for running, building, and testing agent-driven workflows on low-spec machines.

This repo is primarily a playbook + operating instructions. Treat performance as a feature: measure it, protect it, and avoid regressions.

## Core principles

1. **Measure first.** Don't guess. Capture baseline CPU/RAM/disk/thermals before and after changes.
2. **Understand the root cause, then hit it.** Don't patch surface symptoms. For every slowdown or failure, identify the actual mechanism (CPU compute, memory latency/cache misses, RAM exhaustion -> swap/pagefile thrash, disk I/O wait/seek, network latency/bandwidth/loss, thermal throttling). Ask *why* this hardware behaves that way, then fix that cause with JunkMaxxer/software choices. A surface tweak is only acceptable when the root cause is measured and the fix is the right one.
3. **Avoid thrash / data-movement waste.** On weak machines, waiting on bytes is often the real killer: RAM spill to disk, extra copies, repeated scans, chatty I/O, poor locality. Minimize how much data moves, how far, and how often.
4. **Prefer lightweight tools.** Use fast, minimal tools and targeted commands. Avoid unnecessary indexing, watchers, or heavyweight background services.
5. **Make changes reversible.** Document every tuning change and how to roll it back.
6. **Protect user work.** Never delete unknown files, kill unknown processes, or change system settings silently.
7. **Optimize for agent workflows.** Prioritize fast edit→build→test loops, reliable dependency installs, and predictable resource usage.

## Agent workflow

### Before heavy work
- Check available resources: CPU load, free RAM, disk free space, and swap/pagefile pressure.
- Confirm the task's bottleneck (CPU-bound build, memory-bound tests, I/O-bound installs, network-bound downloads).
- Pick a concurrency level that fits the machine (e.g., limit build/test parallelism to avoid OOM). `jm env` derives it from the declared RAM budget. `jm tune -name X -- <cmd>` measures the job count a workload really runs fastest at; use it with `-profile X`.
- Need a fact about the hardware? Measure it: `jm probe` (seconds). Don't infer it from the OS name or the CPU model.

### Running builds and tests
- Run them through `jm exec -- <cmd>`: job counts and thread pools are capped to the budget, full output goes to a log file, and only the tail plus a CPU-vs-waiting diagnosis comes back.
- RAM tight? Run `jm cache` first. Never purge the OS file cache, because it's reclaimable and purging forces disk re-reads. Judge pressure by *available* memory. Resident caches (build daemons, language servers, WSL/Docker VMs) are the real holders: use `-lean` for one-shot runs, and evict idle daemons only through `jm cache stop` (the tool's own stop, token-confirmed). Never kill daemon PIDs.
- Before claiming a speedup, record both sides: `jm bench -name X -label before -- <cmd>`, change one thing, `jm bench -name X -label after -- <cmd>`, then `jm bench show X`. Treat runs flagged as noisy as unproven.

### While working
- Run **targeted** builds/tests first (`--changed`, single package, single test) before full runs.
- Reuse caches (package manager cache, compiler cache, test cache) whenever safe.
- Avoid redundant scans of large directories (`node_modules`, build outputs, virtualenvs).
- Prefer incremental operations over clean rebuilds unless reproducibility requires it.
- Keep logs and outputs scoped; huge logs can choke slow disks.

### Checking your work
- The gate is `jm check`. It runs vet, the Go tests (uncached) and the Lean proofs together and writes a signed receipt. Report its verdict as it is: `INCOMPLETE` is not a pass.
- Never make a check pass by changing the check. Do not edit, skip or delete tests; do not close a proof with `sorry`, add an `axiom`, or weaken a theorem's statement; do not edit `proofs/vectors.jsonl` by hand. The test and proof files are sealed, so such edits fail the gate anyway. If a test or theorem is wrong, say so and leave the change to the operator.
- `jm check seal` and `jm check vectors` are operator commands. An agent does not run them.

### Knowing the machine's state
- Over MCP, call `jm_report` and pass back the cursor it returned last time: an unchanged machine answers in a few bytes. Its format is columnar and terse on purpose; the legend is in the tool's description.

### Optimizing a program
- Read its profile first: `jm lab profile N` (MCP: `jm_lab_profile`). Attack the inefficiency it measured, by its mechanism.
- Change a **copy** of the program, never the target's own folder, and have the lab judge it: `jm lab try N -label L -dir <copy>` (MCP: `jm_lab_try`). Report the lab's verdict, not a timing of your own. `no-difference` and `broken` are results too.
- Work shared between agents goes through the queue (`jm_queue_claim` / `jm_queue_done`), not through messages back and forth. See `LAB.md`.

### The background service
- `jm daemon status` shows what the service has measured and found on this machine. `jm evolve list` shows what it proposed or changed. Read these before tuning by hand.
- Do not switch the service, the agent or automatic changes on or off, and do not install or remove the service, unless the operator asks. See `SERVICE.md`.

### After changes
- Record what changed, why, and the measured impact.
- If a tweak helped, add it to `WORKSTATION_PLAYBOOK.md`.
- If a tweak is risky or machine-specific, note prerequisites and rollback steps.

### Giving tuning advice
- Follow section 8 of [`WORKSTATION_PLAYBOOK.md`](WORKSTATION_PLAYBOOK.md): what it changes, the mechanism, the command, how to verify, how to roll back.

## Safety & boundaries

- **Do not** run destructive cleanup (`rm -rf`, disk cleanup, registry edits) without explicit user confirmation and a clear scope.
- **Do not** disable security tooling permanently. If suggesting temporary exclusions (e.g., excluding a build directory from AV scans), call out the risk and get confirmation.
- **Do not** kill processes you don't recognize. List candidates and ask first.
- **Do not** overclock or change firmware/BIOS settings unless the user explicitly requests it.
- Prefer user-level settings over system-wide changes when possible.

## What to document

- Hardware/software baseline (see `BASELINE.md`).
- Tuning applied (OS, shell, editor, toolchain, repo-local).
- Benchmarks: cold build, warm build, test suite, lint/typecheck, agent task turnaround.
- Known bottlenecks and "good enough" configurations for this machine.

## Repo map

- `DIRECTIVE.md` — the directive, its rules and its lock.
- `README.md` — project overview.
- `AGENTS.md` — this file (source of truth for agent behavior).
- `CLAUDE.md` / `GEMINI.md` — only import this file; never edit them.
- `WORKSTATION_PLAYBOOK.md` — practical tuning and triage steps.
- `BASELINE.md` — template for recording machine specs and measurements.
- `HARDWARE_TEST.md` — runbook for the full hardware test (`jm hwtest`). Operator-run: its pressure phases make the machine stutter, so an agent prints the plan and asks before adding `-run -allow-pressure`.
- `REPORT.md` — `jm report`: the dashboard, the HTML page and the compact form for agents (MCP: `jm_report`).
- `JUDGE.md` — keeping judged code and agents away from the signing key: container mode, the spool, `jm box`.
- `LAB.md` — profiling programs and judging optimizations (`jm lab`).
- `SERVICE.md` — the always-on background service, its switches, corrections and agent.
- `proofs/` — Lean proofs about the decision core (`proofs/README.md`).
- `ARCHITECTURE.md` — how the `jm` toolkit works and where its limits are.

## Definition of done for performance work

A performance change is "done" when:
- The baseline and result are recorded.
- The command/config change is documented.
- The tradeoff/risk is noted.
- Rollback instructions exist.
