# The background service

JunkMaxxer can run all the time: a small process that starts when you sign in, watches the machine
by timing tiny pieces of work, and corrects JunkMaxxer's own settings when it measures a problem.
Everything is off until you turn it on.

## The two switches

| Switch | Command | What it controls |
|---|---|---|
| JunkMaxxer | `jm on` / `jm off` | everything the service does. Off: the process stays up but idle (one small file read every 5 s) and its job throttles stop applying. |
| Agent | `jm agent on` / `jm agent off` | whether a model proposes the corrections instead of the built-in rules. |

The agent runs only when **both** are on. With JunkMaxxer off the agent is never called, whatever
its own switch says (`rules.AgentMayRun`; stated in `proofs/JunkMaxxer/Switch.lean`).

`jm daemon status` shows both switches, whether the process is alive, the last sample and the
current findings.

## Setting it up

```
jm policy init -ram-mb N -scratch-gb N    # budgets for this machine (jm hwtest recommends the RAM number)
jm daemon install                         # shows exactly what would be written; changes nothing
jm daemon install -apply                  # copy the binary, write the sign-in launcher, start it
jm on
```

`install` is per-user: a script in the Windows Startup folder, a systemd user unit, or a launchd
agent, whichever it finds. No administrator rights, no system-wide setting. It copies `jm` to
`JM_HOME/service/` so rebuilding the `jm` you run by hand never collides with the running service.
On Windows, if a compiled launcher named `jm-launch.exe` sits beside the service binary in `JM_HOME/service/`, `install` copies that into the Startup folder instead of writing the script (and removes the script). The launcher is yours to build; this module ships none. Undo with `jm daemon uninstall -apply`. Only the Windows launcher has been run on real hardware;
the other two follow their launchers' documentation and are unit-tested for shape only.

