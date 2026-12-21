# GEMINI.md — JunkMaxxer

Read `AGENTS.md` first. It is the source of truth for this repo.

## Project context

**Directive (set in stone):** JunkMaxxer exists to eke out maximum workstation performance for AI agents to run, build, and test on low-spec ("crappy") hardware.

Every action must serve it. See `DIRECTIVE.md` for its rules; never reword it or change its lock.

## Working guidelines

- **Follow `AGENTS.md`.** Use it for mission, safety boundaries, and workflow.
- **Be concrete.** Provide exact commands, settings paths, and verification steps.
- **Go root-cause deep.** Don't patch surface symptoms. Understand *why* the hardware is inefficient (compute, memory latency/cache misses, RAM pressure->swap thrash, disk I/O wait, network latency/bandwidth, thermal throttling), then use JunkMaxxer/software to hit that core mechanism.
- **Measure impact.** Pair every tuning recommendation with a before/after measurement.
- **Stay safe.** Never suggest destructive actions or system-wide changes without clearly marking risk and rollback.
- **Respect the machine.** Assume limited RAM/CPU/disk; avoid advice that increases background load.

## Response style for this repo

- Prefer short, structured checklists.
- Call out OS differences (Windows / Linux / macOS) when commands differ.
- When multiple options exist, recommend the lowest-risk/highest-payoff option first.
- Distinguish "quick win now" from "deeper fix later."

## Good contributions

- New playbook entries in `WORKSTATION_PLAYBOOK.md` with measured results.
- Baseline captures using the `BASELINE.md` template.
- Small scripts or snippets that diagnose bottlenecks (read-only by default).
