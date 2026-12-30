# Workstation Playbook (JunkMaxxer)

Practical, low-risk ways to squeeze performance out of weak hardware for AI-agent work (running, building, testing). Favor **measured, reversible** changes.

> Rule of thumb: the biggest limiter is usually **data movement**, not CPU math. CPUs are fast; waiting on bytes is slow. Minimize **how much** data moves, **how far** (cache/RAM/SSD/HDD/network), and **how often** (copies, rescans, swap, chatty I/O). On junk hardware that shows up as **thrash** (RAM exhaustion -> swap/pagefile churn -> disk I/O saturation). Fix that first.

---

## 0. Systematic method (root cause, not surface patches)

For every slowdown, use this loop. The goal is to attack the core inefficiency with JunkMaxxer/software, not just mask symptoms.

1. **Measure the symptom.** Capture baseline (CPU, RAM/swap, disk busy/latency, network, thermals, wall-clock) for the exact workflow.
2. **Understand *why*.** Identify the mechanism, not the label:
   - CPU busy but useful work done -> compute-bound.
   - CPU low but slow -> waiting on data (disk/network/RAM latency) or lock contention.
   - RAM near limit + swap/page faults climbing -> memory pressure; disk becomes “slow RAM” (thrash).
   - Disk busy/long queue -> I/O-bound; random small I/O on HDD is worst-case.
   - GPU idle/VRAM full -> wrong bottleneck or memory spill.
   - Fast then slow -> thermal throttling or cache exhaustion.
3. **Hit the root cause.** Pick the fix that changes that mechanism (cap parallelism to stop thrash, move hot data to fast local disk, chunk to bound working set, reuse caches to avoid repeated bytes, change split/copy path, reduce payload/round trips). Don’t stack random tweaks.
4. **Use JunkMaxxer where it applies.** Declare real budgets in `policy.json`; run `jm plan` to see feasibility + data-movement cost; use `jm run` for chunked/resumable execution; use `jm size`/`jm clean` (dry-run first, token-confirmed) to control space safely.
5. **Measure after.** Same workload, before/after numbers.
6. **Keep or roll back.** Record what changed, why it addressed the cause, the measured impact, and rollback.

## 0.1 Triage: what's the bottleneck?

Run a quick snapshot before changing anything.

### Windows (PowerShell)
```powershell
# CPU / RAM / OS
Get-CimInstance Win32_OperatingSystem | Select-Object Caption, Version, OSArchitecture, TotalVisibleMemorySize, FreePhysicalMemory
Get-CimInstance Win32_Processor | Select-Object Name, NumberOfCores, NumberOfLogicalProcessors, MaxClockSpeed

# Disk type/space
Get-PhysicalDisk | Select-Object FriendlyName, MediaType, Size, HealthStatus
Get-Volume | Select-Object DriveLetter, FileSystem, SizeRemaining, Size

# Top memory consumers
Get-Process | Sort-Object WorkingSet64 -Descending | Select-Object -First 15 Name, Id, @{n='RAM(MB)';e={[math]::Round($_.WorkingSet64/1MB)}}
```

### Linux
```bash
uname -a
lscpu | egrep 'Model name|CPU\(s\)|Thread|Core'
free -h
lsblk -o NAME,MODEL,SIZE,ROTA,TYPE,MOUNTPOINT
df -hT
ps aux --sort=-%mem | head -n 15
```

### macOS
```bash
sw_vers
sysctl -n machdep.cpu.brand_string hw.memsize
df -h
top -o mem -l 1 | head -n 20
```

**Interpretation**
- **Free RAM low / heavy pagefile use** -> cap parallelism, close background apps, add/switch to SSD swap, reduce watchers.
- **Disk is HDD / 100% busy** -> avoid clean builds, cache deps, move workspace to SSD, limit indexing/AV scans (carefully).
- **CPU pegged but RAM fine** -> lower build/test parallelism slightly, prefer incremental builds, use faster compiler flags only if safe.

