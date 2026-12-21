# Notes (JunkMaxxer)

A grab bag of practical notes for squeezing agent performance out of low-spec hardware. Keep entries short, concrete, and dated.

## Principles (the short version)

- **Understand why, then hit the core.** Don't patch surface symptoms. Find the mechanism (compute, memory latency/cache miss, RAM pressure/thrash, disk I/O wait, network latency/bandwidth, thermal throttling) and fix that.
- **Data movement is the hidden tax.** CPUs are fast; waiting on bytes is slow. Minimize how much data moves, how far, and how often.
- **RAM is the budget.** If you blow RAM, the disk becomes your RAM and everything collapses.
- **Disk speed matters more than CPU** for most agent/dev loops on junk machines (installs, builds, indexing).
- **One heavy thing at a time.** Serial beats thrashy-parallel on 4-8GB boxes.
- **Measure, don't vibe.** A 20% "feels faster" that is actually slower is a regression.

## Quick reference: safe parallelism defaults

Start here, then tune based on `BASELINE.md` measurements:

| Machine RAM | Suggested build/test parallelism | Notes |
|---:|---:|---|
| 4 GB | 1 (serial) | Close everything else; expect swap on big tasks |
| 8 GB | 1-2 jobs | Sweet spot for careful serial work |
| 16 GB | 2-4 jobs | Can run editor + agent + small build |
| 32 GB+ | per workload | Still cap if disk is HDD |

Always confirm: if you see sustained swapping/page faults, drop parallelism.

## Common "hidden" resource drains

- Multiple editor windows with language servers/indexers.
- File watchers on large `node_modules` / monorepos.
- Browsers with many tabs (each tab is a process).
- Background sync (OneDrive/Dropbox/iCloud) touching the repo.
- Real-time AV scanning build outputs repeatedly (scope exclusions only with confirmation).
- Shell prompts that run `git status` on huge repos.

## Agent workflow tips

- **Scope first:** run the smallest test/build that proves the change.
- **Cache warm:** prefer incremental builds; avoid `clean` by default.
- **Log to file:** capture long output to a file, then inspect the tail.
- **Fail fast:** run lint/typecheck on changed files before full suites.
- **Chunk work:** break large refactors into small, verifiable steps so you don't lose progress to an OOM/crash.

## Repo hygiene for slow disks

- Keep the working tree on a local SSD if at all possible (biggest single upgrade).
- Don't work out of synced/network folders.
- Periodically check free disk space (build caches grow quietly).
- Prefer shallow clones when full history isn't needed: `git clone --depth 1 <url>` (tradeoff: limited history).

## When to recommend hardware (be honest)

Software tuning has limits. Best ROI upgrades for agent work on junk hardware:
1. **SSD (SATA/NVMe)** if currently on HDD — usually the biggest win.
2. **More RAM** (8GB -> 16GB) — prevents thrash.
3. **Better cooling** — prevents thermal throttling (only if measured).

Only suggest hardware after confirming the bottleneck.

## Scratchpad

- (add dated, machine-specific notes here)
- 2026-12-20: Directive locked in code (`internal/directive`, SHA-256 pinned; entry docs must quote it verbatim; go.mod must stay dependency-free). Added `jm env` / `jm exec` / `jm bench`: build/test parallelism and thread pools capped from the policy RAM budget (root cause: oversubscription -> swap thrash), output streamed to a log with only the tail returned, and a before/after ledger. CPU-time diagnosis is weak on Windows (direct process only); see ARCHITECTURE.md.

  Measured 2026-12-20 (Windows 11, Ryzen AI 9 HX 370, 24 logical CPUs, 32 GB total but ~2.5-3 GB *available* while the user was working (Win32 FreePhysicalMemory, which counts standby cache; truly free was ~60 MB); scratch policy `ram_budget_mb: 3072`). Workload: `go test -count=1` over 14 `internal/` packages (grade excluded), `-n 3 -warmup 1` per label:

  | Label | Command | Jobs | Median wall | vs raw |
  |---|---|---:|---:|---:|
  | raw | `jm bench -name tests -label raw -raw -n 3 -warmup 1 -- go test -count=1 <pkgs>` | 24 (go default) | 2.53 s | baseline |
  | governed | `jm bench -name tests -label governed -n 3 -warmup 1 -- go test ...` | 2 (1536 MB/job) | 8.13 s | +221% (slower) |
  | gov-256mb | `jm bench -name tests -label gov-256mb -per-job-mb 256 -n 3 -warmup 1 -- go test ...` | 12 | 2.52 s | -0.6% (noise) |

  Root cause of the slowdown: no memory pressure on this workload (available RAM stayed ~2.4-2.5 GB), so the 1536 MB/job default over-capped parallelism. Fix: `-per-job-mb` sized to the workload (go test packages need tens of MB). `jm env` now warns when RAM, not CPU, sets the cap. **Not shown:** a speedup from governing. That needs a workload that actually thrashes, which was not forced on the user's active session.
- 2026-05-13: `jm` is intentionally portable (no OS-specific code/build tags/probes). Machine limits come from `JM_HOME/policy.json`. Cleanup is safety-first: work areas are protected by default, only JunkMaxxer-owned disposable areas are planned, protected paths are never removed, and deletion requires a dry-run plan token (`jm clean -confirm <token>`). OpenFang is only an example MCP host integration.
- 2026-12-20: Cache maintenance added (`jm cache`, `-lean`, policy `cache_reserve_mb`). Measured on the dev box: `Available MBytes` 2411 = free+zero 63 MB + standby about 2348 MB; committed 54 GB vs 32 GB physical (commit limit 75 GB). Root cause of pressure: resident processes, not file cache. Purging standby would gain nothing and add disk re-reads. WSL not running, no `.wslconfig`. Not measured: keep vs lean daemon timing (no Gradle/Bazel/Nx/sccache installed here).
- 2026-12-21: Two independent code reviews found 24 real defects; all fixed with regression tests. The ones that change behavior: path-overlap checks now resolve symlinks/junctions, fold case and `\\?\` paths (a relative `JM_HOME` used to disable them); a task refuses to resume if its source changed; outputs count against a shared scratch budget; the planner no longer counts a chunk's output twice (it refused tasks that fit); `-older-than` uses the newest change in an area, not its creation time; the coordination lock carries a holder token; grading checks a snapshot instead of the live workspace; `jm verify` exits non-zero for a failed run's receipt; exam `id` must match its folder; optional exam `done_marker`.
- 2026-12-21: Added `jm probe`, `jm tune` (+ `-profile`), `jm hwtest`, `jm policy init/set/show`. **Small tests only**: the hardware test has run at smoke scale (2 s, a few MB) and its pressure phases only with a 32 MB ceiling in unit tests. No `standard`/`full` run exists yet; `HARDWARE_TEST.md` is the runbook. Smoke-scale numbers from the dev box are not a baseline (1 s of CPU, 16 MB of memory): do not copy them into `BASELINE.md`.
