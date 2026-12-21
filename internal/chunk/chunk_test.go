package chunk

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"junkmaxxer/internal/store"
	"junkmaxxer/internal/task"
)

// TestHelperProcess is the stand-in "command" for these tests. It runs only when the test binary is
// invoked with JM_TEST_HELPER=1, so it works on every OS without any shell.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("JM_TEST_HELPER") != "1" {
		return
	}
	args := os.Args
	i := slices.Index(args, "--")
	if i < 0 || i+2 >= len(args) {
		os.Exit(2)
	}
	in, out := args[i+1], args[i+2]
	entries, err := os.ReadDir(in)
	if err != nil {
		os.Exit(3)
	}
	for _, e := range entries {
		if os.Getenv("JM_TEST_FAIL") == "1" && strings.HasPrefix(e.Name(), "bad") {
			os.Exit(4)
		}
		b, err := os.ReadFile(filepath.Join(in, e.Name()))
		if err != nil {
			os.Exit(5)
		}
		if err := os.WriteFile(filepath.Join(out, e.Name()+".out"), append([]byte("processed "), b[:min(len(b), 8)]...), 0o600); err != nil {
			os.Exit(6)
		}
	}
	os.Exit(0)
}

func helperCommand() []string {
	return []string{os.Args[0], "-test.run=^TestHelperProcess$", "--", "{in}", "{out}"}
}