Record findings in `BASELINE.md`.

### Measure instead of inferring (all OSes)
The commands above tell you what the OS reports. These tell you what the hardware does:
```bash
jm probe                 # ~5 s: CPU scaling across cores, cost of a cache miss, disk write speed and fsync latency
jm probe -dir /path/to/workspace     # measure the disk the repo lives on
jm hwtest                # the full test (prints its plan; -run to run): thermals, the real RAM limit, governed vs raw
```
- **Safe/reversible:** `jm probe` uses 64 MB of RAM and writes then removes a 64 MB file. `jm hwtest` is described in `HARDWARE_TEST.md`; its memory-pressure phases are off unless you pass `-allow-pressure`.

---

## 1. Quick wins (highest payoff, lowest risk)

### 1.1 Free the RAM ceiling
- Close browsers, chat apps, IDEs you aren't using. Browsers can eat GBs.
- Keep **one** editor window and **one** terminal session when possible.
- Disable auto-start apps you don't need (user-level first).

**Windows:** Settings -> Apps -> Startup (toggle off non-essentials).  
**Linux:** check `systemctl --user list-unit-files --state=enabled` and your desktop's Startup Applications.  
**macOS:** System Settings -> General -> Login Items.

### 1.2 Stop build/test thrash (cap concurrency)
Run fewer things at once. A slow, finished build beats a fast OOM.

- **Node/JS:** `npm test -- --runInBand` (Jest) or set `--maxWorkers=50%`; limit bundler parallelism.
- **Make/C/C++:** `make -j2` (or `-j1` on 4GB machines) instead of unbounded `-j`.
- **Gradle:** `org.gradle.workers.max=2`, `org.gradle.parallel=false` in `gradle.properties` (project-local).
- **Cargo (Rust):** `CARGO_BUILD_JOBS=2 cargo build` or set in `.cargo/config.toml`.
- **pytest:** avoid `-n auto` on tiny machines; prefer `-n 2` or no xdist.
- **Go:** `GOMAXPROCS=2` to limit CPU/RAM pressure when needed.

Rule: start at `parallelism = physical_cores - 1`, drop to `1-2` if swapping.

**With JunkMaxxer (all of the above in one step, from the declared RAM budget):**
```bash
jm env                              # show the caps and why (GOFLAGS -p, MAKEFLAGS, CARGO_BUILD_JOBS, CMAKE_BUILD_PARALLEL_LEVEL, JOBS, PYTEST_XDIST_AUTO_NUM_WORKERS, GRADLE_OPTS, OMP/BLAS/Rayon threads, GOMEMLIMIT)
jm exec -- make                     # run governed; full log to a file, tail + diagnosis printed
jm env -shell sh   > jm-env.sh      # or apply to a shell: sh | ps (PowerShell) | cmd
```
- **Root cause:** oversubscription. Tools size themselves from CPU count, not free RAM, so the RAM overflows into swap (thrash).
- **Safe/reversible:** child-process or current-session only; variables you already set are left alone.
- **Verify:** `jm bench -name build -label before -raw -- make` then `jm bench -name build -label after -- make`, then `jm bench show build`.
- **Rollback:** run without `jm exec` / open a new shell.

**Do not run what is already known (`jm once`):**
```bash
jm once -- <test command>           # nothing runs if it passed on the same files; several who ask at once share one run
```
- **Root cause:** agents repeat checks on files that did not change, and start the same one side by side.
- **Measured (laptop, 12 threads, 8 GB):** a repeat 0.16 s instead of 4.6 s; three at once 5.6 s instead of 14.1 s.
- **Tradeoff:** the first look reads the whole project (240 files 2.9 s, 20,000 files 47 s), and it cannot see a network or a database. When to use it and when not: `ONCE.md`.
- **Rollback:** use `jm exec` instead; `jm once -clear` removes what was kept.

