# Full hardware test: the runbook

This is the next step for JunkMaxxer. Everything in the repo is built and passes its small tests. What has **not** been done is running the toolkit at real size on real low-spec hardware. `jm hwtest` is that test. It is built and checked at toy size only (see [Status](#status)).

> **Not yet run at full size.** No `standard` or `full` run exists. No pressure phase has been run beyond a 32 MB toy. The numbers this test will produce are not known yet.

## What it answers

| Question | Phase | Root-cause mechanism |
|---|---|---|
| How fast is one core, and how well do all of them scale? | `cpu` | compute |
| Does the machine slow down when loaded for minutes? | `thermal` | thermal throttling |
| What does a cache miss cost here? | `memory` | memory latency |
| How fast is the work disk, and how slow is a durable write? | `disk` | disk I/O wait |
| How much RAM can one workload really hold before the OS swaps? | `ramknee` | RAM pressure |
| Does capping jobs make a memory-hungry build faster, or slower? | `oversub` | RAM pressure -> thrash |
| Does the capped log hold under very verbose output? | `logflood` | data movement |
| Does the task runner plan, run, stay in budget and resume at size? | `chunk` | (toolkit self-test) |

The output is a report with findings, plus a **recommended `ram_budget_mb`** that comes from where swapping actually began.

## Before you start

1. **Build it** on the machine under test (or cross-compile with `go run ./tools/dist` and copy the binary over):
   ```
   go build -o bin/jm ./cmd/jm
   ```
2. **Declare a starting policy.** Start low; the test tells you how far it can go. `-ram-total-mb` is the installed RAM, and it is the ceiling of the memory ramp.
   ```
   bin/jm policy init -ram-mb 2048 -scratch-gb 20 -ram-total-mb 8192 -storage hdd -device "old laptop"
   ```
   Collect the real values first (playbook section 0.1). JunkMaxxer does not guess them.
3. **Pick the disk to test** with `-dir`: a folder on the disk agents will work on. The test creates one folder there and removes it. Default: the OS temp folder.
4. **Leave your usual programs open.** The RAM figure is what is free with the machine as agents will find it. Closing everything first gives a number you can't use.
5. Laptops: plug in. On battery, power limits change the CPU and thermal results.

## Step 1: read the plan (runs nothing)

```
bin/jm hwtest -scale standard -dir D:\work -allow-pressure
```

This prints every phase with its estimated time, RAM and disk use, and runs nothing. Check the peak RAM and disk lines. Nothing runs until you add `-run`.

## Step 2: the safe phases

```
bin/jm hwtest -scale standard -dir D:\work -run
```

About 3 minutes at `standard`. No memory pressure. The machine stays usable, but all cores are busy for the 2-minute thermal phase.

## Step 3: the pressure phases

```
bin/jm hwtest -scale standard -dir D:\work -allow-pressure -run
```

About 8 minutes. **Risk: system-wide but temporary.** `ramknee` and `oversub` push memory until the OS starts swapping. Expect the machine to stutter for seconds to a minute. Save your work first.

What bounds it:
- `ramknee` stops at the first slow step (it gives up mid-pass, and confirms once before counting a slow step). It never holds more than `-pressure-max-mb` (default: `device.ram_total_mb`).
- `oversub` runs the governed build first. The ungoverned build is stopped if it takes more than 10x as long.
- Both run as separate processes under a time limit. If the OS kills one for memory, the test records where and carries on.
- Rollback: none needed. Memory is released when the worker exits. Nothing persistent is changed.

To lower the ceiling: `-pressure-max-mb 6000`. To run one phase: `-only ramknee`.

## Step 4: the long run (optional, for thermals)

```
bin/jm hwtest -scale full -dir D:\work -allow-pressure -run
```

About 30 minutes, with a 10-minute all-core load. Use it when `standard` shows throughput falling, or on fanless and old laptops.

## Step 5: apply and record

1. Read `report.md` (its path is printed at the end; the raw data is in `report.json` and `phases.jsonl` beside it).
2. If it recommends a RAM budget, apply it. The old policy is kept as `policy.json.bak`.
   ```
   bin/jm policy set -ram-mb <recommended>
   ```
3. Copy the tables into `BASELINE.md`. Add a dated line to `NOTES.md`.
4. Tune the workloads you run most, now that the budget is real:
   ```
   bin/jm tune -name tests -per-job-mb 300 -- go test ./...
   bin/jm exec -profile tests -- go test ./...
   ```

## Reading the results

| Result | What it means | What to do |
|---|---|---|
| `cpu` scaling far below thread count | Shared cores, slow efficiency cores, or a power limit | Don't run more CPU-bound jobs than the scaling figure |
| `thermal` decay above 10% | Sustained load is throttled | Fewer jobs for long builds; performance power mode; cooling |
| `disk` fsync above 8 ms | Rotational, USB/SD or network storage | Avoid clean rebuilds and many small synced writes; move the workspace to faster local disk |
| `ramknee` knee found | Past that amount the OS swaps, or evicts other programs to make room | Use the recommended `ram_budget_mb` (80% of the last good amount) |
| `ramknee` reached max | No pressure up to the ceiling | The budget can go higher; raise `-pressure-max-mb` only if RAM really is installed |
| `ramknee` killed | The OS killed the worker (typical with no swap) | Use the recommended budget (70% of the last good amount) |
| `oversub` governed wins | Ungoverned thrashed | Keep governing; this is the case JunkMaxxer exists for |
| `oversub` ungoverned wins | That many jobs fit in RAM | Raise the RAM budget, or pass a truer `-per-job-mb`; over-capping only costs speed |
| `chunk` refused | The policy's scratch budget is too small for the test task | Raise `scratch_budget_gb` or accept the refusal as correct |

## What the test cannot show

- **Peak memory of a real build.** There is no portable way to read it, and JunkMaxxer has no OS-specific code. `oversub` uses a synthetic build whose memory is known exactly. For real commands, use `jm tune`: it measures the outcome (time) instead.
- **Cold-cache disk reads.** A cold read needs the OS file cache purged, which JunkMaxxer never does. The read-back figure is labelled as cached.
- **True fsync durability.** Some drives and systems acknowledge a sync from a write cache, which makes fsync look fast.
- **Other people's workloads.** The synthetic build walks memory the way a compiler does, but it is not your compiler. Confirm with `jm bench` and `jm tune` on real commands.
- **Windows CPU attribution.** Unchanged from `jm exec`: CPU time covers only the direct process there.

## Status

First real run: 2026-12-21, standard scale with pressure phases, on a 12-core/24-thread laptop with 32 GB RAM and an NVMe disk, Windows 11, with the usual programs open (about 3.5 GB free).

| Phase | Result |
|---|---|
| `cpu` | 12.7x scaling on 24 threads: about 13 useful CPU-bound jobs |
| `thermal` | -6% over 2 minutes of all-core load: no throttling at that duration |
| `memory` | random access 397x the cost of sequential over 256 MB |
| `disk` | 814 MB/s write, fsync 1.1 ms median |
| `ramknee` (as first written) | **wrong answer**: "held 31.7 GB with no sign of swapping", recommended a 25 GB budget |
| `ramknee` (after the fix below) | knee at 11.3 GB, stopped 13 s in; recommended 8.7 GB |
| `oversub` | governed 8.7 s, ungoverned 9.2 s (+5%): no thrash on this machine at these sizes |
| `logflood`, `chunk` | ok |

**What the run found wrong, and what changed.** The ramp looked for a stall: a revisit of held memory overrunning, or a fill four times slower. On this machine neither happened. Windows kept the ramp's own pages in RAM and made room by writing 21 GB of *other programs'* memory to an NVMe pagefile, fast enough that each step was only 1.4x to 4x slower. The recorded data showed it plainly: new memory cost about 1.0 ms/MB up to 6.9 GB held, and 1.4 or more from then on. The ramp now has a second rule for this gradual kind of knee (the cost of new memory, measured against the same fill into memory already held, stays above 1.3x its early level for three steps), and stops there. The recorded data is a regression test (`knee_test.go`). `oversub` now governs from what the ramp just measured when that is less than the declared budget.

What that means for reading a result: the RAM figure is what could be taken *without pushing other programs out* at that moment. It moved from about 6.9 GB to 11 GB between the two runs only because the first run had already evicted the other programs. Run it in the state you normally work in, and prefer the lower figure.

Not checked: a `full` run; a machine with slow swap or none (the stall rule and the "killed" path have only run in unit tests); an ungoverned build that actually thrashes (it did not here: 12 GB of jobs fit once other programs were evicted); any OS other than Windows beyond the smoke scale in CI.
