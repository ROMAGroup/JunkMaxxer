# The judge, the sandbox and the box

`jm check` and `jm lab try` judge work that an agent did, and sign the verdict with a key in
`JM_HOME`. Two things have been true of every such verdict so far, and `ARCHITECTURE.md` says so
under each anti-cheat table:

1. **The asker can read the key.** Whoever runs `jm check` runs it with `JM_HOME` readable, so
   an agent in the same OS account can read the key and sign a verdict of its own.
2. **The judged code runs as the judge.** A check executes the repository's tests; an experiment
   executes the variant's build and program. That code has the judge's whole access to the
   machine, `JM_HOME` included.

These are separate holes and need separate fixes. This page describes three levels of isolation,
what each closes, what each leaves open, and what each costs on a weak machine.

| Setup | Can the agent's own process read `JM_HOME`? | Can code the agent wrote read `JM_HOME` while it is being judged? | Cost |
|---|---|---|---|
| 1. `none` (the default) | yes | yes | none |
| 2a. container mode only | yes | no | a container start per judged command; caches start cold |
| 2b. `jm box` only | no | **yes** | an engine |
| **2. container mode + `jm box`** | no | no | both of the above |
| 3. separate OS user, no container | no, if the permissions are right | **yes** (it runs as the judge's user) | none in RAM; one more account |
| 3 + container mode | no | no | as 2a |

Nothing here is switched on by default, and nothing changes for a machine that never runs
`jm judge set`.

## The pieces

- **`internal/sandbox`**: where a judged command runs. `none` runs it directly. `container`
  wraps it in `docker run` or `podman run` (whichever is on `PATH`). Settings live in
  `JM_HOME/sandbox.json`.
- **The spool** (`internal/judge`): a folder *outside* `JM_HOME` with `requests/` and
  `results/`. A client writes a small JSON request; the judge answers with a signed result. The
  client needs the spool's path and nothing else.
- **`jm judge serve`**: the judge. One request at a time, oldest first.
- **`jm box -- <command>`**: runs a command (an agent, usually) in a container that sees one
  work folder and the spool, and not `JM_HOME`.

```
jm judge status                     mode, engine found or not, image, spool, requests waiting
jm judge set -mode container -image NAME [-engine E] [-network] [-memory-mb N] [-cpus N] [-user UID:GID] [-spool DIR]
jm judge serve                      answer requests until Ctrl-C
jm judge once                       answer the oldest request, if any
jm judge submit check [-dir D]                              client side
jm judge submit lab-try -name N -label L [-dir D] [-env K=V]   client side
jm judge verify <result.json>       is this result the judge's own, and unedited?
jm box [-dir D] [-net] [-env K=V] [-print] -- <command>
```

## Level 1: `none`

Judged commands run directly, as you. This is what `jm` has always done, and it is still the
default.

- **Protects against:** nothing beyond the existing tripwires (seal, scans, signed receipts).
- **Does not protect against:** an agent in your account reading `JM_HOME`, the key and any
  hidden tests, forging a receipt, or its judged code doing the same.

The spool works at this level, but adds no protection by itself: a same-user agent that can
write a request can also read the key.

```
jm judge status
jm judge serve                                   # one terminal
jm judge submit check -dir ./repo                # another; prints the verdict and the result file
jm judge verify <result.json>
```

## Level 2: containers

Two switches. Use both; each one alone leaves one of the two holes open.

### 2a. Judged code in a container

```
docker pull golang:1.24                 # you choose and fetch the image; jm never pulls one
jm judge set -mode container -image golang:1.24
jm judge status
```

From then on `jm check`, and every `check` and `lab-try` the judge answers, start the commands
that execute judged code like this (the exact command for a repository in
`/home/me/repo`, with a policy whose job RAM is 4096 MB):

```
docker run --rm --pull=never --name jm-3f9c2a6d1b0e --network none --memory 4096m --memory-swap 4096m
  -v /home/me/repo:/jm/m0:ro -w /jm/m0 golang:1.24 go test -count=1 -timeout=25m0s -json ./...
```

What that enforces, each line of it proved by a test:

- `JM_HOME` is never mounted. A mount that is the home, is inside it, contains it, or reaches it
  through a link is refused before any engine is started.
- Host folders appear at fixed paths (`/jm/m0`, `/jm/m1`, ...). The working folder is translated.
  Windows paths are handled (`C:\Users\me\repo` becomes `-v C:/Users/me/repo:/jm/m0`).
- No network (`--network none`) unless you set `-network`, and then it is the engine's default
  network, never the host's.
- None of the judge's environment reaches the container. Settings that are passed on purpose (a
  lab variant's `-env`) go as `-e KEY=VALUE`, and any name starting with `JM_` is dropped.
- A RAM cap: `-memory-mb`, else the policy's job RAM (`ram_budget_mb - cache_reserve_mb`), with
  swap forbidden, so a job over its budget is stopped instead of thrashing the disk. With
  neither set there is no cap: `jm` does not guess a machine's memory.
- Never `--privileged`, never the host network, never the engine's control socket (a folder that
  holds it, at its usual places or where `DOCKER_HOST` points, is refused as a mount), never an
  image pulled silently (`--pull=never`).
