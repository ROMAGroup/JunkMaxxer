package work

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mkArea(t *testing.T, root, name string, last time.Time, bytes int, disposable bool) {
	t.Helper()
	if _, err := New(root, name, "tester", "", disposable, last); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, name)
	if err := os.WriteFile(filepath.Join(dir, "data.bin"), make([]byte, bytes), 0o600); err != nil {
		t.Fatal(err)
	}
	// Last use is the newest change inside the area, so the data file carries the simulated age.
	if err := os.Chtimes(filepath.Join(dir, "data.bin"), last, last); err != nil {
		t.Fatal(err)
	}
	m, err := readMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.LastUsed = last
	if err := writeMeta(dir, m); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestAreasAreProtectedUnlessMarkedDisposable(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-72 * time.Hour)
	mkArea(t, root, "results", old, 1000, false)

	p, err := Build(Options{Root: root, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 0 {
		t.Fatalf("an area not marked disposable must never be a candidate, got %+v", p.Items)
	}
	if _, err := Apply(Options{Root: root, Now: time.Now()}, ""); err == nil {
		t.Error("apply without a token must refuse")
	}
	if _, err := Apply(Options{Root: root, Now: time.Now()}, p.Token); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(root, "results")) {
		t.Fatal("a default area was removed")
	}
}

func TestDisposableOldAreaRemovedOnlyWithMatchingToken(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	mkArea(t, root, "old", now.Add(-48*time.Hour), 1000, true)
	mkArea(t, root, "fresh", now.Add(-time.Hour), 1000, true)

	o := Options{Root: root, OlderThan: 24 * time.Hour, Now: now}
	p, err := Build(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || p.Items[0].Name != "old" {
		t.Fatalf("plan should list only the old disposable area, got %+v", p.Items)
	}
	if _, err := Apply(o, "wrong-token"); err == nil {
		t.Fatal("a wrong token must refuse")
	}
	if !exists(filepath.Join(root, "old")) {
		t.Fatal("a refused apply must remove nothing")
	}
	if _, err := Apply(o, p.Token); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(root, "old")) {
		t.Error("the reviewed area should be removed")
	}
	if !exists(filepath.Join(root, "fresh")) {
		t.Error("a recently used area must survive")
	}
}

func TestPlanChangedSinceReviewIsRefused(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	mkArea(t, root, "one", now.Add(-48*time.Hour), 100, true)
	o := Options{Root: root, Now: now}
	p, _ := Build(o)

	mkArea(t, root, "two", now.Add(-48*time.Hour), 100, true)
	if _, err := Apply(o, p.Token); err == nil {
		t.Fatal("a plan that gained an item since review must be refused")
	}
	if !exists(filepath.Join(root, "one")) || !exists(filepath.Join(root, "two")) {
		t.Error("nothing may be removed when the plan has changed")
	}
}

func TestProtectedLocationSurvivesEvenIfDisposable(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	mkArea(t, root, "keep-me", now.Add(-48*time.Hour), 100, true)
	o := Options{Root: root, Now: now, Protect: []string{filepath.Join(root, "keep-me")}}
	p, _ := Build(o)
	if len(p.Items) != 0 || len(p.Protected) != 1 {
		t.Fatalf("a protected disposable area must be skipped and reported, got items %+v protected %v", p.Items, p.Protected)
	}
}

func TestStrangerDirectoryIsNeverListed(t *testing.T) {
	root := t.TempDir()
	stranger := filepath.Join(root, "not-mine")
	if err := os.MkdirAll(stranger, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stranger, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ := Build(Options{Root: root, Now: time.Now()})
	if len(p.Items) != 0 {
		t.Fatalf("a directory without JunkMaxxer metadata must never be listed: %+v", p.Items)
	}
	if _, err := Apply(Options{Root: root, Now: time.Now()}, "x"); err == nil {
		t.Fatal("a plan with no items still needs its real token")
	}
	if !exists(filepath.Join(stranger, "keep.txt")) {
		t.Fatal("a stranger's file was removed")
	}
}

func TestScratchOfRunningTaskIsKept(t *testing.T) {
	tasks := t.TempDir()
	for _, d := range []string{"running", "idle"} {
		if err := os.MkdirAll(filepath.Join(tasks, d, "scratch"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tasks, d, "scratch", "chunk.bin"), make([]byte, 100), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tasks, "running", "run.lock"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := Options{Root: t.TempDir(), Tasks: tasks, Scratch: true, Now: time.Now()}
	p, err := Build(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || p.Items[0].Name != "idle" {
		t.Fatalf("only the idle task's scratch should be listed, got %+v", p.Items)
	}
	if _, err := Apply(o, p.Token); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(tasks, "running", "scratch")) {
		t.Error("a task with a run lock must keep its scratch")
	}
	if exists(filepath.Join(tasks, "idle", "scratch")) {
		t.Error("the idle task's scratch should be removed")
	}
}

func TestNewRefusesExistingAndBadNames(t *testing.T) {
	root := t.TempDir()
	if _, err := New(root, "exp1", "a", "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := New(root, "exp1", "a", "", false, time.Now()); err == nil {
		t.Error("reusing an area name must fail")
	}
	for _, bad := range []string{"../x", "a/b", ""} {
		if _, err := New(root, bad, "a", "", false, time.Now()); err == nil {
			t.Errorf("New accepted bad name %q", bad)
		}
	}
}

func TestRemoveInsideRefusesEscapes(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := removeInside(root, outside); err == nil {
		t.Fatal("removeInside must refuse paths outside the root")
	}
	if err := removeInside(root, root); err == nil {
		t.Fatal("removeInside must refuse the root itself")
	}
}

func TestOlderThanUsesNewestChangeNotCreation(t *testing.T) {
	root := t.TempDir()
	created := time.Now().Add(-72 * time.Hour)
	dir, err := New(root, "busy", "", "", true, created)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fresh.txt"), []byte("x"), 0o600); err != nil { // used just now
		t.Fatal(err)
	}
	p, err := Build(Options{Root: root, OlderThan: 24 * time.Hour, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 0 {
		t.Fatalf("an area changed moments ago was selected by -older-than 24h: %+v", p.Items)
	}
}

func TestAreaContainingHomeIsNeverRemovable(t *testing.T) {
	root := t.TempDir() // JM_WORK pointed at a parent of the home
	dir, err := New(root, "parent", "", "", true, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	p, err := Build(Options{Root: root, Now: time.Now(), Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 0 || len(p.Protected) != 1 {
		t.Fatalf("an area holding the home must be skipped as protected: %+v", p)
	}
	if err := CheckRoot(home, filepath.Join(home, "exams"), nil); err == nil {
		t.Fatal("a work root inside the home (outside home/work) must be refused")
	}
	if err := CheckRoot(home, filepath.Join(home, "work"), nil); err != nil {
		t.Fatalf("home/work is the default root and must be allowed: %v", err)
	}
}
