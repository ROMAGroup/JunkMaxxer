# CLAUDE.md — JunkMaxxer

Read `AGENTS.md` first. It is the source of truth for this repo.

## Project context

**Directive (set in stone, see `DIRECTIVE.md`):** JunkMaxxer exists to eke out maximum workstation performance for AI agents to run, build, and test on low-spec ("crappy") hardware. Favor practical, measured, reversible improvements.

## How to work in this repo

- **Keep changes small and auditable.** This is a docs/playbook repo; prefer clear edits over sprawling rewrites.
- **Measure before/after.** When proposing or applying a tuning change, include the exact command used to measure impact.
- **Be explicit about risk.** Label suggestions as safe/reversible vs. risky/system-wide.
- **Cross-platform by default.** Note OS-specific steps (Windows/Linux/macOS) when relevant; this workspace may be on Windows.
- **Don't guess hardware state.** Ask for or collect baseline info (CPU, RAM, disk type, OS) before giving machine-specific advice.

## When giving tuning advice

Include:
1. What the change does
2. The **root cause/mechanism** (why the hardware is slow: compute, memory latency/cache misses, RAM pressure->thrash, disk I/O wait, network latency/bandwidth, thermal throttling) and why this change hits that cause (not a surface patch)
3. The exact command/setting
4. How to verify improvement (before/after measurement)
5. How to roll back

## Preferred outputs

- Checklists and copy-paste commands over vague advice.
- Tables for baselines/benchmarks.
- Short "if you only do 3 things" sections for overwhelmed machines.

## Avoid

- Destructive cleanup without confirmation.
- Disabling security features without warning.
- Killing unknown processes.
- Recommending heavyweight tooling on machines that are already struggling.
