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
- 2026-12-21, later: the `standard` hardware test with pressure has now had one real run, on a 32 GB laptop (this replaces "no `standard` run exists" above). It showed the memory ramp missing the limit on a machine with a fast NVMe pagefile; fixed. Never run: the `full` scale, and any real low-spec machine.
- 2026-12-21: The owner replaced directive rule 6 (always on, near-zero idle cost); the change log is in `DIRECTIVE.md`. The directive sentence did not change.
- 2026-12-21: `jm check` needs Lean on PATH to reach `PASS`; in a shell opened before Lean was installed, add `$HOME/.elan/bin`. Real-container tests for `jm judge` and `jm box` run in the CI `container` job, because the development machine has no container engine.
- 2026-12-21: Rebuilding `bin/jm` does not update a running service, which keeps its own copy; `jm daemon install -apply` replaces and restarts it.
- 2026-12-21: Added `jm deploy` / `join` / `devices` (`DEPLOY.md`). Proved in Lean before testing; end-to-end runs then found what proofs cannot see: updating a device left the background service on its old copy (fixed: `jm daemon update`), and Microsoft Defender removed the 32-bit Windows build as `Trojan:Win32/Bearfoos.A!ml`, a machine-learning verdict taken to be a false positive because the file is built from this source. The 64-bit build is therefore the first download, and a stick picks by processor. **Open:** 32-bit Windows devices may still hit this; a real second device, cable, ssh server, Linux and macOS are untested.
- 2026-12-21: `TestACableThatKeepsFallingOut` once failed under load because its proxy reset connections, which throws away bytes the receiver has not read yet. It now has a clean-cut case with a tight byte bound and a reset case that checks completion only.
- 2026-12-21, later: Defender's `Bearfoos.A!ml` verdict also hit 64-bit builds (`bin/jm.exe`, quarantined; the installed service copy, blocked; new builds of `cmd/jm`, blocked) on the development machine, so "only the 32-bit build" in the entry above no longer holds. The stripped builds made by `jm deploy kit` scanned clean the same evening. **Open:** submit the file to Microsoft as a false positive; code signing.
- 2026-12-21, later: first install on a second physical device, from the stick: installed, set up, service running. Its quick hardware test (no pressure phases) read 1994 MB/s on one core, 15.9k MB/s on 12 logical CPUs, 598 MB/s disk writes: not a low-spec device, so that case is still untested.
- 2026-12-22: Added `jm remote` (`REMOTE.md`) at the owner's request: the paired computer runs commands and edits files on a device that allowed it. The device calls and never listens. Proved first, then run end to end between two homes on one computer; that run found that the device fell back to its 10 s pace right after the first command, and that a permission was not stored when the setup step failed (both fixed). An update of a device through `jm remote update` replaces the running service there.
- 2026-12-22: `jm daemon status` speed samples can read several times too low on Windows: on a second device they read 400-466 MB/s while a foreground run of the same work read about 3000, and about 300 with background (EcoQoS) mode forced. Likely cause: Windows runs a windowless process in that mode. Compare samples with each other, not with `jm probe` or `jm hwtest`. **Open:** no portable way to ask for full speed is known.
- 2026-12-22, later: `jm remote` ran for the first time between two real Windows computers on one Wi-Fi: pairing, commands (5 s for the first, about 2 s after), put, edit, get, undo. It showed two things. The install had been typed in an administrator's terminal, so the service, and with it remote work, had administrator rights; that is refused now. And minutes later Defender on that device blocked the new `jm.exe` as unwanted software; the likely false positive described above now also stops an installed device. **Open:** the false-positive report to Microsoft, code signing, and a run over an overlay network.
- 2026-12-22, later: the owner asked for Lean to be used only where it improves JunkMaxxer. The review found that the RAM theorem covered one command while agents run several (now `internal/share`, `proofs/JunkMaxxer/Share.lean`), and that the ledger proof was about a function `internal/chunk` did not call (now it does). Numbers and limits: ARCHITECTURE.md, "Several agents at once". **Open:** measure it where RAM really runs out.
- 2026-12-23: Three reviews of the pull request with the work above found about 20 defects that green tests had not shown; fixed with a test for most. The ones to remember: `jm advise` sent credentials from a workload's command line to the model; a computer paired earlier kept its open connection after the device was paired with, and allowed for, another one; "is this an administrator?" answered no when it could not be told; commands inside one share could together use several times what it claimed (they now have a ledger of their own inside it); and `tools/mutate` reported success when the tests failed without any mutant. **Not covered by a test** (covered since 2026-12-24)**:** that `jm run` passes the share on to its commands, that an update gives up on a busy service without leaving it off, `gate.Proofs`, and setting up a real terminal (`internal/term`).
- 2026-12-24: Checked what an agent is told, with real calls to the Claude Code CLI on a small Python program with a planted fault (a file reopened for every word). With `-explore` it named the fault and the two-line fix; without source it could only say what to look for. Found and fixed: the service used up the daily calls on one finding that stays open, so `jm advise` had none left; a failed call replaced advice a model had already written; the model was told the declared budgets but not the situation (who holds the shared RAM, a throttle, a slow machine, open findings, hardware-test results), and is now; the service's own prompt left out what had been tried before and carried the device's name and the protected paths; `jm lab plan` sent the profile alone, so the model could propose what the lab had already judged. **Open:** JunkMaxxer cannot tell how much memory is available or what other programs use, and says so to the agent. The same day another program reading hundreds of MB/s made starting a new `.exe` take minutes, and nothing in JunkMaxxer noticed.
- 2026-12-24, later: The rest of issue 16. 16 connections that sent one byte, announced a body and never sent it, or finished and stayed connected, could hold every download place of `jm deploy` for 10 s or longer; a place is now taken only when all header lines are there, bodies are not waited for, and connections are not kept alive. A file could be written into a protected folder through a drive letter made with `subst` or `net use`, or a link to one; the device now asks the system's own tools about a letter other than the folder's (two short process starts per write, only then). Findings from before `jm off` no longer show as open after `jm on`. The four gaps in the tests named above are closed; the terminal test makes a real terminal without a window (`script` on Linux, `conhost --headless` on Windows). **Limits:** 16 readers that ask for a whole binary and stop reading can still hold the places for a minute; `docker --user` numbers are kept only when the group equals the user or is 0, because any other pair could be a name and a PIN.
- 2026-12-25: `jm check` failed on the development PC while other programs overloaded it, with no test wrong: `internal/gate` alone needed 15 minutes, and Go stops a package after 10. With the studio lead's agreement a package now gets 25, and the check says when that limit was the reason. Three tests of a child that outlives its command allowed 1.5 to 2 s for two program starts; they now work by the clock, so a slow start only repeats the run.
- 2026-12-29: The second Windows computer works again, 7 days after Defender there quarantined both installed programs as `Bearfoos.A!ml`, the same event that the first run of `jm remote` (2026-12-22, above) calls blocked as unwanted software. With them gone `jm remote` got no answer. Its user added a Defender exclusion and approved the reinstall, the update and the remote permission; the exclusion's scope could not be read without administrator rights. The old build, matched by hash, went back in with `jm join -self` and `jm daemon install -apply`; a plain `jm join` then updated it over Wi-Fi with remote work switched off, the service included. After that ping, a command, put, edit, get and undo all worked, 1 to 4 s each, without administrator rights, and Defender reported nothing in the first 12 minutes, with that exclusion in place, so this says little about the build. **Open:** whether the verdict is a false positive (no report to Microsoft yet), code signing, a sign-in after a restart, and an overlay network. The remote permission was given by the agent on that computer, with `-yes`, after its user approved it there; the rule in `AGENTS.md` is that the person gives it. Nothing in the program enforces that: `jm remote allow` also takes a yes from a pipe.
- 2026-12-29, later: On the second computer 24 of the service's 78 stored readings of a synced write were exactly 0.00 ms, on the development PC 98 of 420. The clock there moves in steps (0.3 to 10 ms, median 1.5) and a write takes about 0.55 ms, so a write timed alone reads as zero or as a step. `probe.Disk` now averages over a group of writes from one step to another where the clock shows steps. Same second computer, old and new program in turns, 3 rounds of 20 samples: zeros 25 of 60, then 0 of 60; medians 0.59, 0.33 and 1.06 ms, then 0.61, 0.60 and 2.09 (why the last round was slower is not known; the old program saw writes of up to 2.8 ms in it too). A sample takes about 30 ms longer. The four `disk-latency` findings that replaying the development PC's history gives do not come from the zeros. Readings timed the old way are not compared with new ones: the review showed in a simulation that an unchanged disk with an occasional slow write would otherwise be reported as slow after the update. **Open:** the CPU sample still reads low when Windows runs the service in its efficiency mode (2026-12-22, above).
- 2026-12-30: Added `jm once` (`ONCE.md`): a check that passed is not run again while nothing changed, and agents that ask for the same check at once share one run. Chosen from what others report: RAM and repeated builds stop parallel agents on one PC first, and teams that counted found 17% of test runs, or 24.9 hours in 300 agent jobs, repeated with no edit between; here it was 36 of 600. Learned while building it: asking for 35 tools in each folder of `PATH` is some 20,000 file lookups on Windows and took 4 to 13 s on a busy PC, listing each folder once 0.05 to 0.6 s. The first version let Git say which files are the same; three review rounds found fifteen ways to a wrong "not run", among them line endings, LFS-like filters, a conflict, a wait during which the files changed, and a folder listing on Windows that still showed the old size of a file changed through another hard link. Files are now read from disk. On the second computer (8 GB) a 4.6 s check was answered in 0.16 s, three agents at once took 5.6 s where they took 14.1 s, and the first look at 20,000 files took 98 s; a scanner that looks at each opened file is the likely cause, and reading 16 instead of 4 at once was 2.6 times as fast on the development PC. **Open:** a disk that spins.
- 2026-12-30, later: With 16 files read at once, the first look at 20,000 files on the second computer took 47 s instead of 98 s (one run each). `main` failed on Windows although every test passed: a test in `internal/proc` left a child running for up to 20 s, the child runs the test's own binary, and Windows does not let `go test` delete a program that runs. It showed only when that package was among the last to finish. The test now tells the child to stop and waits until it has. **Open:** `internal/meter` also leaves a child that stays up to 20 s, so `go test ./internal/meter` alone fails that way; in a full run it has always ended in time so far.
