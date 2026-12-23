package deploy

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"crypto/rand"

	"junkmaxxer/internal/store"
)

// Uname maps the answer of "uname -sm" to a platform; "" if it is not one.
func Uname(s string) string {
	f := strings.Fields(s)
	if len(f) < 2 {
		return ""
	}
	os, ok := map[string]string{"Linux": "linux", "Darwin": "darwin", "FreeBSD": "freebsd", "OpenBSD": "openbsd", "NetBSD": "netbsd"}[f[0]]
	if !ok {
		return ""
	}
	m := f[1]
	arch := map[string]string{"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64", "riscv64": "riscv64",
		"ppc64le": "ppc64le", "s390x": "s390x", "loongarch64": "loong64"}[m]
	switch {
	case arch != "":
	case strings.HasPrefix(m, "armv5"):
		arch = "armv5"
	case strings.HasPrefix(m, "arm"):
		arch = "arm"
	case len(m) == 4 && m[0] == 'i' && m[2:] == "86":
		arch = "386"
	default:
		return ""
	}
	return os + "-" + arch
}

// MachineLine starts the line in which "jm join -self -machine" reports to the ssh route.
const MachineLine = "JM-DEVICE "

// SelfReport is what follows it.
type SelfReport struct {
	State  State  `json:"state"`
	Setup  bool   `json:"setup"`
	Error  string `json:"error,omitempty"`
	Report string `json:"report,omitempty"`
}

// SSH installs through the system's own ssh and scp, which do the encryption and know the user's
// keys and hosts.
type SSH struct {
	Home     string
	Dest     string // user@host, or a name from ~/.ssh/config
	Platform string // "" to ask the device
	Args     []string
	Payloads *Payloads
	Log      func(format string, args ...any)
	Out      io.Writer
	// Run runs ssh or scp with the terminal attached for passwords, and out as standard output.
	Run func(out io.Writer, name string, args ...string) error
}

// A destination is handed to another program and must not be taken for one of its options.
var sshDest = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]*$`)

var sshArg = regexp.MustCompile(`^-[a-z][a-z0-9-]*(=[A-Za-z0-9.]+)?$`)

// Deploy probes the device, copies one file, runs it, and removes that file again.
func (s *SSH) Deploy() (Device, error) {
	var d Device
	if !sshDest.MatchString(s.Dest) {
		return d, fmt.Errorf("%q is not something ssh can connect to; it looks like user@192.168.1.20", s.Dest)
	}
	for _, a := range s.Args { // they pass through a shell on the other side
		if !sshArg.MatchString(a) {
			return d, fmt.Errorf("unexpected option %q", a)
		}
	}
	plat := s.Platform
	if plat == "" {
		var out strings.Builder
		err := s.Run(&out, "ssh", s.Dest, "uname -sm")
		if plat = Uname(out.String()); plat == "" {
			out.Reset()
			if err2 := s.Run(&out, "ssh", s.Dest, "cmd /c echo %PROCESSOR_ARCHITECTURE%"); err2 != nil && err != nil {
				return d, fmt.Errorf("could not ask %s what it is: %w", s.Dest, err2)
			}
			switch strings.ToUpper(strings.TrimSpace(out.String())) {
			case "AMD64":
				plat = "windows-amd64"
			case "ARM64":
				plat = "windows-arm64"
			case "X86":
				plat = "windows-386"
			default:
				return d, fmt.Errorf("%s did not say what kind of device it is; give -platform (jm deploy -h)", s.Dest)
			}
		}
	}
	pl, err := s.Payloads.Get(plat)
	if err != nil {
		return d, err
	}
	r, err := store.RandHex(4)
	if err != nil {
		return d, err
	}
	tmp := "jm-deploy-" + r // a name nothing else has; the only file that is removed afterwards
	win := strings.HasPrefix(plat, "windows-")
	if win {
		tmp += ".exe"
	}
	s.Log("%s is %s; copying %.1f MB ...", s.Dest, plat, float64(pl.Manifest.Size)/(1<<20))
	if err := s.Run(s.Out, "scp", "-q", pl.Path, s.Dest+":"+tmp); err != nil {
		return d, fmt.Errorf("copy to %s: %w", s.Dest, err)
	}
	join := " join -self -machine -platform=" + plat + " " + strings.Join(s.Args, " ")
	remote := fmt.Sprintf("chmod 700 %s; ./%s%s; rc=$?; rm -f %s; exit $rc", tmp, tmp, join, tmp)
	if win {
		remote = fmt.Sprintf(`cmd /c ".\%s%s && (del %s) || (del %s & exit 1)"`, tmp, join, tmp, tmp)
	}
	f := &machineFilter{out: s.Out}
	err = s.Run(f, "ssh", s.Dest, remote)
	f.flush()
	if f.found == nil {
		if err == nil {
			err = errors.New("it did not report back")
		}
		return d, fmt.Errorf("install on %s: %w", s.Dest, err)
	}
	rep := *f.found
	d = Device{ID: "ssh-" + strings.ToLower(strings.NewReplacer("@", "-", ".", "-").Replace(s.Dest)), Name: oneLine(rep.State.Name),
		Platform: plat, CPUs: rep.State.CPUs, Version: pl.Manifest.Version, Setup: rep.Setup, Installed: oneLine(rep.State.Installed), LastError: oneLine(rep.Error),
		Seen: time.Now().UTC().Truncate(time.Second), Key: make([]byte, 32)}
	if len(d.ID) > 60 {
		d.ID = d.ID[:60]
	}
	// Never used by this route, but a record without a secret key would let anybody claim it.
	if _, rerr := rand.Read(d.Key); rerr != nil {
		return d, rerr
	}
	if serr := d.save(s.Home); serr != nil {
		return d, serr
	}
	if rep.Report != "" {
		if serr := keep(s.Home, d, "report.txt", rep.Report); serr != nil {
			return d, serr
		}
	}
	return d, err
}

// machineFilter passes text on and keeps the one line meant for this program.
type machineFilter struct {
	out   io.Writer
	line  []byte
	found *SelfReport
}

func (f *machineFilter) Write(b []byte) (int, error) {
	for _, c := range b {
		if len(f.line) < 4<<20 {
			f.line = append(f.line, c)
		}
		if c == '\n' {
			f.flush()
		}
	}
	return len(b), nil
}

func (f *machineFilter) flush() {
	s := string(f.line)
	f.line = f.line[:0]
	if j, ok := strings.CutPrefix(strings.TrimSpace(s), strings.TrimSpace(MachineLine)+" "); ok {
		var r SelfReport
		if json.Unmarshal([]byte(j), &r) == nil {
			f.found = &r
			return
		}
	}
	w := bufio.NewWriter(f.out)
	_, _ = w.WriteString(clean(s))
	_ = w.Flush()
}
