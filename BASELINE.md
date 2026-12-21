# Baseline & Benchmarks

Use this template to record the machine's starting point and the impact of any tuning. Copy/fill a section per machine or per session.

> Don't guess. Measure. Record exact commands.

## Machine profile

- **Date:**
- **Owner / machine name:**
- **OS (version/arch):**
- **CPU (model, cores/threads, base/max GHz):**
- **RAM (GB, type/speed if known):**
- **Disk (HDD/SSD/NVMe, capacity, free space):**
- **GPU (if relevant):**
- **Power mode (battery/plugged, power profile):**
- **Thermals/notes (throttling, fan noise, etc.):**

## Environment

- **Shell/terminal:**
- **Editor/IDE (+ major extensions):**
- **Language runtimes & versions:** (node/python/go/rust/java/etc.)
- **Package managers:**
- **Key env vars affecting perf:** (e.g., `CARGO_BUILD_JOBS`, `GOMAXPROCS`, `NODE_OPTIONS`)

## Hardware test

Run `jm hwtest` (runbook: `HARDWARE_TEST.md`) and paste its `report.md` tables here. It fills in the measured side of the profile above: CPU scaling, throttling, memory latency, disk speed, and the RAM budget this machine can really give.

| Date | Scale | Pressure phases | Report path | Recommended ram_budget_mb | Applied? |
|---|---|---|---|---:|---|
|  |  |  |  |  |  |

## Baseline measurements

Record the command, the result, and observations (swap/thrash? disk pegged?).

| Metric | Command | Result | Notes |
|---|---|---:|---|
| CPU/RAM snapshot | (see playbook) |  |  |
| RAM composition: available / free / file cache / committed vs commit limit | (playbook 1.5) |  | high available + low free is healthy |
| Resident caches (daemons, language servers, VM) | `jm cache` + its measure commands |  | sum = candidate `cache_reserve_mb` |
| Disk free | (see playbook) |  |  |
| Cold build |  |  |  |
| Warm/incremental build |  |  |  |
| Single test / small target |  |  |  |
| Full test suite |  |  |  |
| Lint/typecheck |  |  |  |
| Agent task turnaround (describe) |  |  |  |

Tip: `jm bench -name <workload> -label <before|after> -n 5 -warmup 1 -- <cmd>` records each row's runs in a ledger, and `jm bench show <workload>` gives the medians to copy here.

## Root-cause record (use before changing anything)

For each issue, don't patch symptoms first. Identify the mechanism, then target it.

| Symptom | Measured evidence | Root cause (why the hardware behaves this way) | JunkMaxxer/software fix | Rollback |
|---|---|---|---|---|
|  | (CPU/RAM/swap/disk/net/thermals) | (compute / memory latency-cache miss / RAM pressure-thrash / disk I/O wait / network latency-bandwidth / thermal throttling) | (e.g. policy budget, `jm plan`, chunk/split choice, cap parallelism, move scratch/output, reuse cache) |  |

## Tuning log

| Date | Change (exact command/setting) | Root cause targeted | Why this hits the cause | Before | After | Risk / Rollback |
|---|---|---|---|---:|---:|---|
|  |  |  |  |  |  |  |

## Bottlenecks observed

- 
- 

## "Good enough" config for this machine

- **Max parallel jobs:** 
- **What to avoid running together:** 
- **Notes:** 