- If the engine is missing, the image is not pulled, or the tool is not in the image, the check
  is reported as **unchecked** with the reason, so the verdict cannot be `PASS`. The command is
  never run on the host instead.

**What `jm check` does differently in container mode**

| Step | Runs | Sees |
|---|---|---|
| seal, proof-source scan, tree hash, vector comparison | in the judge's process, as before | the repository |
| `go vet ./...`, `go test -count=1 -timeout=25m0s -json ./...` | in the container | the repository, read-only |
| `lake build`, `lake env lean Audit.lean`, `lake exe vectors` | in the container | a scratch copy of `proofs/` (without `.lake`), read-write |

- **Go caches.** The repository is read-only and nothing else is mounted, so Go's build cache is
  the container's own throwaway layer. Nothing a judged test writes can survive into a later
  check (a shared writable cache would let one run plant results for the next). The price:
  whatever the image has not already built is compiled again on every check, the standard
  library included. `jm judge warm -apply` fixes that: it builds an image from yours with the
  standard library and vet's facts already compiled, and switches to it. The cache sits in a
  read-only image layer, so judged code can read it and cannot change it.

  Measured on a real engine (Linux CI runner, a one-test module): `jm check` took 1.2 s directly,
  12 s in a plain `golang` image, and 1.3 to 3.1 s after `jm judge warm` (which took 136 s, once).
  Add project-specific steps with `-run "go mod download"` and the like.

- **Modules.** There is no network, and the tree is read-only, so `go.mod`/`go.sum` must be
  complete and every dependency must be vendored or already in the image's module cache.
  (`jm` itself has no dependencies.)
- **Tests that write into the source tree fail.** That is the read-only mount working. Tests
  that use a temp folder are unaffected.
- **Lean.** Lake can only build inside the project folder, so the proofs are copied to a scratch
  folder, built there from nothing, and the copy is deleted. The image must contain `lake` and
  the toolchain that `proofs/lean-toolchain` pins (with no network, `elan` cannot fetch it). If
  the image has no `lake`, the three proof checks are unchecked. One image must serve both Go and
  Lean.
- **The verdict is the image's.** A Linux image judges the code as Linux code.

Not supported in container mode: writing to the repository from a check; fetching modules or a
Lean toolchain during a check (unless you set `-network`, which gives judged code the network);
`jm check vectors` (an operator command, it always runs directly).

**What `jm lab` does differently.** In container mode every way of running an experiment goes
through the sandbox: `jm lab try` and `jm lab profile` typed directly, the MCP tools, and
`lab-try` requests answered by `jm judge`. Each folder (the baseline's, the variant's) gets one
container that sees only that folder, read-write because build commands write there. A baseline
timed directly is never reused for an experiment run in containers, or the reverse.

- **Timing.** A lab experiment keeps one container per folder for its whole length and runs
  each command in it with `exec`. What an `exec` of nothing costs is measured when the container
  starts (fastest of five) and subtracted from every timing. Both were added after measuring the
  first version, which started a container per run: on a real engine that cost 0.18 s a run and
  made a program that was 49.9% faster read as 41.7% faster, because a fixed cost on both sides
  shrinks the ratio. With sessions and the subtraction the same experiment reads 49.9% in a
  container, and a command that does nothing times at 0.001 s. With a warmed image the whole
  experiment (14 commands, two builds) took 8.4 s against 7.0 s directly. `cpu_per_wall` is
  still the engine client's, so a profile's "waiting" finding means nothing in container mode.
- **Settings on the command line.** What `-env` passes into a box or a variant appears on the
  engine's command line, which other users of the machine can read in the process list.
- **Not run on the development machine.** Container mode was written on a machine with no
  container engine. There, the construction of every engine command is tested, and the whole
  path (gate, lab runner, `jm box`) is exercised against a stand-in engine that checks the
  options and runs the command on the host. Real containers run only in CI
  (`.github/workflows/platforms.yml`, job `container`: Linux, docker), which proves the mounts,
  read-only, no network, no home, and the Go checks through the spool. Not run anywhere: podman,
  Docker Desktop on Windows or macOS, the Lean checks inside a real container (they were run
  once by hand through the stand-in engine, which executes on the host), and `-user`. CI does
  run a whole lab experiment and `jm judge warm` in real containers, and fails if a `jm-`
  container is left running afterwards.

