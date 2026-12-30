# Checks that run once (`jm once`)

Agents repeat themselves. They run the tests, commit, and run them again. A second agent starts the
same tests in another worktree. On a weak machine every repeat costs minutes and the RAM of a whole
build, for an answer that is already known.

```
jm once -- go test ./...
jm once -- npm test
jm once -- pytest -q
```

This is `jm exec` (same caps, same flags) with two differences:

- **It passed before and nothing changed since:** nothing runs. You get the end of that run's output,
  exit code 0, and a line that starts with `NOT RUN`.
- **Somebody runs the same check right now:** it waits and hands on that result, a failure too. Ten
  agents that ask at once cost one run, and those that wait hold no RAM.

It needs no setup and no knowledge of the language.

## What "nothing changed" means

| Compared | How |
|---|---|
| The project's files | every file on disk in the Git project, tracked or new, by its bytes, name and right to be run. Submodules too. Committing changes nothing, and another worktree with the same files counts as the same (not if Git writes other line endings there) |
| Files that Git ignores | `.env`, generated files and so on, the same way |
| Installed packages | by the installer's own lists: `node_modules/.package-lock.json`, pnpm's and Yarn's, a virtual environment's `dist-info` names |
| The command | program, arguments, the folder it runs in, and whether it is `-raw` |
| The environment | every variable, except those of the terminal and of the agent's session, and the place for temporary files |
| Toolchains | place, size and time of the usual compilers and interpreters on `PATH`, and the files in which rustup, pyenv, mise and others choose a version |

A folder that a link leads to is read through the link, wherever it is.

Not compared: what tools keep for their own speed (`__pycache__`, `.pytest_cache`, everything with a
`CACHEDIR.TAG` in it, `*.pyc`, `*.tsbuildinfo`), where Git ignores it, where there is no Git, or behind a
link; empty folders; and how many jobs the check may use.

If something cannot be told, the check runs and the last lines say why: more than 100,000 files, more
than 512 MB to read, a file that cannot be read, a hook's `GIT_DIR` with no `.git` in sight, or arguments such as `--lf` or `--watch`.

The first look reads every file, which takes a while in a large project; it says so. After that a file is
read again only if its size or its time of change is another one.

## What is never reused

- a failure, except by those who were waiting for that very run
- a pass older than 12 hours (`-max-age`, at most 7 days)
- a run during which a compared file changed, or the result of another's run if your files changed
  while you waited for it
- a check that has both passed and failed on the same files: it is flaky, or depends on something
  that is not compared. `jm once` says so, and always runs it from then on

`jm check`, `jm grade`, `jm bench`, `jm tune` and the lab do not use any of this, and `jm once` does
not answer for a command line that names one of them. It cannot see one inside a script: do not put
`jm once` in front of a script that judges.

## What it cannot see

The network, a database, the clock, files outside the project, a hand edit inside `node_modules`, a
file changed so that its size and time stay the same, what is staged, and which commit you are on.
For such a check:

- `-with PATH` adds a file or folder outside the project, for example `-with ../shared`
- `-commit` makes the commit and the tags count, for a check that reads `git describe`
- `-fresh` runs it in any case
- or use `jm exec`, also for a check of what is staged (a pre-commit hook)

**A `NOT RUN` answer is not a test run.** Say so when you report it, and run the check for real
before something that cannot be taken back.

## If it keeps running

The line `once: it ran because of this:` names what is different: files, a variable, a tool. A check
that writes a report into the project changes the files it is compared by. If Git ignores that
report, name it: `jm once -ignore coverage -- npm test`.

A command whose purpose is what it writes, such as a build, does not belong here: when nothing runs,
nothing is written.

## The rest

```
jm once -stats        how many checks were asked for, how many ran, and the time of the rest
jm once -clear        forget all results
```

Results are in `JM_HOME/once`: the newest 500, each with at most 16 KB of output, readable by you
only, and for each project a list of what its files held. Values of environment variables are not stored, only hashes keyed with this machine's key.

The output is kept as it is, so a secret that a check prints is in there.

If a runner is killed, those who wait start again after 45 seconds. One that hangs holds those who wait
for it as long as it would hold you; `-timeout` limits the wait and, after it, the run.

**Undo:** use `jm exec` instead; `jm once -clear` removes what was kept.

## Why it can be trusted

`proofs/JunkMaxxer/Once.lean` proves that an answer from the record is the one a run would give, in
whatever order checks ran and whatever changed meanwhile, for a check whose outcome depends only on
what is compared (`same_answer`). It also shows why the files are compared again after a run
(`without_the_second_look`). Whether *your* check is such a check is the assumption; the list above is
where it can fail.

## Is it worth it?

It depends on how often checks repeat. Others have counted: 17% of 1100 test runs in one team's 72
hours [followed no edit at all](https://github.com/justinlindh/human-in-the-loop/pull/798), and
1259 repeats of that kind cost another [24.9 hours over 300 agent
jobs](https://github.com/Evan-Kim2028/workflow-skills/pull/233). In this project's own history, one
agent working alone, it was 36 of 600 (6%). It pays most with several agents or worktrees.

**Measured** 2026-12-29 and 30 on a Windows 11 PC with 24 threads that other programs kept at 100% CPU
and short of RAM, so the numbers are rough, and from before the last changes to how files are looked at:

| | |
|---|---|
| this repository, 229 files: first look, later looks | 1.6 s; 0.1 to 0.5 s |
| 20,000 files of 8 KB: first look, later looks | 143 s; 1.6 and 4.4 s |
| four agents that asked at once for a 26 s test run | one run |

So the first look at a large project can cost more than a short check, once. **Not measured yet:** an
idle machine and a low-spec one.
