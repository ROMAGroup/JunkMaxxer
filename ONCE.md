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
| The project's files | every file in the Git project, tracked or new, by content. Committing changes nothing, and another worktree with the same files counts as the same |
| Files that Git ignores | `.env`, generated files and so on, by content (above 64 MB or 5000 files: size and time) |
| Installed packages | by the installer's own list: `node_modules/.package-lock.json`, `.modules.yaml`, a virtual environment's `dist-info` names |
| The command | program, arguments, and the folder it runs in |
| The environment | every variable, except those of the terminal and of the agent's session, and the place for temporary files |
| Toolchains | place, size and time of the usual compilers and interpreters on `PATH`, and the files in which rustup, pyenv, mise and others choose a version |

If any of this cannot be told, the check runs and the last lines say why. That is so for a submodule with
changes of its own, a tracked link out of the project, a repository inside the repository, and
arguments such as `--lf` or `--watch`.

Folders that tools use as a cache (`__pycache__`, `.pytest_cache`, everything with a `CACHEDIR.TAG`
in it) do not count.

## What is never reused

- a failure, except by those who were waiting for that very run
- a pass older than 12 hours (`-max-age`, at most 7 days)
- a run during which a compared file changed
- a check that has both passed and failed on the same files: it is flaky, or depends on something
  that is not compared. `jm once` says so, and always runs it from then on

`jm check`, `jm grade`, `jm bench`, `jm tune` and the lab do not use any of this: what judges or
measures always runs.

## What it cannot see

The network, a database, the clock, files outside the project, a hand edit inside `node_modules`,
and which commit you are on (for tests that read `git describe`). For such a check:

- `-with PATH` adds a file or folder that matters, for example `-with .git/HEAD` or `-with ../shared`
- `-fresh` runs it in any case
- or use `jm exec`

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
only. Values of environment variables are not stored, only hashes keyed with this machine's key.

If a runner is killed, those who wait start again after 45 seconds.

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

**Measured** 2026-12-29 on a Windows 11 PC with 24 threads that other programs kept at 100% CPU, so the
numbers are rough: a 13.7 s test run was answered in 2.9 s, a 19.2 s one after a commit in 3.9 s, and four
agents that asked at once for a 26 s run caused one. Comparing 229 files then took 1 to 2 s; finding the
toolchains was nine tenths of that and has since become some thirty times cheaper. **Not measured yet:**
an idle machine, a low-spec one, a project with tens of thousands of files.

