package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"junkmaxxer/internal/store"
)

// Kit is the folder on a USB stick: DIR/JunkMaxxer with a binary per platform, a list of them
// with their hashes, and an installer to start by hand.
type Kit struct {
	Version  string     `json:"version"`
	Setup    SetupArgs  `json:"setup"`
	NoSetup  bool       `json:"no_setup,omitempty"`
	Binaries []Manifest `json:"binaries"`
}

const kitDir = "JunkMaxxer"

// WriteKit fills dir/JunkMaxxer. It only ever writes files with its own names there.
func WriteKit(dir string, k Kit, p *Payloads, platforms []string) (string, error) {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a folder; is the stick plugged in?", dir)
	}
	out := filepath.Join(dir, kitDir)
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", err
	}
	k.Binaries = nil
	var missing error
	for _, name := range platforms {
		pl, err := p.Get(name)
		if err != nil { // one kind that is refused does not cost the others
			missing = errors.Join(missing, fmt.Errorf("%s: %w", name, err))
			continue
		}
		to := filepath.Join(out, BinaryName(name))
		if FileSHA256(to) != pl.Manifest.SHA256 {
			err := copyTo(pl.Path, to)
			if err == nil && FileSHA256(to) != pl.Manifest.SHA256 {
				err = errors.New("does not read back as it was written; the stick may be faulty, or a virus scanner took the file")
			}
			if err != nil {
				missing = errors.Join(missing, fmt.Errorf("%s: %w", name, err))
				continue
			}
		}
		k.Binaries = append(k.Binaries, pl.Manifest)
	}
	if len(k.Binaries) == 0 {
		return "", errors.Join(errors.New("nothing to put on the stick"), missing)
	}
	b, err := json.Marshal(k)
	if err != nil {
		return "", err
	}
	for name, text := range map[string]string{
		"install.cmd":    strings.ReplaceAll(kitCmd, "\n", "\r\n"),
		"install.sh":     kitSh,
		"START-HERE.txt": strings.ReplaceAll(kitText, "\n", "\r\n"),
		"kit.json":       string(b),
	} {
		if err := store.WriteFileAtomic(filepath.Join(out, name), []byte(text), 0o644); err != nil {
			return "", err
		}
	}
	if missing != nil {
		return out, &Incomplete{missing}
	}
	return out, nil
}

// Incomplete: the stick works, for fewer kinds of device than asked.
type Incomplete struct{ Missing error }

func (e *Incomplete) Error() string { return "left out: " + e.Missing.Error() }

// ReadKit reads the list and picks the binary for a platform.
func ReadKit(dir, platform string) (Kit, Manifest, string, error) {
	var k Kit
	b, err := os.ReadFile(filepath.Join(dir, "kit.json"))
	if err != nil {
		return k, Manifest{}, "", err
	}
	if err := json.Unmarshal(b, &k); err != nil {
		return k, Manifest{}, "", errors.New("kit.json is damaged; make the stick again")
	}
	var have []string
	for _, m := range k.Binaries {
		if m.Platform == platform {
			return k, m, filepath.Join(dir, BinaryName(platform)), m.Valid()
		}
		have = append(have, m.Platform)
	}
	return k, Manifest{}, "", fmt.Errorf("this stick has no binary for %s (it has %s); on the other computer: jm deploy kit -dir ... -platforms %s", platform, strings.Join(have, ", "), platform)
}

const kitCmd = `@echo off
rem Installs JunkMaxxer for the user who runs this. No administrator rights needed.
rem PROCESSOR_ARCHITEW6432 is set when a 32-bit program started this on 64-bit Windows.
set a=%PROCESSOR_ARCHITECTURE%
if not "%PROCESSOR_ARCHITEW6432%"=="" set a=%PROCESSOR_ARCHITEW6432%
set p=386
if /i "%a%"=="AMD64" set p=amd64
if /i "%a%"=="ARM64" set p=arm64
if not exist "%~dp0jm-windows-%p%.exe" (
  echo This stick has no jm-windows-%p%.exe. It was made without it, or a virus scanner removed it.
  if "%JM_NO_PAUSE%"=="" pause
  exit /b 1
)
"%~dp0jm-windows-%p%.exe" join -kit "%~dp0." %*
set rc=%errorlevel%
if "%JM_NO_PAUSE%"=="" pause
exit /b %rc%
`

const kitSh = `#!/bin/sh
# Installs JunkMaxxer for the user who runs this: sh install.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
` + unameSh + `if [ ! -f "$here/jm-$p" ]; then
  echo "this stick has no jm-$p; make it again with: jm deploy kit -dir ... -platforms $p" >&2
  exit 1
fi
# A stick is often mounted so that nothing on it can be started; start a copy.
umask 077
d=$(mktemp -d "$HOME/jm-join-XXXXXX")
trap 'rm -rf "$d"' EXIT
trap 'exit 1' INT TERM
cp "$here/jm-$p" "$d/jm"
chmod 700 "$d/jm"
"$d/jm" join -platform "$p" -kit "$here" "$@"
`

const kitText = `JunkMaxxer on a stick
=====================

Windows:                double-click install.cmd
Linux, macOS, FreeBSD:  open a terminal in this folder and type   sh install.sh

It asks how much RAM the device has, installs for the current user only, needs no
administrator rights and no network, and puts nothing outside that user's own folders.
To see what an uninstall would remove, run on the device:  jm join -remove
`