**A command that ran out of time must give its RAM back (`-timeout`):**
- **Root cause:** ending `go test`, `make` or an agent CLI leaves the test programs and compilers it started, with their RAM and cores, while the next command already gets the budget.
- **Measured (32 GB PC):** a test that holds 400 MB, stopped after 8 s: 442 MB stayed in use before, nothing now.
- **Tradeoff:** stopping takes about half a second longer, and a build daemon that the stopped command itself had started ends too.
- **Rollback:** `proc.Command` in `internal/proc/tree.go` is the one place; without its `Cancel` only the command ends.

**The RAM-budget rule is an estimate. Measure the real answer for workloads you run often:**
```bash
jm tune -name build -per-job-mb 800 -- make      # tries 1, 2, 4, ... jobs; stops once more jobs stop helping
jm exec -profile build -- make                   # runs with the measured job count
jm tune show build
```
- **Root cause:** the rule divides the RAM budget by a guessed per-job size. Guess too high and a workload that fits in RAM runs with too few jobs (measured: 3.2x slower on `go test`).
- **Safe/reversible:** the sweep rises gradually and stops at the first failure or once two counts in a row are slower. A profile is one small file in `JM_HOME/tune`; delete it to roll back.

### 1.3 Prefer targeted loops
- Test one file / one package before the whole suite.
- Use watch modes sparingly (watchers consume RAM/CPU on weak disks).
- Don't `clean` unless you must; incremental is king on slow disks.

### 1.4 Keep the workspace lean
- Avoid running agents inside directories with huge trees (Downloads, synced cloud drives).
- Exclude massive folders from search/indexing where possible: `node_modules`, `.git` (careful), build outputs, `.venv`.
- Keep the active repo on the fastest local disk (SSD when available), not a network/synced folder.

### 1.5 Cache maintenance: caches that take up RAM

"My RAM is full of cache" means two different things, and they need **opposite** treatment.

| Cache | Examples | Reclaimable? | Maintenance |
|---|---|---|---|
| **OS file cache** | Windows standby list, Linux page cache, macOS file-backed memory | **Yes.** The kernel hands it back instantly. | **Leave it alone.** Never purge it with drop_caches, standby-list cleaners or "RAM boosters": that only makes the next build re-read from disk. |
| **VM file cache** | WSL2 (`vmmem`), Docker Desktop VM | **No.** The host can't reclaim the guest's cache. | WSL: `.wslconfig` `[experimental] autoMemoryReclaim=dropcache`. Docker Desktop: lower the memory limit, enable Resource Saver. |
| **Resident daemon caches** | Gradle daemon, Bazel server, Nx daemon, sccache server | **No.** The heap stays allocated while idle (Gradle/Bazel/Nx: up to 3h). | Budget the ones you keep, shorten idle lifetimes, use lean mode for one-shot runs, and evict idle ones with the tool's own stop. |
| **Language servers** | tsserver, gopls, rust-analyzer, pyright | **No.** One per language per open workspace. | One editor window; close unused workspaces; exclude `node_modules`/build output from watching. |

- **Root cause:** RAM held by caches that *can't* be reclaimed pushes build/test jobs into swap (thrash). Caches that *can* be reclaimed aren't the problem, and purging them adds disk reads (more data movement).
- **Measure first: available, not free.**
  - Windows: `Get-Counter '\Memory\Available MBytes','\Memory\Standby Cache Normal Priority Bytes','\Memory\Committed Bytes','\Memory\Commit Limit'`
  - Linux: `grep -E 'MemAvailable|^Cached|SwapFree' /proc/meminfo`
  - macOS: `vm_stat; memory_pressure`
  - Real pressure = low *available* plus commit near or over physical RAM.
