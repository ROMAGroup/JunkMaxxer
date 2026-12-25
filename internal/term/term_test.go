package term

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const inTerminal = "JM_TEST_TERMINAL" // the file that the child process reports to

// The test binary doubles as the program inside the terminal.
func TestMain(m *testing.M) {
	if to := os.Getenv(inTerminal); to != "" {
		said := "ok"
		if err := roundTrip(); err != nil {
			said = err.Error()
		}
		if os.WriteFile(to+".tmp", []byte(said), 0o600) != nil || os.Rename(to+".tmp", to) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// mode reads the terminal's settings through the same helper, and leaves them as they are.
func mode() (string, error) {
	var last error
	for _, h := range helpers {
		if h.console && !IsDevice(os.Stdin) {
			continue
		}
		if _, err := exec.LookPath(h.set[0][0]); err != nil {
			continue
		}
		state, err := run(os.Stdin, os.Stdout, h.set[0])
		if err == nil && h.saved.MatchString(state) {
			_, err = run(os.Stdin, os.Stdout, h.restore(state))
			return state, err
		}
		last = fmt.Errorf("%s: %q, %v", h.name, state, err)
	}
	return "", fmt.Errorf("no helper reads this terminal: %w", last)
}

func roundTrip() error {
	helperTimeout = 2 * time.Minute // it is not the speed that is tested
	before, err := mode()
	if err != nil {
		return err
	}
	restore, err := Raw(os.Stdin, os.Stdout)
	if err != nil {
		return err
	}
	during, err := mode()
	if err != nil {
		return err
	}
	if err := restore(); err != nil {
		return err
	}
	after, err := mode()
	if err != nil {
		return err
	}
	if during == before || after != before {
		return fmt.Errorf("before %q, during %q, after %q", before, during, after)
	}
	return nil
}

// A real terminal, without a window: script makes one on Linux, conhost on Windows.
func TestRawInARealTerminal(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var cmd *exec.Cmd
	if host := filepath.Join(os.Getenv("SystemRoot"), "System32", "conhost.exe"); os.Getenv("SystemRoot") != "" && exists(host) {
		cmd = exec.Command(host, "--headless", exe)
	} else if v, err := exec.Command("script", "--version").Output(); err == nil && strings.Contains(string(v), "util-linux") {
		cmd = exec.Command("script", "-qec", "'"+exe+"'", os.DevNull)
	} else {
		t.Skip("nothing here makes a terminal")
	}
	to := filepath.Join(t.TempDir(), "said")
	cmd.Env = append(os.Environ(), inTerminal+"="+to, "TERM=xterm")
	in, err := cmd.StdinPipe() // held open: at its end the terminal goes away
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Minute); !exists(to) && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	in.Close()
	late := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
	_ = cmd.Wait()
	late.Stop()
	if b, err := os.ReadFile(to); err != nil || string(b) != "ok" {
		t.Errorf("%s %v", b, err)
	}
}

func exists(name string) bool { _, err := os.Stat(name); return err == nil }

func TestRawRefusesWhatIsNotATerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if restore, err := Raw(r, f); err == nil {
		_ = restore()
		t.Error("a pipe and a file were taken for a terminal")
	}
	if fi, _ := f.Stat(); fi.Size() != 0 {
		t.Error("something was written to the output")
	}
	t.Setenv("TERM", "dumb")
	if _, err := Raw(os.Stdin, os.Stdout); err == nil || !strings.Contains(err.Error(), "TERM=dumb") {
		t.Errorf("TERM=dumb: %v", err)
	}
}

// The saved state goes back on a command line, so only what a helper really prints is accepted.
func TestSavedStateIsChecked(t *testing.T) {
	good := map[string]string{"powershell": "503 7", "stty": "4500:5:bf:8a3b:3:1c:7f:15:4:0:1:0"}
	for _, h := range helpers {
		if !h.saved.MatchString(good[h.name]) {
			t.Errorf("%s: refused %q", h.name, good[h.name])
		}
		for _, bad := range []string{"", "1 2;calc", "-a", "a b", "$(x)", "1 2\n3"} {
			if h.saved.MatchString(bad) {
				t.Errorf("%s: accepted %q", h.name, bad)
			}
		}
	}
}
