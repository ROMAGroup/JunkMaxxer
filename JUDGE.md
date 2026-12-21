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
  -v /home/me/repo:/jm/m0:ro -w /jm/m0 golang:1.24 go test -count=1 -json ./...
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
| `go vet ./...`, `go test -count=1 -json ./...` | in the container | the repository, read-only |
| `lake build`, `lake env lean Audit.lean`, `lake exe vectors` | in the container | a scratch copy of `proofs/` (without `.lake`), read-write |

- **Go caches.** The repository is read-only and nothing else is mounted, so Go's build cache is
  the container's own throwaway layer. Nothing a judged test writes can survive into a later
  check (a shared writable cache would let one run plant results for the next). The price:
  whatever the image has not already built is compiled again on every check, the standard
  library included. To make checks fast, bake a warm cache into the image; the container reads
  it and cannot change it:

  ```
  FROM golang:1.24
  RUN go build std            # and, if you like: COPY your module, RUN go test -run xxx ./...
  ```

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

**What `jm lab` does differently.** `jm judge` answers `lab-try` requests through the sandbox:
each build, check and timed run is one container that sees one folder, the baseline's or the
variant's, read-write (build commands write there). `jm lab try` typed directly still runs
directly, until it is wired to the same runner (`judge.LabRunner`, one line).

- **Timing includes a container start, every run, on both sides.** The comparison stays fair,
  because baseline and variant pay the same fixed cost. But the cost is real: it adds to every
  one of the ten or more commands an experiment runs, it shrinks relative differences (a 1.0 s
  workload made twice as fast, with a 0.5 s start, reads as 1.5 s against 1.0 s: 33% faster, not
  50%), and a difference smaller than the start's own run-to-run variation cannot be seen at
  all. Expect that to hide anything under about 100 ms. Use workloads of several seconds. The
  start time has not been measured on the development machine (it has no engine); the CI job
  logs three of them, and this measures yours:

  ```
  jm bench -name container-start -n 5 -- docker run --rm --pull=never --network none IMAGE true
  jm bench show container-start
  ```

- **No baseline reuse.** The lab's memory of recent baseline timings does not record where they
  were made, so the judge clears it before and after a contained experiment. Every contained
  experiment times its baseline afresh.
- **`cpu_per_wall` is meaningless** for a contained run (it measures the engine's client
  program, which only waits). Profile targets in mode `none`.
- **Build outputs are the image's.** After a contained experiment, a binary built in the target
  folder is a Linux binary, whatever its name. **A program built for Windows or macOS does not
  run in a Linux container**: the target needs a `-build` command, and it must work in the
  image.

### 2b. The agent in a box

```
jm box -dir ./work -net -env ANTHROPIC_API_KEY=$ANTHROPIC_API_KEY -- claude
jm box -dir ./work -print -- echo ok          # print the engine command, run nothing
```

The command runs in the configured image with:

- `./work` mounted read-write at `/jm/m0`, as its working folder. It is the only folder of the
  host the boxed command can read or change.
- the spool: `requests/` read-write, `results/` **read-only**, at `/jm/spool`, with
  `JM_SPOOL=/jm/spool`. The boxed command can ask and can read answers; it cannot change,
  remove or add an answer.
- `JM_PATH_MAP`, which says which host folder `/jm/m0` is, so a request can name host paths.
- no `JM_HOME`, none of your environment (only what `-env` names), and no network unless `-net`.
- the same RAM and CPU caps as judged commands.

Without an engine or an image, `jm box` refuses. It never runs the command unboxed.

Inside the box the agent asks to be judged through the spool, its only channel to the judge:

```
jm judge submit check -dir /jm/m0/repo
jm judge submit lab-try -name wordcount -label fix-map -dir /jm/m0/copy
```

That needs a `jm` built for the image in the work folder or in the image
(`CGO_ENABLED=0 GOOS=linux go build -o work/jm ./cmd/jm`). Or the agent writes the request file
itself; the format is small:

```
/jm/spool/requests/<id>.json      write to a temp name in that folder, then rename
{"id":"<id>","kind":"check","dir":"<host path of the repository>"}
{"id":"<id>","kind":"lab-try","target":"<name>","label":"<label>","dir":"<host path>","env":["K=V"]}
```