func writeFile(t *testing.T, p string, size int, fill byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, bytes.Repeat([]byte{fill}, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Three 600 KB files in 1 MB chunks: each file is its own chunk.
func fixtureSource(t *testing.T) string {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a.dat"), 600<<10, 'a')
	writeFile(t, filepath.Join(src, "b.dat"), 600<<10, 'b')
	writeFile(t, filepath.Join(src, "bad.dat"), 600<<10, 'x')
	return src
}

func fixtureManifest(t *testing.T, src string) task.Manifest {
	t.Helper()
	m := task.Manifest{ID: "fixture", Source: src, Split: "files", ChunkMB: 1,
		OutputRatio: 0.01, Command: helperCommand(), TimeoutSec: 60}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	return m
}

func feasibleVerdict() task.Verdict {
	return task.Verdict{Feasible: true, Concurrency: 2, PerChunkDisk: 2 << 20}
}

// opts returns run options with budgets large enough for the fixtures.
func opts(env ...string) Options {
	return Options{Env: env, ScratchBudget: 64 << 20, OutputBudget: 64 << 20}
}

func helperOpts(extra ...string) Options {
	return opts(append([]string{"JM_TEST_HELPER=1"}, extra...)...)
}

func TestBuildFilesGroupsWithinChunkSize(t *testing.T) {
	src := fixtureSource(t)
	m := task.Manifest{ID: "b", Source: src, Split: "files", ChunkMB: 1, Command: []string{"c"}}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	cs, inv, err := Build(m)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 3 || inv.Chunks != 3 || inv.Files != 3 {
		t.Fatalf("600 KB files in 1 MB chunks should give 3 chunks, got %d", len(cs))
	}
	if inv.Bytes != 3*600<<10 {
		t.Errorf("inventory bytes = %d", inv.Bytes)
	}
}

func TestBuildBytesCoversWholeFile(t *testing.T) {
	src := filepath.Join(t.TempDir(), "big.bin")
	writeFile(t, src, 2500<<10, 'z')
	m := task.Manifest{ID: "b", Source: src, Split: "bytes", ChunkMB: 1, Command: []string{"c"}}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	cs, inv, err := Build(m)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, c := range cs {
		total += c.Size
	}
	if total != 2500<<10 || inv.Chunks != 3 {
		t.Fatalf("byte chunks cover %d bytes in %d chunks", total, len(cs))
	}
}

func TestRunResumesAfterFailureWithoutRedoingDoneChunks(t *testing.T) {
	home := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	cs, _, err := Build(m)
	if err != nil {
		t.Fatal(err)
	}
	outRoot := filepath.Join(store.TasksDir(home), m.ID, "out")

	// First run: the chunk holding bad.dat fails.
	if err := Run(home, m, cs, feasibleVerdict(), helperOpts("JM_TEST_FAIL=1")); err == nil {
		t.Fatal("run with a failing chunk must report an error")
	}
	info0, err := os.Stat(filepath.Join(outRoot, "chunk-0000"))
	if err != nil {
		t.Fatalf("chunk 0 should be done after the first run: %v", err)
	}

	// Second run without the injected failure: only the failed chunk runs again.
	if err := Run(home, m, cs, feasibleVerdict(), helperOpts()); err != nil {
		t.Fatalf("resume should succeed: %v", err)
	}
	after, err := os.Stat(filepath.Join(outRoot, "chunk-0000"))
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(info0.ModTime()) {
		t.Error("chunk 0 was redone on resume; finished work must be skipped")
	}

	journal, err := os.ReadFile(filepath.Join(store.TasksDir(home), m.ID, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(journal), `"index":0,"status":"done"`); n != 1 {
		t.Errorf("chunk 0 recorded done %d times, want 1", n)
	}
	entries, _ := os.ReadDir(filepath.Join(store.TasksDir(home), m.ID, "scratch"))
	if len(entries) != 0 {
		t.Errorf("scratch should be empty after the run, has %d entries", len(entries))
	}
}

func TestChangedManifestCannotResume(t *testing.T) {
	home := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	cs, _, _ := Build(m)
	if err := Run(home, m, cs, feasibleVerdict(), helperOpts()); err != nil {
		t.Fatal(err)
	}
	m.Command = append(m.Command, "--changed")
	err := Run(home, m, cs, feasibleVerdict(), helperOpts())
	if err == nil || !strings.Contains(err.Error(), "different manifest") {
		t.Fatalf("a changed manifest must not resume into the same outputs: %v", err)
	}
}

func TestInfeasibleVerdictRefusesToRun(t *testing.T) {
	home := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	cs, _, _ := Build(m)
	bad := task.Verdict{Feasible: false, Blockers: []string{"too big"}}
	err := Run(home, m, cs, bad, opts())
	if err == nil || !strings.Contains(err.Error(), "too big") {
		t.Fatalf("an infeasible verdict must stop the run before anything starts: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(store.TasksDir(home), m.ID)); !errors.Is(statErr, os.ErrNotExist) {
		t.Error("an infeasible run must not create task state")
	}
}

func TestLockBlocksConcurrentRunUnlessForced(t *testing.T) {
	home := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	cs, _, _ := Build(m)
	root := filepath.Join(store.TasksDir(home), m.ID)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "run.lock"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(home, m, cs, feasibleVerdict(), helperOpts()); err == nil {
		t.Fatal("an existing run lock must block a second run")
	}
	o := helperOpts()
	o.Force = true
	if err := Run(home, m, cs, feasibleVerdict(), o); err != nil {
		t.Fatalf("-force should take over a crashed run: %v", err)
	}
}

func TestOutputDirOwnedByAnotherTaskIsNeverWrittenOrCleared(t *testing.T) {
	home := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	m.OutputDir = t.TempDir()
	cs, _, _ := Build(m)

	// Someone else's data lives where this task would write its chunk outputs.
	precious := filepath.Join(m.OutputDir, m.ID)
	writeFile(t, filepath.Join(precious, "chunk-0000", "keep.txt"), 10, 'k')
	writeFile(t, filepath.Join(precious, "notes.txt"), 10, 'n')

	err := Run(home, m, cs, feasibleVerdict(), helperOpts())
	if err == nil || !strings.Contains(err.Error(), "did not create") {
		t.Fatalf("a non-empty output folder JunkMaxxer did not create must be refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(precious, "chunk-0000", "keep.txt")); err != nil {
		t.Fatal("someone else's file was removed")
	}
}

func TestOutputDirMarkedForAnotherTaskIsRefused(t *testing.T) {
	home := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	m.OutputDir = t.TempDir()
	cs, _, _ := Build(m)
	dir := filepath.Join(m.OutputDir, m.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "owner.json"), []byte(`{"task":"someone-else"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(home, m, cs, feasibleVerdict(), helperOpts()); err == nil {
		t.Fatal("an output folder owned by another task must be refused")
	}
}

func TestOutputInsideProtectedLocationIsRefused(t *testing.T) {
	home := t.TempDir()
	protected := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	m.OutputDir = filepath.Join(protected, "out")
	cs, _, _ := Build(m)
	o := helperOpts()
	o.Protect = []string{protected}
	if err := Run(home, m, cs, feasibleVerdict(), o); err == nil {
		t.Fatal("outputs must never be written inside a protected location")
	}
	if _, err := os.Stat(m.OutputDir); !errors.Is(err, os.ErrNotExist) {
		t.Error("a refused run must not create the output folder")
	}
}

func TestScratchBudgetRefusesChunksThatWouldExceedIt(t *testing.T) {
	l := &ledger{scratch: 100}
	if err := l.take(60); err != nil {
		t.Fatal(err)
	}
	if err := l.take(60); err == nil {
		t.Fatal("a second 60-byte chunk must not fit a 100-byte budget")
	}
	l.give(60)
	if err := l.take(60); err != nil {
		t.Fatalf("after giving back, the chunk should fit: %v", err)
	}
}

func TestRunRequiresScratchBudget(t *testing.T) {
	home := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	cs, _, _ := Build(m)
	if err := Run(home, m, cs, feasibleVerdict(), Options{Env: []string{"JM_TEST_HELPER=1"}}); err == nil {
		t.Fatal("a run without a scratch budget must not start")
	}
}

func TestOutputsCountAgainstSharedScratch(t *testing.T) {
	l := &ledger{scratch: 100, shared: true}
	if err := l.addOutput(70); err != nil {
		t.Fatal(err)
	}
	if err := l.take(40); err == nil {
		t.Fatal("70 of outputs plus a 40 input copy must not fit a shared 100 budget")
	}
	if err := l.take(30); err != nil {
		t.Fatal(err)
	}
	if err := l.addOutput(1); err == nil {
		t.Fatal("an output that pushes outputs+inputs over the shared budget must be refused")
	}
	sep := &ledger{scratch: 100, outLimit: 50}
	if err := sep.addOutput(51); err == nil {
		t.Fatal("separate output budget not enforced")
	}
	if err := sep.take(100); err != nil {
		t.Fatalf("with a separate output_dir, outputs must not use scratch: %v", err)
	}
}

func TestChangedSourceCannotResume(t *testing.T) {
	home := t.TempDir()
	src := fixtureSource(t)
	m := fixtureManifest(t, src)
	cs, _, _ := Build(m)
	if err := Run(home, m, cs, feasibleVerdict(), helperOpts("JM_TEST_FAIL=1")); err == nil {
		t.Fatal("fixture should fail on the bad chunk")
	}
	// A new file shifts which files each chunk index covers.
	writeFile(t, filepath.Join(src, "a-new.dat"), 600<<10, 'n')
	cs2, _, _ := Build(m)
	err := Run(home, m, cs2, feasibleVerdict(), helperOpts())
	if err == nil || !strings.Contains(err.Error(), "source") {
		t.Fatalf("resume over a changed source must be refused, got %v", err)
	}
}

func TestJournalSurvivesTornLine(t *testing.T) {
	j := &journal{path: filepath.Join(t.TempDir(), "journal.jsonl")}
	if err := os.WriteFile(j.path, []byte(`{"index":0,"status":"do`), 0o600); err != nil { // crash mid-append
		t.Fatal(err)
	}
	if err := j.append(entry{Index: -1, Status: "reduce-done"}); err != nil {
		t.Fatal(err)
	}
	if !j.reduceDone() {
		t.Fatal("an entry appended after a torn line was lost")
	}
}

func TestLockIsTakenBeforeStateIsWritten(t *testing.T) {
	home := t.TempDir()
	m := fixtureManifest(t, fixtureSource(t))
	cs, _, _ := Build(m)
	root := filepath.Join(store.TasksDir(home), m.ID)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "run.lock"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(home, m, cs, feasibleVerdict(), helperOpts()); err == nil {
		t.Fatal("locked task ran")
	}
	if _, err := os.Stat(filepath.Join(root, "state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a run that never got the lock must not write state.json")
	}
}
