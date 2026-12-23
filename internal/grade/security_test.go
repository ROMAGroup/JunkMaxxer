package grade

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"junkmaxxer/internal/exam"
	"junkmaxxer/internal/store"
)

// quickExam is the fixture with a command that needs no compiling, for tests about the bookkeeping.
func quickExam(t *testing.T, protected string) (home string, ex exam.Exam) {
	t.Helper()
	home, ex = setupExam(t)
	writeFiles(t, ex.Dir, map[string]string{"exam.json": `{"id":"fizz","starter":"starter","hidden":"hidden","protected":["` + protected + `"],"command":["go","version"]}`})
	ex, err := exam.Load(ex.Dir)
	if err != nil {
		t.Fatal(err)
	}
	return home, ex
}

// Two runs with the very same workspace: a receipt still belongs to the one it was made for.
func TestAReceiptBelongsToItsRunEvenWhenTheWorkMatches(t *testing.T) {
	home, ex := quickExam(t, "*_public_test.go")
	graded, err := Prepare(home, ex, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Grade(home, graded); err != nil {
		t.Fatal(err)
	}
	never, err := Prepare(home, ex, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	from, _ := store.RunDir(home, graded)
	to, _ := store.RunDir(home, never)
	for _, f := range []string{"receipt.json", "receipt.sig"} {
		b, err := os.ReadFile(filepath.Join(from, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Verify(home, never); err == nil {
		t.Fatal("a run that was never graded has a valid receipt")
	}
}

func TestPrepareRefusesWhatItCannotSeal(t *testing.T) {
	home, ex := quickExam(t, "*_public_test.go")
	used := t.TempDir()
	mine := filepath.Join(used, "fizz.go")
	os.WriteFile(mine, []byte("someone's work"), 0o644)
	if _, err := Prepare(home, ex, used); err == nil {
		t.Error("a workspace with files in it was accepted")
	}
	if b, _ := os.ReadFile(mine); string(b) != "someone's work" {
		t.Error("a file that was there was overwritten")
	}
	home, ex = quickExam(t, "*_no_such_test.go")
	if _, err := Prepare(home, ex, t.TempDir()); err == nil {
		t.Error("an exam whose protected globs match nothing protects nothing, and must be refused")
	}
}

// A link in the workspace is not followed into the grading copy: it could lead to the hidden tests.
func TestALinkInTheWorkspaceIsNotFollowed(t *testing.T) {
	home, ex := quickExam(t, "*_public_test.go")
	ws := t.TempDir()
	id, err := Prepare(home, ex, ws)
	if err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(ws, "fizz_public_test.go")
	if err := os.Remove(public); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ex.Dir, "starter", "fizz_public_test.go"), public); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	// Same content, but reached through a link: the sealed file itself is gone.
	rc, err := Grade(home, id)
	if !errors.Is(err, ErrFailed) || !slices.Contains(rc.Tampered.Removed, "fizz_public_test.go") {
		t.Fatalf("%+v, %v", rc.Tampered, err)
	}
}