- **With JunkMaxxer:**
  ```bash
  jm cache                              # which RAM caches apply here (tools on PATH), how to measure/maintain/evict each
  jm cache stop gradle-daemon           # dry run: shows the exact command, its cost, and a token
  jm cache stop -confirm <token> gradle-daemon   # runs the tool's own `gradle --stop`; never kills a PID
  jm exec -lean -- ./gradlew test       # one-shot run leaves no daemon behind (GRADLE_OPTS daemon=false, NX_DAEMON=false, SCCACHE_IDLE_TIMEOUT=60)
  ```
  For daemons you keep on purpose, declare their RAM in `policy.json`: `"cache_reserve_mb": 1024`. Jobs are then planned from `ram_budget_mb - cache_reserve_mb`.
- **Tradeoff:** an evicted or lean daemon makes the next run cold (JVM start, graph reload). Measure both:
  ```bash
  jm bench -name gtest -label keep -- ./gradlew test
  jm bench -name gtest -label lean -lean -- ./gradlew test
  jm bench show gtest
  ```
- **Safe/reversible:** `jm cache` is read-only. `stop` is token-confirmed and uses only the tool's documented stop command. Lean mode affects the child process only.
- **Rollback:** nothing persists. The next build restarts its daemon. For WSL, remove the `.wslconfig` line.

### 1.6 Reduce data movement (the overlooked limiter)
- **Distance:** keep hot inputs/outputs local; avoid network drives for scratch; don't let RAM spill to disk.
- **Amount:** keep working sets small (chunk big jobs, stream, avoid duplicate full copies, keep artifacts/logs bounded).
- **Frequency:** reuse caches and resumes; avoid repeated scans/copies; batch I/O.
- **Measure:** watch page faults/swap, disk busy/queue, bytes read/written, and wall-clock. A busy CPU with low useful throughput often means the system is waiting on data.
- **JunkMaxxer task knob:** prefer `split=none` when the command can read the source in place (no jm-side copy). Use `files/bytes` when you need isolation/bounded chunks; `jm plan` reports the extra copy bytes.

---

## 2. OS-level tuning (safe, reversible)

### Windows
- **Power mode:** Settings -> System -> Power -> Power mode = *Best performance* (when plugged in).
- **Virtual memory:** let Windows manage pagefile automatically unless you have a measured reason to change it. If you must set manually, document the old value first.
- **Storage Sense:** enable cautiously for temp files only; do NOT auto-delete Downloads/Repos.
- **Disable heavy indexing for build dirs:** Indexing Options -> modify to exclude large build folders (keeps search usable elsewhere).
- **Defender (ONLY with confirmation):** consider a *temporary, scoped* exclusion for a specific build directory if scans are clearly the bottleneck. Never disable real-time protection globally.

**Verify impact**
```powershell
# quick check: is disk pegged / pagefile active?
Get-Counter '\Memory\Pages/sec','\PhysicalDisk(_Total)\% Disk Time','\Processor(_Total)\% Processor Time' -SampleInterval 2 -MaxSamples 5
```

### Linux
- **Swappiness:** lower tends to keep apps responsive when you have some RAM but a slow disk (measure). Check: `cat /proc/sys/vm/swappiness`. Temporary: `sudo sysctl vm.swappiness=10` (reversible on reboot).
- **zram:** great on low-RAM systems (compressed swap in RAM). Prefer over swapping to HDD.
- **I/O scheduler:** for HDD, `mq-deadline`/`bfq` can help; for SSD, default is usually fine.
- **Disable unused services:** only ones you recognize; document before/after.

### macOS
- Keep 10-20% disk free (macOS needs swap/filecache headroom).
- Avoid heavy Spotlight indexing on build trees (System Settings -> Siri & Spotlight -> Spotlight Privacy) if needed.
- Use Activity Monitor to confirm swap pressure before tuning.

---

## 3. Toolchain & package-manager hygiene

- **Pin versions** to avoid surprise heavy upgrades on weak machines.
- **Use lockfiles** and cached installs (`npm ci` with cache, `pip install --no-index` when cached, etc.).
- **Avoid global watchers.** Prefer on-demand commands.
- **Limit editor extensions.** Language servers, indexers, and telemetry can overwhelm 4-8GB machines. Keep only what's needed for the active task.
- **Use lightweight shells/terminals.** Fancy prompts that run git status on huge repos can lag every command (consider disabling in large repos).

