# REPORT.md — `jm report`

One view of everything JunkMaxxer has recorded on this machine. Every other command shows its own slice (`jm daemon status`, `jm evolve list`, `jm bench show`, ...); `jm report` reads them all once and renders the same snapshot three ways.

It only reads. No command is run, nothing is measured, no setting changes. It is safe to call at any time, including by an agent in the middle of a build. Cost: it parses the files under `JM_HOME` once. Measured on the development box (2026-12-21): about 0.1 s for a home holding one of every kind of record. The benchmark summaries (`bench.Summarize`) dominate and grow with the number of recorded runs: a single 5000-run ledger took about 4 s.

## The three renderings

| Command | For | What you get |
|---|---|---|
| `jm report` | the operator at a terminal | A plain-ASCII dashboard. `-width N` (default 100, clamped to 60..240). `-color` adds ANSI colour; it is off by default because a console that does not interpret ANSI prints the codes as text. |
| `jm report -html` | keeping, mailing, attaching to a ticket | One self-contained file: inline CSS and SVG, no JavaScript, no external URL, light and dark by `prefers-color-scheme`. Written to `JM_HOME/report/report.html` and the path is printed. `-out FILE` writes elsewhere (`-out -` prints to stdout). |
| `jm report -agent` | a language model | The compact columnar format below. Over MCP it is the tool `jm_report`. |
| `jm report -json` | scripts | The whole snapshot as JSON. |

