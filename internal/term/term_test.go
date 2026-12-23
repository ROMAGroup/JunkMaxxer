package term

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
