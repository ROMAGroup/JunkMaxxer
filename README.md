# JunkMaxxer

**Trash Hardware -> Optimal Agentic Use.**

> **Directive (set in stone):** JunkMaxxer exists to eke out maximum workstation performance for AI agents to run, build, and test on low-spec ("crappy") hardware.
>
> See [`DIRECTIVE.md`](DIRECTIVE.md) for the rules and how the directive is locked in code and CI. Run `jm directive` to print it.

JunkMaxxer is a playbook for turning low-spec/"crappy" hardware into a reliable workstation for AI agents to **run, build, and test** on. The focus is practical, measured, reversible performance tuning.

## What's in this repo

- [`DIRECTIVE.md`](DIRECTIVE.md) — the directive, its rules, and how it is locked (tests + CI).
- [`AGENTS.md`](AGENTS.md) — source of truth for agent behavior and performance workflow.
- [`CLAUDE.md`](CLAUDE.md) — imports `AGENTS.md` for Claude; nothing else goes in it.
- [`GEMINI.md`](GEMINI.md) — imports `AGENTS.md` for Gemini; nothing else goes in it.
- [`WORKSTATION_PLAYBOOK.md`](WORKSTATION_PLAYBOOK.md) — triage steps, quick wins, OS/toolchain tuning, and measurement commands.
- [`BASELINE.md`](BASELINE.md) — template for recording machine specs and before/after benchmarks.
- [`NOTES.md`](NOTES.md) — short practical notes and rules of thumb.
- [`HARDWARE_TEST.md`](HARDWARE_TEST.md) — runbook for the full hardware test (`jm hwtest`): the next step.
- [`REPORT.md`](REPORT.md) — `jm report`: ASCII dashboard, `jm ui` to walk through it with keys, HTML page, and a compact delta format for agents.
- [`JUDGE.md`](JUDGE.md) — running judged code and agents in a container, away from the signing key; the no-container options.
- [`LAB.md`](LAB.md) — the lab: profile any program on this hardware, list its inefficiencies, and judge fixes in few runs; how agents share the work.
- [`ONCE.md`](ONCE.md) — `jm once`: a check that passed is not run again while nothing changed, and runs one time when several agents ask at once.
- [`ADVISE.md`](ADVISE.md) — `jm advise`: what to change in a program for every user, and how to run it on this machine; the agent providers; what keeps a model's advice safe.
- [`SERVICE.md`](SERVICE.md) — the always-on background service: the two switches, what it detects, what it may change, and the agent.
- [`proofs/`](proofs/README.md) — Lean 4 proofs about the decision core, and the vectors that tie them to the Go code.
- [`ARCHITECTURE.md`](ARCHITECTURE.md) — the `jm` toolkit: stack choice, components, exam format, grading pipeline, anti-cheat layers and their limits.

## Toolkit (`jm`)

One portable Go binary: no third-party dependencies, no OS-specific code. Machine budgets are declared in `JM_HOME/policy.json` and then checked against measurements; nothing is guessed.

```
go test ./...
go build -o bin/jm ./cmd/jm
```

**Set up (once per machine)**
```
bin/jm directive                                   # the directive (set in stone) and its rules
bin/jm policy init -ram-mb 4096 -scratch-gb 50     # declare budgets; start low
bin/jm probe                                       # quick measured numbers: CPU, memory latency, disk
bin/jm hwtest                                      # the full hardware test: prints its plan; add -run to run it
```

**Every day: run builds and tests through it**
```
bin/jm exec -- go test ./...                       # capped jobs, full log to a file, tail + diagnosis
bin/jm once -- go test ./...                       # the same, but not run again while nothing changed since it passed
bin/jm tune -name tests -per-job-mb 300 -- go test ./...   # measure the job count this workload wants
bin/jm exec -profile tests -- go test ./...        # use it
bin/jm exec -lean -- ./gradlew test                # one-shot run that leaves no build daemon holding RAM
bin/jm share                                       # which commands hold or wait for the RAM budget now
bin/jm env -shell sh                               # the same caps, for your own shell
```

**Prove a change helped**
```
bin/jm bench -name t -label before -- go test ./...
bin/jm bench -name t -label after  -- go test ./...
bin/jm bench show t                                # median per label, % vs baseline, noise warning
```

**The rest**
```
bin/jm context                     # everything an agent needs: directive, policy, device, how to work here
bin/jm cache                       # caches taking up RAM: leave the OS cache, budget or evict resident daemons
bin/jm status                      # policy budgets + safe parallel job count
bin/jm plan task.json              # feasibility check (refuses unsafe/impossible tasks) + data-movement notes
bin/jm run task.json               # run chunked task with resume/budget checks
bin/jm clean                       # dry-run cleanup plan; requires -confirm TOKEN to apply
bin/jm size -max-mb 500 .          # size budgets for a directory
bin/jm prepare <exam> <ws>         # start a graded run
bin/jm grade <run-id>              # anti-cheat checks + hidden tests, signed receipt
bin/jm verify <run-id>             # check receipt signature and workspace integrity
bin/jm mcp -role agent             # the same context and read-only tools over MCP
```

