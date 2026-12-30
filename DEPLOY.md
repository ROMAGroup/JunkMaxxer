# Putting JunkMaxxer on another device

A slow device should not have to build, download or measure more than it must. `jm deploy` runs on
your good computer: it builds the program for the other device, hands it over, checks it there and
sets it up. The slow device receives one file of about 10 MB and runs a few short commands.

## Plug in

| How | What you need | Command on the good computer |
|---|---|---|
| **USB4 / Thunderbolt cable** | that port on **both** computers, and a USB4 or Thunderbolt cable | `jm deploy` |
| **Ethernet cable** | an Ethernet port on both (a USB-to-Ethernet adapter counts); any normal cable, no router | `jm deploy` |
| **Same Wi-Fi or router** | both on a network you trust | `jm deploy -lan` |
| **USB stick** | any stick; no network at all | `jm deploy kit -dir E:\` |
| **ssh** | a device that already accepts it | `jm deploy ssh user@address` |

An ordinary USB cable (USB-A, or a USB-C charging cable) does **not** join two computers. If you
are not sure what ports the old device has, use the stick.

### With a cable or Wi-Fi

1. Good computer, in this folder: `bin\jm deploy` (add `-lan` for Wi-Fi). Add `-ram-gb 4` if you
   know how much RAM the other device has; otherwise it asks there.
2. Plug the cable in. Within about a minute a `Ready on 169.254.x.x` block appears with the exact
   lines to type and a pairing code.
3. If Windows now asks about the firewall, allow it, **public networks included**: an unnamed cable
   counts as public. Cancelling creates a block rule, which has to be deleted in *Windows Defender
   Firewall > Inbound Rules* before Windows asks again.
4. On the other device, open a terminal and type those lines:
   ```
   curl.exe -o jm.exe http://ADDRESS/win          Windows (32-bit or ARM: /win32)
   .\jm.exe join ADDRESS CODE
   curl -fsSL http://ADDRESS/sh | sh -s CODE      Linux, macOS
   ```
5. Both screens say when it is done. `jm devices` on the good computer lists it with its report.

Linux may not give a direct cable an address by itself. There:
`sudo ip addr add 169.254.77.2/16 dev <interface>` (gone after a restart).

### With a stick

1. `bin\jm deploy kit -dir E:\` with the stick's letter. It only writes its own `JunkMaxxer` folder.
2. On the other device open that folder: double-click `install.cmd`, or `sh install.sh`.
3. The device's report is written back to the stick.

### Later

- **Update:** run `jm deploy` again and, on the device, its installed `jm join` with no arguments
  (the install prints where it is: `bin` in JunkMaxxer's folder there). No code is
  needed. The background service's own copy is updated too (`jm daemon update`).
- **Work on it from here:** `jm remote` (`REMOTE.md`); then `jm remote update DEVICE` replaces the step above.
- **Remove:** on the device, `jm join -remove` lists what would go; `-apply` does it. Settings stay.

## What it changes on the device

Safe and reversible: one user's own folder and one sign-in launcher. No administrator rights and no
system setting. `-no-service` leaves out the launcher, `-no-setup` installs the program only. The
one heavy step, measuring usable RAM, runs only with `-measure`.

## When a virus scanner objects

Go programs are a [known source of false positives](https://go.dev/doc/faq#virus). On 2026-12-21
Microsoft Defender's machine-learning rule took builds from this source for
`Trojan:Win32/Bearfoos.A!ml`: first the 32-bit Windows one, then, hours after it had passed, an
unmodified 64-bit `bin/jm.exe` and the background service's copy. The smaller builds that `jm deploy`
hands out scanned clean the same evening, but **any Windows build can be hit, at any time**. A stick
picks by processor and is still made if one build is refused (it says which).

It can also remove an installed JunkMaxxer later. The device then no longer answers `jm remote`, and
`bin` and `service` in JunkMaxxer's folder there lack their programs; the scanner's history names them.
Once the scanner allows it, install again and then run `jm daemon install -apply` there: on a device
that was set up before, installing alone does not bring back a missing service.

Do not switch the scanner off. Compare the file's SHA-256 with the one `jm deploy` prints for Wi-Fi
(`certutil -hashfile jm.exe SHA256`), and report a false positive to the scanner's maker. The lasting
fixes, a clean verdict from Microsoft and a code-signing certificate, are both still open.

## What it runs on

Go's own [minimums](https://go.dev/wiki/MinimumRequirements): Windows 10 or later, macOS 13 or
later, Linux kernel 3.2 or later. x86 without SSE2 is served on Linux by `linux-386soft`.
Windows 7 and 8 cannot run it.

## Why it can be trusted

- **Pairing.** Both ends prove they know the code over TLS, bound to that one connection, before
  anything is accepted. The first download is plain HTTP, because a bare device cannot check
  anything yet; that is why only addresses that computers give themselves when
  there is no router are listened on unless you say `-lan`: a direct cable, or, rarely, Wi-Fi without one.
- **Transfer.** The file goes in chunks, each checked by hash. A cable that falls out resumes; what
  arrived is never sent again.
- **Install.** The new binary is tested on the device before it counts. Power loss at any step
  leaves a working copy, and a binary that fails its test is rolled back.
- **No remote control unless you allow it there.** During a deploy the good computer can ask for three
  things only: set up, update the service, report. Commands and file changes need a separate
  permission, given on the device (`-allow-remote`, or `jm remote allow`; see `REMOTE.md`). Nothing
  ever listens on the device. Your signing key never leaves your computer.

These rules are in `internal/rules/deploy.go` and proved in Lean (`proofs/JunkMaxxer/Transfer`,
`Install`, `Session`). `jm check proofs` checks them in seconds, before any test runs.

## Not tested yet

A real cable, a first install over Wi-Fi, a real ssh server, an install on Linux or macOS, a restart
of the device, and a truly low-spec device. The stick has been used once on a second physical device
(2026-12-21: Windows, 12 logical CPUs, 8 GB of RAM declared): installed, set up, service running.
The same device was paired and updated over Wi-Fi (2026-12-22 and 2026-12-29).
Everything else was run between two separate JunkMaxxer homes on one Windows 11 computer.
