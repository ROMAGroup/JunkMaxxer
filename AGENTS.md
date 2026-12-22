# AGENTS.md: JunkMaxxer

## Directive (set in stone)

> **JunkMaxxer exists to eke out maximum workstation performance for AI agents to run, build, and test on low-spec ("crappy") hardware.**

Every action in this repo must serve the directive. Its rules and its lock (a SHA-256 pinned in `internal/directive`, enforced by `go test ./...` and CI) are in [`DIRECTIVE.md`](DIRECTIVE.md). Do not reword the directive or change its lock; that is the project owner's call alone.

How ROMA works: read
https://github.com/ROMAGroup/DevelopmentHandbook/blob/main/AGENTS.md first. It is
enough to start, and says when to open more. This file adds to it.
Only this file holds agent instructions here; `CLAUDE.md` and `GEMINI.md`
import it, and a test checks that they hold nothing else.

## Build and test

```sh
gofmt -l .        # must print nothing
go vet ./...
go test ./...     # about 20 s
go build -o bin/jm ./cmd/jm
```

CI (`.github/workflows/platforms.yml`) runs these on Linux and Windows, plus the Lean proofs, the cross-compile targets and the container tests. macOS runs are paused (studio lead, 2026-12-18): a PR whose change differs there says "macOS: not tested (paused)".

Go, standard library only: rule 6 of the directive asks for one dependency-free binary. Rivet counts changed Go files but doesn't trace what depends on them yet.

## How work is judged here

A speedup counts when it is measured on the same workload before and after, fixes the mechanism that made it slow (compute, cache misses, swapping, disk wait, network, heat) and not a symptom, and can be undone. A performance change is done when its baseline and result, its tradeoff and its rollback are written down; one that helped goes in [`WORKSTATION_PLAYBOOK.md`](WORKSTATION_PLAYBOOK.md). Waiting on bytes is usually what is slow on these machines, so moving less data beats clever code. Tuning advice for a person follows section 8 of the playbook.

- **Measure with the tool, don't infer.** `jm probe` for the hardware, `jm tune -name X -- <cmd>` for the job count, `jm bench -name X -label before|after -- <cmd>` then `jm bench show X` for a claim, with one change between the two. A run flagged as noisy proves nothing.
- **Caches:** never purge the OS file cache; it is reclaimable, and purging forces rereads. Judge pressure by *available* memory. Evict idle build daemons only through `jm cache stop`, never by PID.
- **Run heavy commands through `jm exec -- <cmd>`.** It caps jobs to the RAM budget, logs the full output and says whether the time went on computing or waiting.
- **Optimizing a program:** start from `jm lab profile N`, change a copy and never the target's own folder, and report what `jm lab try N -label L -dir <copy>` says, `no-difference` and `broken` included ([`LAB.md`](LAB.md)).
- **Agents share work through the queue** (`jm_queue_claim`, `jm_queue_done`), not messages. Over MCP, pass `jm_report` the cursor it last returned; an unchanged machine then costs a few bytes.

## Checking your work

- The gate is `jm check`: vet, uncached Go tests and the Lean proofs, with a signed receipt. Report its verdict as it is; `INCOMPLETE` is not a pass.
- Never make it pass by changing the check: no edited, skipped or deleted test, no `sorry`, new `axiom` or weakened theorem, no hand edit to `proofs/vectors.jsonl`. Those files are sealed, so it fails anyway. If a test or theorem is wrong, say so and leave it to the operator.
- `jm check seal` and `jm check vectors` are the operator's commands. Agents don't run them.

## The machine is someone's

JunkMaxxer runs on people's own computers, so these need the operator's yes first. Name the exact scope and the risk:

- deleting files you didn't make, unless Git tracks them in this repo; disk cleanup, registry edits
- killing a process you don't recognise
- system-wide settings (prefer user-level ones), antivirus exclusions, and turning any security tool off, which is never permanent. Overclocking and firmware only when they asked for it
- switching the background service, its agent or automatic changes on or off, or installing or removing it ([`SERVICE.md`](SERVICE.md)). `jm daemon status` and `jm evolve list` show what it already found: read them before tuning by hand
- `jm hwtest -run -allow-pressure`, which makes the machine stutter: print the plan and ask ([`HARDWARE_TEST.md`](HARDWARE_TEST.md))

## Layout

| Path | What to know |
|------|--------------|
| `cmd/jm`, `internal/` | The tool. [`ARCHITECTURE.md`](ARCHITECTURE.md): how it works and where its limits are. |
| `proofs/` | Lean proofs about the decision core ([`proofs/README.md`](proofs/README.md)). |
| [`WORKSTATION_PLAYBOOK.md`](WORKSTATION_PLAYBOOK.md), [`BASELINE.md`](BASELINE.md) | Tuning steps, and the template for a machine's specs and measurements. |
| [`REPORT.md`](REPORT.md) | `jm report`: dashboard, HTML page and the compact form for agents. |
| [`JUDGE.md`](JUDGE.md) | Keeping judged code and agents away from the signing key. |
