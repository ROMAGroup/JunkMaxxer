# Working on another device from here

`jm remote` lets this computer, or a coding agent on it, run commands and edit files on a device
that JunkMaxxer was put on. The slow device then needs no agent, no editor and no person in front of
it: its background service does the listening-in at next to no cost, and the thinking happens here.

## Once, on the device

A person there gives the permission. Nothing you type on this computer can give it. (The device runs the program it got from this
computer, so pair only with one you trust.)

- **Not paired with this computer yet** (also after an install from a stick): run `jm deploy -lan`
  here, and there the lines it prints, with `-allow-remote` added to the last one:
  `.\jm.exe join ADDRESS CODE -allow-remote`.
- **Already paired by `jm deploy`:** there, `jm remote allow`.

On the first use Windows may ask on **this** computer whether jm may accept connections. It must be
allowed for the kind of network in use (a home Wi-Fi is often marked public). The device needs no
such rule: it opens no port.

## Then, from here

```
jm remote ping DEVICE                                   is it there?
jm remote run DEVICE -- ipconfig                        any command; output and exit code come back
jm remote run DEVICE -script fix.ps1 -- powershell -NoProfile -ExecutionPolicy Bypass -File {}
jm remote ls DEVICE Documents                           relative paths start in the user's folder
jm remote get DEVICE notes.txt                          print a file, or add a name to save it here
jm remote put DEVICE local.txt notes.txt [-over]        send one
jm remote edit DEVICE notes.txt -old "a" -new "b"       change text that is there exactly once
jm remote undo DEVICE [CHANGE]                          put the previous version back
jm remote log DEVICE                                    what was done there
jm remote update DEVICE                                 this computer's version of JunkMaxxer
```

`DEVICE` is the name that `jm devices` shows. A script avoids quoting twice; `{}` is its path there.
In Git Bash set `MSYS_NO_PATHCONV=1`, or it rewrites arguments such as `/c`.

## What it can and cannot do

- **Everything the signed-in user can do there**, and nothing that needs an administrator. This is a
  strong permission: whoever controls this computer's account controls the device's account too.
- **Never as administrator.** `join -allow-remote` and `remote allow` refuse to run in an
  administrator's terminal, and a service that was started with such rights does no remote work until
  the next sign-in starts it normally.
- **Files are safe to edit.** A write goes through only if the file still is what was read, so a
  change made meanwhile on the device is never lost. The old version is kept (the last 200 changes,
  at most 512 MB) and `undo` restores it, unless the file was changed again since. Folders that the
  device's policy protects are refused. This covers `put`, `edit` and `undo` (while
  folders are protected, names of network shares, and drive letters that stand for a folder or a share, are refused for these too); what a command run with `run`
  does is not kept and cannot be undone.
- **Commands** get the device's own job limits (as `jm exec` gives them), stop after 10 minutes unless
  `-timeout` says otherwise, and stop when the connection, the permission or JunkMaxxer ends.
  That includes what the command started, as far as the device's own `taskkill` or `ps` finds it: not a
  program whose own parent has already ended, and nothing where the tool is missing.

## When the two are in different places

Put both on the same overlay network, such as [Tailscale](https://tailscale.com/kb/1015/100.x-addresses)
(free for personal use; both sign in to one account). It gives each a fixed `100.x` address that works
from any internet connection, without opening a port on a router. JunkMaxxer finds that address by
itself. Two devices that already work together learn it the next time they talk; to pair over it:
`jm deploy -addr 100.x.y.z` with this computer's own address, and on the device
`jm join 100.x.y.z CODE -allow-remote`.

Tailscale on Windows connects at sign-in, and a device's key there expires after 180 days unless that
is switched off in its admin page. *Not tested yet with a real overlay network.*

## Ending it

On the device: `jm remote off`. It takes effect within seconds, also for a running command. `jm off`
(everything) and `jm join -remove` (uninstall) end it as well. So does pairing with another computer:
the permission does not move along.

## How it works

The device calls, this computer answers. While it is allowed, the service tries this computer's known
private addresses every 10 seconds, and every second for two minutes after work. This computer listens
(port 7718) only while a `jm remote` command waits, so in between there is no open port at either end.
The connection is the one `jm deploy` uses: TLS 1.3, and both ends prove that they hold the key from
the pairing before anything is said. Up to four commands can run at once.

The three decisions (who may, when a file may be written, how often to call) are in
`internal/rules/remote.go` and proved in `proofs/JunkMaxxer/Remote.lean`.

**Measured** 2026-12-22, both ends on one Windows 11 computer: 1 to 3 s per command while working, up
to about 10 s for the first; the idle service used 0.14 s of CPU in 50 s (0.3% of one core) and 15 MB.

## Limits

- No answer from a device that is on and on the same network: a virus scanner there may have removed
  JunkMaxxer ([`DEPLOY.md`](DEPLOY.md), "When a virus scanner objects").
- The device must be on, awake and signed in, and both must share a network. In different places that
  takes a private overlay network on both, see above; JunkMaxxer has no relay of its own.
- If this computer's address changes while the device is away, the device looks it up by name; where
  that fails, pair again.
- A command has no keyboard: programs that ask questions get an empty answer.
- An updated file gets its folder's default access rights on Windows, not special ones it had.
- Linux and macOS devices: compiled and vetted only.
