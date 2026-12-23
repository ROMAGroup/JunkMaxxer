package deploy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUname(t *testing.T) {
	for in, want := range map[string]string{
		"Linux x86_64\n": "linux-amd64", "Linux aarch64": "linux-arm64", "Linux armv7l": "linux-arm", "Linux armv6l": "linux-arm",
		"Linux armv5tejl": "linux-armv5", "Linux i686": "linux-386", "Darwin arm64": "darwin-arm64", "FreeBSD amd64": "freebsd-amd64",
		"Linux mips": "", "Linux": "", "": "", "'uname' is not recognized": "", "MINGW64_NT x86_64": "", "Linux i7862": "",
	} {
		if got := Uname(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// The script on the device and Uname here must agree on every machine name.
func TestTheScriptAgreesWithUname(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on this computer")
	}
	for _, s := range []string{"Linux", "Darwin", "FreeBSD", "OpenBSD", "NetBSD", "SunOS"} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			// One shell per system: starting one is what takes the time.
			ms := []string{"x86_64", "amd64", "aarch64", "arm64", "armv5tel", "armv6l", "armv7l", "riscv64", "ppc64le", "s390x", "loongarch64", "mips"}
			if s != "Linux" { // there the script also looks at the processor
				ms = append(ms, "i386", "i686")
			}
			script := "for m in " + strings.Join(ms, " ") + "; do (\nuname() { case $1 in -s) echo " + s + " ;; -m) echo $m ;; esac; }\n" + unameSh + "echo $p\n) 2>/dev/null || echo; done\n"
			c := exec.Command(sh)
			c.Stdin = strings.NewReader(script)
			out, err := c.Output()
			got := strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(out), "\r", ""), "\n"), "\n")
			if err != nil || len(got) != len(ms) {
				t.Fatalf("%v %q", err, out)
			}
			for i, m := range ms {
				if want := Uname(s + " " + m); got[i] != want {
					t.Errorf("%s %s: the script says %q, Uname %q", s, m, got[i], want)
				}
			}
		})
	}
}

