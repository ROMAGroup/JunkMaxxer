package meter

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Every command jm runs for someone goes through Run. Its arguments reach the program as they
// are: no shell reads them, so nothing in them can start a second command.
func TestArgumentsAreNotReadByAShell(t *testing.T) {
	if i := slices.Index(os.Args, "--"); i > 0 && os.Getenv("METER_ARGS_HELPER") == "1" {
		for _, a := range os.Args[i+1:] {
			os.Stdout.WriteString(a + "\n")
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	hostile := []string{"a b", "; touch pwned", "$(touch pwned)", "`touch pwned`", "| touch pwned", "%PATH%", "*"}
	argv := append([]string{os.Args[0], "-test.run=^TestArgumentsAreNotReadByAShell$", "--"}, hostile...)
	r, err := Run(argv, Options{Dir: dir, LogPath: filepath.Join(t.TempDir(), "log"), Env: []string{"METER_ARGS_HELPER=1"}})
	if err != nil || r.ExitCode != 0 || !slices.Equal(r.Tail, hostile) {
		t.Fatalf("got %q, want %q (%v)", r.Tail, hostile, err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("something ran: %v", ents)
	}
}
