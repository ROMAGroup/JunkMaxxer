package chunk

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"junkmaxxer/internal/store"
	"junkmaxxer/internal/task"
)

// TestArgsHelper is the stand-in command that records its arguments and floods its output.
func TestArgsHelper(t *testing.T) {
	i := slices.Index(os.Args, "--")
	if os.Getenv("JM_TEST_ARGS_HELPER") != "1" || i < 0 {
		return
	}
	os.WriteFile(filepath.Join(os.Args[i+1], "args.txt"), []byte(strings.Join(os.Args[i+2:], "\n")), 0o600)
	os.Stdout.WriteString(strings.Repeat("x", logCap+4096))
	os.Exit(0)
}

// File and folder names come from whoever filled the source folder. They reach the command as
// single arguments and are never read by a shell. A command's output cannot fill the disk.
func TestSourceNamesAreNotCommands(t *testing.T) {
	home, src := t.TempDir(), filepath.Join(t.TempDir(), "a; touch pwned $(touch pwned) & b")
	writeFile(t, filepath.Join(src, "x.dat"), 10, 'x')
	m := task.Manifest{ID: "names", Source: src, Split: "none", TimeoutSec: 60,
		Command: []string{os.Args[0], "-test.run=^TestArgsHelper$", "--", "{out}", "{in}", "$HOME;`id`"}}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	cs, _, err := Build(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(home, m, cs, feasibleVerdict(), opts("JM_TEST_ARGS_HELPER=1")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(store.TasksDir(home), m.ID)
	got, err := os.ReadFile(filepath.Join(root, "out", "chunk-0000", "args.txt"))
	if want := src + "\n$HOME;`id`"; err != nil || string(got) != want {
		t.Fatalf("the command got %q, want %q (%v)", got, want, err)
	}
	if st, err := os.Stat(filepath.Join(root, "logs", "chunk-0000.log")); err != nil || st.Size() != logCap {
		t.Fatalf("log size %v, %v; want the cap of %d", st, err, logCap)
	}
}

// A link in the source is not followed: it could lead to a file the task was never given.
func TestLinksInTheSourceAreNotCopied(t *testing.T) {
	src, secret := t.TempDir(), filepath.Join(t.TempDir(), "key")
	writeFile(t, filepath.Join(src, "a.dat"), 10, 'a')
	writeFile(t, secret, 32, 'k')
	if err := os.Symlink(secret, filepath.Join(src, "b.dat")); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	m := fixtureManifest(t, src)
	cs, inv, err := Build(m)
	if err != nil || inv.Files != 1 || len(cs) != 1 || !slices.Equal(cs[0].Files, []string{"a.dat"}) {
		t.Fatalf("%+v, %+v, %v", cs, inv, err)
	}
}
