# The JunkMaxxer Directive

> **JunkMaxxer exists to eke out maximum workstation performance for AI agents to run, build, and test on low-spec ("crappy") hardware.**

This is the one reason the project exists. Every feature, doc, and agent action in this repo must serve it, and none may work against it.

## Rules

These are the non-negotiable ways the directive is pursued. A "speedup" that breaks one of them is not a speedup.

1. Measure before and after. No performance claim without a recorded measurement of the same workload.
2. Find the root-cause mechanism (compute, memory latency/cache misses, RAM pressure -> swap thrash, disk I/O wait, network latency/bandwidth, thermal throttling) and fix that, not the symptom.
3. Minimize data movement: move less data, over a shorter distance, fewer times.
4. Never trade the user's work or the machine's safety for speed: no silent deletion, no killing unknown processes, no disabling security features without warning and consent.
5. Every change is reversible and documented with its rollback.
6. JunkMaxxer itself must stay lightweight: one dependency-free binary. It is always on, as a background service that costs next to nothing while idle, acts only on what it has measured, and is switched off with one command.

## Set in stone

The directive is enforced in code, not just written down:

| Lock | Where | What breaks if you drift |
|---|---|---|
| Exact text + rules, SHA-256 pinned | `internal/directive/directive.go`, `directive_test.go` | `go test ./...` and CI fail on any wording change |
| Every entry doc quotes it verbatim | `DIRECTIVE.md`, `README.md`, `AGENTS.md` | `TestEntryDocsQuoteDirective` fails |
| Every agent loads `AGENTS.md`, and the directive with it | `CLAUDE.md`, `GEMINI.md` contain only the import | `TestAgentFilesOnlyImportAgents` fails |
| This file lists every rule verbatim | `DIRECTIVE.md` | `TestDirectiveDocListsRules` fails |
| Rule 6: no third-party dependencies | `go.mod` | `TestNoThirdPartyDependencies` fails on any `require` |
| Agents see it first | `jm directive`, first section of `jm context`, MCP `initialize` instructions, first MCP tool `jm_directive` | MCP tests fail |

The current lock is `sha256 3e5725b8c6170271624fe7a924e7e620ae9da32371df79b83aa76ef93ec5ec83`. `jm directive` prints the hash a binary was built with, and every `jm bench` record stores it, so a measurement always shows which directive it was taken under.

Change log: on 2026-12-21 the project owner replaced rule 6. It used to forbid daemons and background services; JunkMaxxer is now always on, and the rule instead requires the service to be cheap when idle, driven by measurement, and switched off with one command. The lock before that change was `sha256 af5577b3ca4be179136a8f164be21151af6d299fb82a28da63a672596b1a0a26`.

**Changing the directive** is the project owner's call alone. It takes one deliberate, reviewed commit that changes `directive.go`, the locked hash in `directive_test.go`, and this file together. Never update the hash just to make a test pass.

## How the toolkit serves it

| Directive need | `jm` feature |
|---|---|
| Agents **build and test** without thrashing a low-RAM box | `jm exec -- <cmd>`: job counts and thread pools capped to the declared RAM budget (`jm env` shows them) |
| Agent context and slow disks aren't flooded by output | `jm exec` streams full output to a log file and prints only the tail |
| Know *why* it's slow (rule 2) | `jm exec` diagnosis: CPU-busy vs. waiting-on-data, with the measurement's limits stated |
| Caches hogging RAM without breaking rule 3 | `jm cache`: leave the reclaimable OS cache alone; budget kept daemons (`cache_reserve_mb`); `-lean` runs; evict idle daemons only via their own stop command |
| Know the hardware instead of guessing it (rule 1) | `jm probe`, and `jm hwtest`: CPU scaling, throttling, memory latency, disk, and the RAM budget where swapping really begins |
| The right job count for a real workload (rule 1) | `jm tune`: a rising sweep that stops once more jobs stop helping; `-profile` uses the result |
| Prove it's faster (rule 1) | `jm bench` before/after ledger: medians, spread, noise warnings, failed runs never timed |
| Big jobs that don't fit RAM/disk | `jm plan` / `jm run`: feasibility refusal, chunking, resume |
| Protect user work (rule 4) | protected paths, dry-run + token cleanup, protected-by-default work areas |
| A machine that changes while you work (rules 1, 3) | the background service (`jm on`, `jm daemon`): samples by timing work, detects slowdowns and costly settings, corrects JunkMaxxer's own settings within a closed list; changes that affect work are kept only if a canary got faster |
| Checks an agent can't talk its way past | `jm check`: sealed tests and proofs, proof-skip scans, kernel axiom audit, fresh test runs, signed receipt; vet, tests and proofs run together |
| Guarantees for every input, not sampled ones | `proofs/`: Lean statements about job counts, the space ledger, the switches and self-correction, tied to the Go code by generated vectors |
| Software that wastes this hardware (rules 1, 2) | `jm lab`: profile any program, list its inefficiencies with mechanisms, judge each fix in as few runs as an honest answer needs; hypotheses go to agents through the queue |
| Knowing what a number means (rule 1) | `internal/stats`: one definition of "faster" for the lab, bench and the service, with a stated false-positive rate and an honest "cannot tell" |
| Trustworthy agent results | `jm prepare` / `grade` / `verify`: anti-cheat grading with signed receipts |
