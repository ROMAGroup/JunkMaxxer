package deploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"
)

// Do runs one entry of the task table with the installed binary. This is the whole table: what a
// host can ask for is what is written here.
func (in *Installer) Do(t Task) (string, error) {
	var args []string
	switch t.Name {
	case "setup":
		if !(t.Setup.RAMGB > 0 && t.Setup.RAMGB <= 1<<20) || t.Setup.ScratchGB < 0 {
			return "", errors.New("the setup choices make no sense")
		}
		args = t.Setup.Args()
	case "service": // the service runs its own copy, which an update of jm leaves behind
		args = []string{"daemon", "update"}
	case "report":
		args = []string{"report", "-agent"}
	default:
		return "", fmt.Errorf("this version does not know the task %q", t.Name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	return in.Run(ctx, in.Cur(), args...)
}

// ThisPlatform names the binary that fits this device best. A 32-bit program on 64-bit Windows is
// told the real processor in an environment variable.
func ThisPlatform() string {
	switch os.Getenv("PROCESSOR_ARCHITEW6432") {
	case "AMD64":
		return "windows-amd64"
	case "ARM64":
		return "windows-arm64"
	}
	return runtime.GOOS + "-" + runtime.GOARCH
}

// InstallFile installs a complete binary that is already on this device or on a stick in it.
func (in *Installer) InstallFile(m Manifest, file string) (changed bool, err error) {
	unlock, err := in.Lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	if _, err := in.Recover(); err != nil {
		return false, err
	}
	if FileSHA256(in.Cur()) == m.SHA256 {
		return false, nil
	}
	p, err := in.OpenPart(m, file)
	if err != nil {
		return false, err
	}
	if len(p.Missing()) > 0 {
		p.Close()
		return false, fmt.Errorf("%s is damaged: it does not have the hash it was made with; copy it again", file)
	}
	part, err := p.Finish()
	if err != nil {
		return false, err
	}
	if err := in.Stage(part); err != nil {
		return false, err
	}
	return true, in.Install()
}