`id` is letters, digits, `_` and `-` (at most 64) and must equal the file name. Paths are
**host** paths (`JM_PATH_MAP` gives the prefix to use). The answer appears at
`/jm/spool/results/<id>.json`.

- **Protects against:** the agent's process reading `JM_HOME`, the key, the seal, hidden tests,
  or anything else on the host outside its work folder; forging a result (it has no key);
  altering a result (read-only).
- **Does not protect against, on its own:** the agent's *code* being run on the host when the
  judge judges it. With mode `none`, a test the agent wrote executes as you, outside the box,
  and can copy the key into the work folder. `jm box` prints a warning when the mode is `none`.
  **Set container mode as well.**

Check that it is working:

```
jm box -dir ./work -- sh -c 'echo "$JM_SPOOL"; ls /jm; env | grep -c ^JM_'
```

### Level 2, limits

- **A user who can run the engine can read any folder.** `docker run -v <JM_HOME>:/x` works for
  anyone allowed to talk to the engine. Containers keep *contained* code out of `JM_HOME`. They
  do nothing about an agent running on the host, as you, with `docker` on its `PATH`. That is why
  the agent goes in the box.
- **A container is not a virtual machine.** One kernel, the engine's default capabilities, the
  image's default user. An escape through a kernel or engine bug is out of scope.
- **The engine costs RAM on Windows and macOS.** There it is a virtual machine that holds its
  memory whether or not anything runs, and the host cannot reclaim the guest's file cache (see
  `jm cache`). Count it in `cache_reserve_mb`. On a machine with 4 to 8 GB that may be more than
  the isolation is worth; level 3 needs no engine.
- **Files written by a container.** On Linux with a root-run engine, files a container writes
  into a writable mount (the box's work folder, a lab target's build outputs) belong to root.
  `jm judge set -user "$(id -u):$(id -g)"` runs containers as you; the image must then work for
  that user (a writable `HOME`). With rootless engines and with Docker Desktop, leave it unset.
- **SELinux hosts** need mount labels the sandbox does not add; expect "permission denied" in
  the container there.
- **Engine messages become output.** Anything the engine prints on stderr is part of the judged
  command's output. A warning would make an exact-output comparison fail (the vectors check, a
  lab target's `-same-output`), never pass.
- **Swapped folders.** The judge resolves a requested folder once and checks it against
  `JM_HOME`. Someone able to replace that folder with a link afterwards can redirect the mount.
  A boxed agent can do that only inside its own work folder, where a link to `JM_HOME` is
  refused when it is requested; the remaining window is between that check and the engine's
  mount.
- **The check still reads a live folder.** `jm check` compares the tests with the seal and then
  runs them from the same folder, without taking a snapshot (unlike `jm grade`). An agent that
  keeps writing while it is being judged can change a test in between. The box makes concurrent
  writing the normal case, so: have the agent submit and wait.
- **Any folder can be requested.** A request may name any host folder outside `JM_HOME` and the
  policy's protected paths. The judge will run that folder's tests, or the lab target's commands
  in it. The agent cannot put code there, but it can make what is there run. List folders that
  must be left alone under `protect` in `policy.json`.
- **Shared spool.** Clients of one spool can remove each other's requests.
- **Settings on the command line.** What `-env` passes into a box or a variant appears on the
  engine's command line, which other users of the machine can read in the process list.
- **Not run on the development machine.** Container mode was written on a machine with no
  container engine. There, the construction of every engine command is tested, and the whole
  path (gate, lab runner, `jm box`) is exercised against a stand-in engine that checks the
  options and runs the command on the host. Real containers run only in CI
  (`.github/workflows/platforms.yml`, job `container`: Linux, docker), which proves the mounts,
  read-only, no network, no home, and the Go checks through the spool. Not run anywhere: podman,
  Docker Desktop on Windows or macOS, the Lean checks inside a real container (they were run
  once by hand through the stand-in engine, which executes on the host), a whole lab experiment
  in real containers (CI times single runs), and `-user`.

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