func kit(t *testing.T) string {
	t.Helper()
	stick, cache := t.TempDir(), t.TempDir()
	write(t, filepath.Join(cache, BinaryName("linux-arm64")), fakeBin("good", 1, 200000))
	write(t, filepath.Join(cache, BinaryName("windows-386")), fakeBin("good", 2, 100000))
	out, err := WriteKit(stick, Kit{Version: "9", Setup: SetupArgs{RAMGB: 2}}, &Payloads{Dir: cache, Host: "x-y", Version: "9"}, []string{"linux-arm64", "windows-386"})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestKit(t *testing.T) {
	dir := kit(t)
	k, m, file, err := ReadKit(dir, "linux-arm64")
	if err != nil || k.Setup.RAMGB != 2 || m.SHA256 != FileSHA256(file) {
		t.Fatalf("%v %+v", err, m)
	}
	in := installer(t.TempDir())
	if changed, err := in.InstallFile(m, file); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, err := in.InstallFile(m, file); err != nil || changed {
		t.Fatal(changed, err)
	}
	if _, _, _, err := ReadKit(dir, "darwin-arm64"); err == nil || !strings.Contains(err.Error(), "-platforms darwin-arm64") {
		t.Error(err)
	}
	if strings.Contains(strings.ReplaceAll(read(filepath.Join(dir, "install.cmd")), "\r\n", ""), "\n") {
		t.Error("install.cmd needs CRLF line ends")
	}
	if strings.Contains(read(filepath.Join(dir, "install.sh")), "\r") {
		t.Error("install.sh must not have CR")
	}
	// No secret of this computer travels on the stick.
	for _, f := range []string{"key", "devices"} {
		if here(filepath.Join(dir, f)) {
			t.Error(f)
		}
	}
	write(t, filepath.Join(dir, "kit.json"), []byte("{"))
	if _, _, _, err := ReadKit(dir, "linux-arm64"); err == nil {
		t.Error("damaged list accepted")
	}
	if _, err := WriteKit(filepath.Join(dir, "nowhere"), Kit{}, nil, nil); err == nil {
		t.Error("wrote to a stick that is not there")
	}
}

// A virus scanner may refuse one build; the stick is still made for the rest, and says so.
func TestAKitWithoutOneOfItsBinaries(t *testing.T) {
	stick, cache := t.TempDir(), t.TempDir()
	write(t, filepath.Join(cache, BinaryName("linux-arm64")), fakeBin("good", 1, 1000))
	p := &Payloads{Dir: cache, Host: "x-y", Version: "9"}
	out, err := WriteKit(stick, Kit{Version: "9"}, p, []string{"windows-386", "linux-arm64"})
	var less *Incomplete
	if !errors.As(err, &less) || !strings.Contains(err.Error(), "windows-386") {
		t.Fatal(err)
	}
	if _, _, _, err := ReadKit(out, "linux-arm64"); err != nil {
		t.Error(err)
	}
	if _, _, _, err := ReadKit(out, "windows-386"); err == nil {
		t.Error("lists a binary it does not have")
	}
	if _, err := WriteKit(stick, Kit{}, p, []string{"windows-386"}); err == nil || errors.As(err, &less) {
		t.Error("an empty stick passed for a usable one:", err)
	}
}

func TestSSH(t *testing.T) {
	cache := t.TempDir()
	body := fakeBin("good", 1, 1000)
	for _, p := range []string{"linux-arm64", "windows-amd64"} {
		write(t, filepath.Join(cache, BinaryName(p)), body)
	}
	rep, _ := json.Marshal(SelfReport{State: State{Name: "p\x1bi", CPUs: 4, Installed: "abc"}, Setup: true, Report: "R"})
	var calls [][]string
	fail := errors.New("exit status 1")
	device := func(windows bool, line string, end error) func(io.Writer, string, ...string) error {
		return func(out io.Writer, name string, args ...string) error {
			calls = append(calls, append([]string{name}, args...))
			switch last := args[len(args)-1]; {
			case last == "uname -sm" && windows:
				return fail
			case last == "uname -sm":
				_, _ = io.WriteString(out, "Linux aarch64\n")
			case strings.Contains(last, "PROCESSOR_ARCH"):
				_, _ = io.WriteString(out, "AMD64\r\n")
			case name == "ssh":
				_, _ = io.WriteString(out, "installed\r\n")
				_, _ = io.WriteString(out, line) // without a final line end, in one piece or not
				return end
			}
			return nil
		}
	}
	s := func(run func(io.Writer, string, ...string) error) (*SSH, *bytes.Buffer) {
		calls = nil
		var out bytes.Buffer
		return &SSH{Home: t.TempDir(), Dest: "me@192.168.1.20", Args: []string{"-ram-gb=0.5"}, Payloads: &Payloads{Dir: cache, Host: "x-y", Version: "9"},
			Log: func(string, ...any) {}, Out: &out, Run: run}, &out
	}
	line := MachineLine + string(rep)

	x, out := s(device(false, line, nil))
	d, err := x.Deploy()
	if err != nil || d.Name != "pi" || !d.Setup || d.Installed != "abc" || strings.Contains(out.String(), "JM-DEVICE") || !strings.Contains(out.String(), "installed") {
		t.Fatalf("%v %+v %q", err, d, out)
	}
	if ds := Devices(x.Home); len(ds) != 1 {
		t.Error(ds)
	}
	tmp := strings.TrimPrefix(calls[1][len(calls[1])-1], "me@192.168.1.20:")
	if want := "chmod 700 T; ./T join -self -machine -platform=linux-arm64 -ram-gb=0.5; rc=$?; rm -f T; exit $rc"; calls[2][2] != strings.ReplaceAll(want, "T", tmp) {
		t.Errorf("%q", calls[2][2])
	}

	x, _ = s(device(true, line+"\r\n", nil))
	if d, err := x.Deploy(); err != nil || d.Platform != "windows-amd64" {
		t.Errorf("%v %+v", err, d)
	}
	if c := calls[len(calls)-1][2]; !strings.HasPrefix(c, `cmd /c ".\jm-deploy-`) || strings.Count(c, "del jm-deploy-") != 2 {
		t.Error(c)
	}

	x, _ = s(device(false, "Illegal instruction\n", fail))
	if _, err := x.Deploy(); !errors.Is(err, fail) || len(Devices(x.Home)) != 0 {
		t.Error(err)
	}
	x, _ = s(device(false, line, fail)) // reported, and failed
	if _, err := x.Deploy(); !errors.Is(err, fail) || len(Devices(x.Home)) != 1 {
		t.Error(err)
	}
	for _, dest := range []string{"-oProxyCommand=calc", "a b", "a;b", "", "me@host:22", "$(x)"} {
		x, _ = s(device(false, line, nil))
		x.Dest = dest
		if _, err := x.Deploy(); err == nil || calls != nil {
			t.Errorf("%q reached ssh", dest)
		}
	}
	x, _ = s(device(false, line, nil))
	x.Args = []string{"-ram-gb=1;reboot"}
	if _, err := x.Deploy(); err == nil || calls != nil {
		t.Error("an option with a shell command reached ssh")
	}
}

func TestRemoveTakesOnlyItsOwn(t *testing.T) {
	in := installer(t.TempDir())
	src := filepath.Join(in.Home, "src")
	b := fakeBin("good", 1, 1000)
	write(t, src, b)
	mine := filepath.Join(filepath.Dir(in.Cur()), "my-notes.txt")
	write(t, mine, []byte("keep"))
	if _, err := in.InstallFile(manifest(t, "p", b), src); err != nil {
		t.Fatal(err)
	}
	if left := in.Remove(); len(left) > 0 || here(in.Cur()) || !here(mine) || !here(src) {
		t.Errorf("%v", left)
	}
	if _, err := os.Stat(in.Home); err != nil {
		t.Error(err)
	}
}