Handy checks:
```powershell
# Windows: show large caches you might relocate/clean (inspect only)
Get-ChildItem $env:LOCALAPPDATA -Directory | Sort-Object LastWriteTime -Descending | Select-Object -First 10 Name, FullName
```
```bash
# Linux/macOS: common cache locations (inspect only)
du -sh ~/.cache/* 2>/dev/null | sort -h | tail -n 15
```

---

## 4. Agent-specific practices

- **One heavy task at a time.** Don't run tests, a dev server, and a production build simultaneously on 8GB-or-less machines.
- **Prefer CLI over IDE tasks** when the IDE is already memory-hungry.
- **Scope searches.** Search specific dirs/filetypes instead of the whole drive.
- **Stream/trim output.** Pipe verbose commands to a file and inspect the tail; don't flood the terminal.
- **Use background jobs deliberately.** A "background" dev server still consumes RAM.
- **Choose the right model/tool for the job.** Smaller/faster agent passes for routine edits; save heavy runs for when needed.

---

## 5. "If the machine is drowning right now"

1. Stop the current heavy command (Ctrl+C) if it's swapping.
2. Check top RAM hogs; close non-essential apps.
3. Re-run with lower parallelism (`-j1`/`--runInBand`).
4. Confirm disk free space (>10-15% free).
5. Reboot only as a last resort (it hides the cause; measure first if possible).

---

## 6. Measuring improvement (make it real)

For any change, capture before/after:
- **Build:** cold build time, warm/incremental build time.
- **Tests:** single-test time, full-suite time, peak RAM.
- **System:** peak CPU, peak RAM used, disk busy %, page faults/swap.

Simple timing:
```powershell
Measure-Command { <your-build-or-test-command> | Out-Host }
```
```bash
/usr/bin/time -v <your-build-or-test-command>   # Linux
# or
 time <your-build-or-test-command>
```

Log results in `BASELINE.md` (or a dated note) with the exact command and machine state.

**With JunkMaxxer:** `jm bench` does the bookkeeping. It takes repeated runs, records each to a ledger, and gives medians, spread, and % change per label:
```bash
jm bench -name tests -label before -n 5 -warmup 1 -- go test ./...
# make ONE change
jm bench -name tests -label after  -n 5 -warmup 1 -- go test ./...
jm bench show tests                 # flags labels with <3 runs or >20% spread as noise
```

---

## 7. Known tradeoffs

- **Lower parallelism** = slower peak throughput but avoids OOM/thrash (usually faster end-to-end on junk hardware).
- **Disabling indexing/AV scanning for build dirs** = faster builds but more manual hygiene / slightly higher risk (scope it narrowly, get confirmation).
- **Aggressive caching** = faster repeats but can hide stale-build issues; know how to clean the specific cache.
- **zram/swap tuning** = more headroom but not a substitute for real RAM.

When in doubt: pick the reversible option and measure.

---

## 8. Giving tuning advice

For agents and people recommending a change to someone's machine. Each recommendation says:
1. What the change does.
2. The root cause it hits (compute, memory latency/cache misses, RAM pressure -> thrash, disk I/O wait, network latency/bandwidth, thermal throttling), and why.
3. The exact command or setting, with OS-specific steps where Windows, Linux and macOS differ.
4. How to verify it: a before/after measurement.
5. How to roll it back.

- Don't guess hardware state: collect CPU, RAM, disk type and OS first.
- Label each suggestion safe/reversible or risky/system-wide. When several work, put the lowest-risk, highest-payoff one first, and separate quick wins from deeper fixes.
- Prefer checklists and copy-paste commands, tables for measurements, and a short "if you only do 3 things" list for an overwhelmed machine.
- Don't recommend heavyweight tools or more background load on a machine that is already struggling.
- Diagnostic scripts are read-only by default.