The dashboard leads with one status line (both switches, whether the service is alive, the last check's verdict), then an ATTENTION list of what is wrong now, then one block per subsystem. A block with nothing recorded is left out and named under NOT SET UP YET with the command that starts it. A record that exists but cannot be read is named under ATTENTION as `unreadable`; it never stops the report.

`-html -out FILE` refuses a path inside `JM_HOME` (other than `JM_HOME/report/`) and any path protected in `policy.json`.

## Walking through it: `jm ui`

The dashboard is about 80 lines on a machine with a few records, so it scrolls out of a terminal. `jm ui` is the same content with keys. `jm ui -section alerts` opens one section; `?` shows this list inside it.

| Key | What it does |
|---|---|
| `1..9 0` | open that section |
| `right l Tab` | next section |
| `left h Shift-Tab` | previous section |
| `down j` | scroll down one line |
| `up k` | scroll up one line |
| `Space PgDn f` | one page down |
| `PgUp b` | one page up |
| `Home g` | top of the section |
| `End G` | end of the section |
| `/` | find text in this section; Enter searches, Esc cancels |
| `n` | next match |
| `N` | previous match |
| `w` | wrap: show text that was cut with ".." in full, or cut it again |
| `r` | read the records again now (they are also re-read when they change) |
| `o` | switch JunkMaxxer on or off (asks first) |
| `a` | switch the agent on or off (asks first) |
| `e` | write the report as a web page and show its path |
| `Ctrl-L` | draw the screen again |
| `?` | this help; any key closes it |
| `Esc` | clear the search |
| `q Ctrl-C` | quit |

It opens with whatever is recorded, reads the records again when one of them changes (a look at names, sizes and times every 5 seconds) and at least once a minute, and sends only the rows that changed to the terminal. The two switches are the only settings it can change; each asks first, and pressing the same key again undoes it (`jm on`, `jm off`, `jm agent on`, `jm agent off` do the same). Nothing heavy can be started from it.

**Single keys need a helper the machine already has**, because this toolkit has no OS-specific code: Windows PowerShell for a Windows console, `stty` for Unix terminals and Git Bash. It runs once to change the keyboard mode and once to put it back. Where neither works, and with `-lines`, `jm ui` prints a screen, takes a key, a section name or `/text`, and Enter. With the input or output redirected it prints the plain dashboard and exits.

If `jm ui` is killed outright (not `q`, `Ctrl-C` or a closed window), the shell may be left without echo: type `stty sane` and Enter, or open a new window. Colour is off with `-color=false` or when `NO_COLOR` is set.

## The agent format

A model pays for every byte of a status report on every call, so this format says each thing once: column names once per section instead of keys on every record, nothing for values at their default, and no legend in the payload. On the test fixture (a machine using every subsystem) it is about a fifth of the size of the same snapshot as indented JSON; the test `TestAgentFormatIsHalfTheJSONAndAnUnchangedMachineCostsAFewBytes` holds it to at most half.

```
$ jm report -agent          # abridged: a real payload has more sections
st:on|ag|svc|by|calls|canary|dir
1|1|watching|agent|2|1|9f2c1a7b
po:ram|rsv|scr|out|prot|dev|os|cores|tot|stor|gb|net
6144|1024|40|80|2|thinkpad-t440|windows/amd64|4|8192|hdd|500|slow wifi
be:name|label|n|fail|med|vs|noisy
gotest|before|5||42.1|base
|after-cache|5||47.2|+12.2
|lean|1|1|55|+30.6|1
@aff55dd2
```

### Legend

The legend is not sent with the payload. A model gets it once, from the `jm_report` tool description; a person gets it from `jm report -agent -legend`. It is reproduced here exactly (a test keeps this copy in step with the code):

```
jm report, agent format. A section is a line "tag:col|col" then one row per line, cells split by "|". Empty cell = the default (0, off, none); all-default columns, trailing empty cells and empty sections are left out. In be, li, lx an empty first cell repeats the row above. Measurements have 3 significant figures (k, M suffix; s = seconds); settings and counts are exact. Times are ages (45s, 12m, 3h, 2d ago; +12m = ahead). t = a line of text; a row indented by one space is still a row. The last line is @CURSOR. Pass it as since to get only the sections that changed: "-tag" means that section is now empty, and @CURSOR alone means nothing changed. Lines starting "!" are notes.
st switches and service: on = master switch; ag = agent switch (the agent runs only if on is set too); svc = idle|watching, down = stopped or stale, empty = never ran; auto = applies reversible changes itself; ivl = watch interval s (default 300); by = proposer of the last cycle; prov = agent provider (default subscription); calls = agent calls in 24h; cap = daily call limit (default 4); canary = a canary benchmark is configured; thr = governed jobs capped to this %; thru = until; why; err = control file damaged, all treated as off; lerr = the service's last error; dir = directive sha256 prefix.
po policy, declared by the operator, not probed: ram = ram_budget_mb; rsv = cache_reserve_mb; scr, out = scratch and output budget GB; prot = protected paths; dev, os, cores, tot (RAM MB), stor, gb, net = the device.
fd findings of the service: sev w = costing time now, empty = info; kind; subj; sum.
w watch samples: m = cpu (one-core MB/s; lower = machine slower) or fs (fsync ms; higher = disk slower); now, med, min, max; pts = recent values, oldest first; n = samples kept; age = newest sample; cyc = service cycles.
ev corrections journal: n = entries; bad = why verification fails (empty = chain and signatures intact); proposed, applied, kept, rolled-back, refused, failed = how many corrections ended in each status.
ej newest journal entries: age, id, act, par, src = rule|agent|operator, cls = self|measured|canary|operator, st, fnd = finding, ms0 and ms1 = canary ms before and after, det.
hw newest hardware test: id, scale, age, press = pressure phases allowed, cpus, dur s, ram = recommended ram_budget_mb, jobs = max useful jobs, stor.
hp its phases: ph, st (empty = ok), s, key = headline numbers (MB/s, GB/s, ns, ms, MB, s, %), err. hf its findings. hb the basis of its recommendation.
tu tune profiles: name, jobs = measured best job count, s = wall, mb = per-job MB, cpus, age, stop = why the sweep stopped.
be benchmarks: name, label, n = passing runs, fail, med = median wall s, vs = % against the base label (negative = faster; "base" marks it), noisy = too few runs or over 20% spread: not evidence.
lb lab targets: name, dir, run, warm and cold s, spread %, page = profile age, nexp = experiments, forged = records failing their signature.
li profile inefficiencies: tgt, kind, sum. lx newest experiments: tgt, label, v = faster|slower|no-difference|broken, d = median % against baseline (negative = faster), runs, s = spent, age.
ck newest jm check: v = PASS|FAIL|INCOMPLETE (INCOMPLETE is not a pass), age, unsealed, wall s, sum = sum of the checks s, repo. cc its checks: name, st (empty = pass; fail|unchecked), s, sum.
pb records that exist but could not be read. ms what is not set up yet. lg service log tail (only when asked for by name).
```

### Cursor and deltas

Every payload ends with a line `@CURSOR`. Pass it back and only the sections whose content changed are returned:

```
$ jm report -agent -since aff55dd2     # nothing changed
@aff55dd2
$ jm report -agent -since aff55dd2     # later: a benchmark was recorded (abridged)
be:name|label|n|fail|med|vs|noisy
gotest|before|5||42.1|base
...
@51c0d9aa
```

- A changed section is sent whole. `-tag` on its own line means that section is now empty.
- "Changed" is decided on the data, not on the text: ages such as `2h` move with the clock, and that alone never resends a section. The ages in a section you already hold are as of the payload that carried it.
- The cursor is a short id for "what this reader has seen", kept in `JM_HOME/report/cursors.json` (the 64 most recent; a few kilobytes). It is derived from the content, so asking again on an unchanged machine writes nothing.
- An unknown or expired cursor gets the full report with a first line `!unknown cursor: full report`. Losing the state file costs one full report, never a wrong answer. Deleting `JM_HOME/report/` is always safe.
- `-sections a,b` limits a payload to those tags. A filtered call with `-since` keeps what the reader had seen of the other sections. `-sections all` adds the opt-in section `lg` (the service log tail), which is left out by default because it changes on every service cycle.
- Over MCP the result is the payload text itself; its last line is the cursor.

## Limits

- **A snapshot of records, not a measurement.** The report shows what the service, `jm hwtest`, `jm bench` and the others wrote down. It measures nothing itself, and device facts are the operator's declarations in `policy.json`.
- **Signatures.** The corrections journal is verified (chain and signatures) on every report, and lab experiments that fail their signature are counted and never shown as results. The check receipt is shown as written: its signature and tree hash are not verified here. `jm check verify` does that.
- **Recent end only.** The last 60 watch samples, 8 journal entries and 5 experiments per target are kept. The terminal plots as many samples as fit its width and shows at most 8 benchmarks with 6 labels each; the HTML page and the JSON carry all benchmarks and labels.
- **Sparklines span their own minimum to maximum**, not zero, so a small wobble fills the chart. The range is printed beside each one.
- **Corrections are counted by where each ended** (its newest journal entry): proposed and later applied counts once, as applied.
- **The home's location** is shown on the dashboard, the page and in the JSON, which are the operator's. It is withheld from the agent format: paths under the home are replaced with `JM_HOME`.
- **Cursors are per home, not per agent.** Two agents can share one; each cursor still describes exactly what its holder saw. Two processes writing the state at the same instant can drop one cursor, which costs that reader one full report.
- **The same-user limit applies** as everywhere in this toolkit (see `ARCHITECTURE.md`): an agent running as the operator's OS user can read `JM_HOME` directly.

## Rollback

`jm report` changes nothing outside `JM_HOME/report/`. Remove that folder to remove every file it ever wrote.