Safety defaults: work areas are protected by default, only JunkMaxxer-owned disposable areas can be deleted, protected paths are never removed, and anything that deletes or stops something is a dry run until confirmed with its token.

## Optimizing a program for this hardware

```
jm lab add -name app -dir ./app -same-output -- ./app --batch input.dat
jm lab profile app      # what it wastes here, with mechanisms and what to try
jm lab try app -label idea -dir ../app-copy   # faster, slower, no difference or broken
jm advise app            # what to change in the program (helps every user) and how to run it here
jm advise app -try 2     # the lab times two of the suggested settings
```

Works for builds, tests and consumer apps alike. Experiments stop as soon as the answer is clear, reuse a recent baseline, and are judged by the lab, not by whoever proposed the change. Agents pick up hypotheses from the shared queue and hand modified copies back over MCP. See [`LAB.md`](LAB.md).

`jm advise` keeps two kinds of advice apart: **software** changes make the program do less work, so they help every user on every machine (a low-spec machine stands in for the program's slowest users); **hardware** settings reshape the same work for this machine only. With an agent configured, a model writes advice specific to the program from the measurements, and can read the code (`-explore`, read-only). Its answer is treated as untrusted data and nothing it says is believed until the lab times it. On the first real run the best setting was 8% faster and the agent's code change 87% faster. See [`ADVISE.md`](ADVISE.md).

## Putting it on another device

```
jm deploy                   # over a USB4/Thunderbolt or Ethernet cable; -lan for your Wi-Fi
jm deploy kit -dir E:\      # onto a USB stick
jm remote run DEVICE -- cmd # afterwards: work on it from here, once it was allowed there (REMOTE.md)
jm devices                  # what has been installed from here
```

The good computer builds, sends, checks and sets up; the slow one receives a file. An interrupted cable resumes, and a power cut leaves a working copy. Steps, limits and what has not been tested: [`DEPLOY.md`](DEPLOY.md).

## Always on

```
jm setup -ram-gb 8 -apply   # one command: measure the machine, write the policy, start the service
jm on / jm off              # master switch; off idles everything
jm agent on                 # optional: a model (subscription CLI, API key, another agent harness, or a local endpoint)
jm check                    # vet + tests + proofs together, cheat-resistant, signed receipt
```

The service samples the machine by timing a tenth of a second of work every few minutes, detects slowdowns and settings that cost time, and corrects JunkMaxxer's own settings from a closed, bounded list of reversible actions. A change that affects running work is kept only if your canary command measurably got faster. The agent has its own switch and never runs while JunkMaxxer is off. Details and limits: [`SERVICE.md`](SERVICE.md).

## Status

Built and passing its tests. The Lean proofs are machine-checked (see [`proofs/README.md`](proofs/README.md)). The hardware test has had one real run, on a 32 GB laptop, which found and fixed a flaw in its own memory ramp ([`HARDWARE_TEST.md`](HARDWARE_TEST.md), Status). **It has not been run on real low-spec hardware yet.** One thing already measured on a development machine: capping jobs on a workload that fits in RAM makes it slower (3.2x in one case), so size `-per-job-mb` to the workload or use `jm tune`.

## The idea

On weak machines the real enemy is usually **data movement / waiting on bytes**: cache misses, RAM exhaustion -> swap/pagefile thrash, slow disk seeks/I-O waits, and network latency. CPU can be fast while the system is stalled moving data.

JunkMaxxer prioritizes:

1. **Measure first** (don't guess).
2. **Understand root cause, then hit it** — don't patch surface symptoms; identify *why* the hardware is slow (compute, memory latency, RAM pressure, disk, network, thermals) and fix that mechanism.
3. **Cap parallelism / bound working sets** to avoid OOM/thrash.
4. **Reduce data movement** (less, closer, fewer times): stream, reuse, avoid extra copies, prefer local fast storage.
5. **Keep changes reversible** and document the impact.

## Quick start

1. Build `jm`, declare a policy, and run the hardware test ([`HARDWARE_TEST.md`](HARDWARE_TEST.md)). Record the result in [`BASELINE.md`](BASELINE.md).
2. Follow the triage + quick wins in [`WORKSTATION_PLAYBOOK.md`](WORKSTATION_PLAYBOOK.md).
3. Apply one change at a time, measure before/after with `jm bench`, and keep what actually helps.

## License

BSD 3-Clause — see [`LICENSE`](LICENSE).