## Level 3: a separate OS user, no container

The judge runs under a second account. The agent's account cannot read that account's files, so
it cannot read the key. No engine, no extra RAM: the right level for a machine that cannot
afford a container engine.

1. Create a second account for the judge (here `jmjudge`). Its `JM_HOME` is its own default
   (`jm` uses the per-user config folder), or any folder only it can read.
2. Make a spool folder both accounts can reach, outside both home folders. `requests/` must be
   writable by the agent's account. Keep `results/` writable by the judge only: then the agent
   cannot remove or replace an answer either.
3. As `jmjudge`: `jm judge set -spool <spool>`, then `jm judge serve`.
4. As the agent's account: `JM_SPOOL=<spool> jm judge submit check -dir <repo>`.
5. The folders being judged must be readable by `jmjudge` (and writable, for a lab target with a
   build command).

In general terms, per system (standard commands of each system; none of this was run as part of
this work, and `jm` contains no code specific to any of them):

- **Linux.** `useradd -m jmjudge`; make sure its home is closed (`chmod 700 /home/jmjudge`).
  Spool: a folder such as `/srv/jm-spool` owned by `jmjudge`, mode `755`, with `requests/`
  group-writable for a group the agent's account is in. Run the judge with
  `sudo -u jmjudge jm judge serve`, or as a systemd user service of `jmjudge`. The agent's
  account must not have `sudo`, and must not be in the `docker` group (that is root).
- **macOS.** Add a standard user in System Settings. Spool under `/Users/Shared`. Run the judge
  with `sudo -u jmjudge jm judge serve`. The agent's account must not be an administrator.
- **Windows.** Add a second local standard account. Its `%APPDATA%\junkmaxxer` is closed to
  other standard accounts by default. Spool: a folder such as `C:\ProgramData\jm-spool`; grant
  the agent's account Modify on `requests` and Read on `results` (`icacls`). Run the judge in a
  session of that account, or with `runas /user:jmjudge "jm judge serve"`. The agent's account
  must not be an administrator.

Check it from the agent's account: listing the judge's `JM_HOME` must fail with a permission
error. If it lists, nothing is protected.

- **Protects against:** the agent's own process reading the key, the seal or hidden tests, and
  forging or (with `results/` closed) altering a result.
- **Does not protect against:**
  - **The agent's code when judged.** In mode `none` the tests and programs the agent wrote are
    executed *by the judge's account*. They can read the key and write it somewhere the agent
    can read. The seal stops edited test files; it does not stop the code under test, which runs
    in the same process as the tests. To close this, add container mode for the judge
    (`jm judge set -mode container ...` as `jmjudge`), which brings back the engine's cost. If
    you stay without it, level 3 stops casual and direct access, not a determined agent.
  - An administrator, root, or anyone who can become the judge's account.
  - Everything listed under "Level 2, limits" that is not about containers: the live folder, any
    folder can be requested, the shared spool.

## Results and what a signature means

A result is a JSON file: the verdict (the gate's receipt, or the lab's record), the request
exactly as the judge read it, that request's SHA-256, where judged commands ran, and an HMAC made
with the key in `JM_HOME`.

```
jm judge verify <result.json>
```

checks the HMAC, that the request inside is the one the digest names, and that the verdict
answers that request (same id, same kind, same target and label). For a check it then says
whether the code on disk is still the code that was checked.

- Only the holder of the key can verify. A boxed agent cannot, by design; it has to take the
  file as it finds it. `jm judge submit` compares the result's request digest with the request
  it wrote, which catches a mix-up, not a forgery.
- A signature says "the judge of this `JM_HOME` wrote this about that request". It says nothing
  about whether the judged code could reach the key while it ran. The result records the sandbox
  setting (`"sandbox": "none: ..."` or `"container: ..."`) so that this can be read off it.
- A request that is malformed (too large, unknown fields, a bad id, an unknown kind, a relative
  path, a path into `JM_HOME` or a protected folder) gets a signed refusal and is removed. More
  than 64 waiting requests: the newest are refused. A used id is dropped; results are written
  once.
- Interrupting `jm judge serve` during a request writes no result; the request is judged again
  at the next start. (An interrupted `lab-try` may leave a `broken` line in the lab's own
  history.)

## Rolling back

```
jm judge set -mode none          # judged commands run directly again
```

or delete `JM_HOME/sandbox.json`. The spool is plain files and can be deleted when no judge is
running. Nothing else on the machine was changed: no service is installed, no image is pulled or
removed, and the engine's own settings are untouched.