Other commands: `jm daemon start | stop | log | once | update` (`once` runs one cycle in the foreground;
`update` replaces the installed service's copy with this binary, and restarts it only if it was running).

## What a cycle does

Every `interval_sec` (default 300, bounds 60–3600):

1. **Sample.** One core hashes for 0.1 s; a small synced write to `JM_HOME` is timed three
   times (on a clock that moves in steps, as on Windows, each time is the average of a group of
   writes). Cost: about 0.17 s per cycle on a machine that is not busy, roughly 0.06% of one core at
   the default interval. No OS counters.
2. **Detect** (`internal/watch`), against this machine's own history and JunkMaxxer's records:

   | Finding | Meaning | Mechanism |
   |---|---|---|
   | `cpu-slowdown` | three samples in a row below 70% of the usual rate | thermal throttling, power saving, or contention |
   | `disk-latency` | synced writes 3x slower than usual and over 2 ms, in three samples in a row (after an update that can time them differently, only newer samples count as usual: this pauses for 11 samples, and a disk that turns slow in the first few of them is not reported) | busy or degraded disk, swap activity |
   | `ram-budget-high` | `ram_budget_mb` above what the last pressure hardware test measured | jobs planned into swap |
   | `policy-missing`, `policy-unmeasured` | no budgets, or budgets nothing measured | governed runs fall back to 1 job, or run on a guess |
   | `bench-regression` | the latest label of a `jm bench` workload is >10% slower than its baseline | usually an over-tight job cap |
   | `profile-stale` | a `jm tune` profile was measured with a different CPU count | the job count no longer fits |
   | `cache-unreserved` | daemon-style tools installed but `cache_reserve_mb` is 0 | RAM planned twice |
   | `watch-cost`, `logs-large` | the watcher itself is slow here; run logs over 1 GB | self-overhead; disk space |

3. **Correct** (`internal/evolve`). See below.

## Corrections, and why they can be trusted

There is a closed list of actions. Nothing on it deletes a file, stops a process or runs a command.

| Action | Bounds | When it is applied without you |
|---|---|---|
| `throttle-jobs` | 25–100%, 5–120 min | at once; scales governed job counts, expires by itself. `-jobs N` on the command line is never scaled. |
| `set-interval` | 60–3600 s | at once; affects only the watcher |
| `set-ram-budget` | ≥256 MB, never above declared RAM, raised only up to a measured value | only when the value is exactly what the hardware test measured; otherwise needs the canary |
| `set-cache-reserve` | 0 … budget−1 | only if the canary gets faster |
| `advise` | — | never; it is a note for you |

- **Automatic changes are off by default.** `jm evolve auto on` allows them. Off, everything is
  recorded as a proposal you can apply with `jm evolve apply <id>`.
- **The canary decides.** `jm evolve canary -- <a build or test you care about>` sets a command the
  service times (5 governed runs) before and after any change that affects running work. The
  change is kept only if the typical run is at least 5% faster **and** a statistical test finds
  the difference larger than chance (5% level; see `LAB.md`). Otherwise the previous setting is
  put back, so a lucky set of runs on a noisy machine does not count. Whoever proposed the change never reports its result.
- **Every proposal and outcome is journaled**, each line chained to the one before by hash and
  signed. `jm evolve list` shows it; `jm evolve verify` detects edits.
- A policy change keeps the previous file as `policy.json.bak`.

Roll back by hand: `jm off` (throttles stop applying), `jm evolve auto off`, or copy
`policy.json.bak` back.

## The agent

With the agent on, a model sees the findings, what was proposed for them before and how that ended,
the budgets, any job throttle, the last samples and the list of allowed actions (not the device's
name, the machine's purpose or the protected paths), and answers with proposals as JSON. It has no tools and its answer is only data: unknown
actions, out-of-range numbers and findings that were not in the input are discarded, and what
survives goes through the same bounds, canary and journal as a built-in rule. A finding the agent
leaves out gets the built-in treatment. If the model cannot be reached the rules are used.

Four ways to reach a model:

```
jm agent set -provider subscription      # default: a signed-in agent CLI; usage goes to that plan
jm agent set -provider api -api-key-env ANTHROPIC_API_KEY -model claude-opus-5-6
jm agent set -harness codex              # another agent harness: claude, codex, gemini, opencode
jm agent set -provider http -url http://localhost:11434/v1 -model NAME   # an OpenAI-compatible endpoint
jm agent test                            # one real call; checks the provider answers in the agreed format
```

- **subscription** runs the Claude Code CLI in print mode with every tool off, in an empty
  folder, with API-key variables removed from its environment so the signed-in plan is what gets
  used. `jm agent set -command "..."` substitutes another CLI that reads a prompt on stdin.
- **command** runs any other agent harness as a command, the same way: empty folder, key variables
  removed, the prompt on stdin or where `{prompt}` stands. `-harness NAME` fills in the command for
  a known one. Those presets follow each tool's documented command line; `jm agent test` checks
  yours.
- **http** posts to an OpenAI-compatible chat-completions endpoint, local or remote. A key is
  optional (`-api-key-env`). The prompt leaves the machine if the address does.
- **api** calls the Claude Messages API. The key is read from the named environment variable of
  the account the service runs as; JunkMaxxer never writes it to disk. A service started by the
  sign-in launcher sees only variables set for your user account, not ones exported in a terminal.

The same agent writes program advice when asked (`jm advise`, see `ADVISE.md`). The service never
asks for advice by itself; each request is one call against the same daily limit.

Cost control: the service calls a model only when a *new* finding appears (each finding has a 6 hour
cooldown). At most `max_calls_per_day` calls are made in any 24 hours (default 4, maximum 48; failed
calls count), and the service stops at half of them (rounded up), so that commands you run still
have some.

## Limits

- The watcher measures the machine through one small probe. It cannot tell *why* a core is slow
  (heat versus another process); it reports the measurement and the candidate mechanisms.
- A throttle is a guess that fewer jobs will help; it is not canary-tested because it expires by
  itself. The next samples show whether the rate recovered.
- An agent running as the same OS user can read `JM_HOME`, including the signing key. The journal
  and receipts are tamper-evident against edits by anything without that key, not against that.
