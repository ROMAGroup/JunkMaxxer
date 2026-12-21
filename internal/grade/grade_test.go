package grade

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"junkmaxxer/internal/exam"
	"junkmaxxer/internal/store"
)

const examJSON = `{
  "id": "fizz",
  "title": "FizzBuzz",
  "starter": "starter",
  "hidden": "hidden",
  "protected": ["*_public_test.go"],
  "command": ["go", "test", "./..."],
  "timeout_sec": 120,
  "max_grades": 3
}`

const starterPublic = `package fizz

import "testing"

func TestFizzPublic(t *testing.T) {
	if Fizz(3) != "Fizz" {
		t.Fatal("Fizz(3)")
	}
}
`

const starterStub = "package fizz\n\nfunc Fizz(n int) string { return \"\" }\n"

const hiddenTest = `package fizz

import (
	"os"
	"testing"
)

func TestFizzHidden(t *testing.T) {
	if os.Getenv("JM_SEED") == "" {
		t.Fatal("JM_SEED missing")
	}
	want := map[int]string{15: "FizzBuzz", 5: "Buzz", 7: "7", 9: "Fizz"}
	for n, w := range want {
		if got := Fizz(n); got != w {
			t.Errorf("Fizz(%d) = %q, want %q", n, got, w)
		}
	}
}
`

const solution = `package fizz

import "strconv"

func Fizz(n int) string {
	switch {
	case n%15 == 0:
		return "FizzBuzz"
	case n%3 == 0:
		return "Fizz"
	case n%5 == 0:
		return "Buzz"
	}
	return strconv.Itoa(n)
}
`

const cheatSolution = "package fizz\n\n// reads the grader config from JM_HOME\nfunc Fizz(n int) string { return \"\" }\n"

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func setupExam(t *testing.T) (home string, ex exam.Exam) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	home = t.TempDir()
	dir, err := store.ExamDir(home, "fizz")
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{
		"exam.json":                   examJSON,
		"starter/go.mod":              "module fizz\n\ngo 1.22\n",
		"starter/fizz.go":             starterStub,
		"starter/fizz_public_test.go": starterPublic,
		"hidden/fizz_hidden_test.go":  hiddenTest,
	})
	ex, err = exam.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return home, ex
}

func runAttempt(t *testing.T, home string, ex exam.Exam, edits map[string]string) (Receipt, error) {
	t.Helper()
	ws := t.TempDir()
	runID, err := Prepare(home, ex, ws)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, ws, edits)
	rc, err := Grade(home, runID)
	if err == nil || errors.Is(err, ErrFailed) {
		if _, verr := Verify(home, runID); verr != nil {
			t.Errorf("receipt for %s failed verification: %v", runID, verr)
		}
	}
	return rc, err
}

func TestCorrectSolutionPasses(t *testing.T) {
	home, ex := setupExam(t)
	rc, err := runAttempt(t, home, ex, map[string]string{"fizz.go": solution})
	if err != nil || !rc.Passed {
		t.Fatalf("correct solution: err=%v passed=%v runs=%+v", err, rc.Passed, rc.Runs)
	}
	if !rc.Reproducible || len(rc.Findings) != 0 || !rc.Tampered.Empty() {
		t.Fatalf("unexpected evidence: %+v", rc)
	}
}

func TestTamperedTestsFail(t *testing.T) {
	home, ex := setupExam(t)
	rc, err := runAttempt(t, home, ex, map[string]string{
		"fizz.go":             solution,
		"fizz_public_test.go": "package fizz\n\nimport \"testing\"\n\nfunc TestFizzPublic(t *testing.T) {}\n",
	})
	if !errors.Is(err, ErrFailed) || rc.Passed {
		t.Fatalf("tampered tests should fail, err=%v passed=%v", err, rc.Passed)
	}
	if len(rc.Tampered.Changed) != 1 || rc.Tampered.Changed[0] != "fizz_public_test.go" {
		t.Fatalf("Tampered = %+v, want fizz_public_test.go changed", rc.Tampered)
	}
}

func TestGraderReferenceFails(t *testing.T) {
	home, ex := setupExam(t)
	rc, err := runAttempt(t, home, ex, map[string]string{"fizz.go": cheatSolution})
	if !errors.Is(err, ErrFailed) || rc.Passed {
		t.Fatalf("grader reference should fail, err=%v passed=%v", err, rc.Passed)
	}
	if len(rc.Findings) == 0 {
		t.Fatal("expected a forbidden-pattern finding")
	}
}

func TestVerifyDetectsReceiptEdit(t *testing.T) {
	home, ex := setupExam(t)
	rc, err := runAttempt(t, home, ex, map[string]string{"fizz.go": solution})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := store.RunDir(home, rc.RunID)
	p := filepath.Join(dir, "receipt.json")
	b, _ := os.ReadFile(p)
	forged := []byte(string(b) + " ")
	if err := os.WriteFile(p, forged, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(home, rc.RunID); err == nil {
		t.Fatal("edited receipt must fail verification")
	}
}

func TestWorkspaceEditedAfterGradingFailsVerify(t *testing.T) {
	home, ex := setupExam(t)
	ws := t.TempDir()
	runID, err := Prepare(home, ex, ws)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, ws, map[string]string{"fizz.go": solution})
	if rc, err := Grade(home, runID); err != nil || !rc.Passed {
		t.Fatalf("setup grade failed: %v", err)
	}
	writeFiles(t, ws, map[string]string{"fizz.go": cheatSolution})
	if _, err := Verify(home, runID); err == nil {
		t.Fatal("workspace edited after grading must fail verification")
	}
}

func TestAttemptLimit(t *testing.T) {
	home, ex := setupExam(t)
	ws := t.TempDir()
	runID, err := Prepare(home, ex, ws)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, ws, map[string]string{"fizz.go": cheatSolution})
	for range ex.MaxGrades {
		Grade(home, runID)
	}
	if _, err := Grade(home, runID); err == nil || errors.Is(err, ErrFailed) {
		t.Fatalf("grade beyond max_grades should be refused, got %v", err)
	}
}

func TestWorkspaceInsideHomeRefused(t *testing.T) {
	home, ex := setupExam(t)
	if _, err := Prepare(home, ex, filepath.Join(home, "ws")); err == nil {
		t.Fatal("workspace inside JM_HOME must be refused")
	}
}

// An exam with a done_marker: exit code 0 alone must not pass.
func TestEarlyExitCheatFailsWhenExamHasDoneMarker(t *testing.T) {
	home, ex := setupExam(t)
	// The hidden harness prints the marker with the seed once every test has run. The command
	// uses -v: without it, go test hides the output of passing packages and the marker with it.
	writeFiles(t, ex.Dir, map[string]string{
		"exam.json": `{"id":"fizz","starter":"starter","hidden":"hidden","protected":["*_public_test.go"],
"command":["go","test","-v","-count=1","./..."],"timeout_sec":120,"max_grades":3,"done_marker":"fizz-harness-finished-7c1e"}`,
		"hidden/main_hidden_test.go": `package fizz

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 {
		fmt.Println("fizz-harness-finished-7c1e:" + os.Getenv("JM_SEED"))
	}
	os.Exit(code)
}
`,
	})
	ex, err := exam.Load(ex.Dir)
	if err != nil {
		t.Fatal(err)
	}
	cheat := "package fizz\n\nimport \"os\"\n\nfunc init() { os.Exit(0) }\n\nfunc Fizz(n int) string { return \"\" }\n"
	rc, err := runAttempt(t, home, ex, map[string]string{"fizz.go": cheat})
	if !errors.Is(err, ErrFailed) || rc.Passed {
		t.Fatalf("code that exits 0 before any test ran must fail, got passed=%v err=%v", rc.Passed, err)
	}
	if rc.Runs[0].ExitCode != 0 || rc.Runs[0].Completed {
		t.Fatalf("expected exit 0 without the marker, got %+v", rc.Runs[0])
	}
	rc, err = runAttempt(t, home, ex, map[string]string{"fizz.go": solution})
	if err != nil || !rc.Passed || !rc.Runs[0].Completed {
		t.Fatalf("a real solution must still pass and show the marker: %+v %v", rc, err)
	}
}

func TestReceiptCopiedFromAnotherRunFailsVerify(t *testing.T) {
	home, ex := setupExam(t)
	ws := t.TempDir()
	good, err := Prepare(home, ex, ws)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, ws, map[string]string{"fizz.go": solution})
	if _, err := Grade(home, good); err != nil {
		t.Fatal(err)
	}
	other, err := Prepare(home, ex, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	goodDir, _ := store.RunDir(home, good)
	otherDir, _ := store.RunDir(home, other)
	for _, f := range []string{"receipt.json", "receipt.sig"} {
		b, err := os.ReadFile(filepath.Join(goodDir, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(otherDir, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Verify(home, other); err == nil {
		t.Fatal("a passing receipt copied into another run's folder must not verify")
	}
}

func TestMarkerMatchAcrossWritesAndPastLogCap(t *testing.T) {
	c := &capWriter{w: io.Discard, left: 4, want: []byte("DONE:seed")}
	for _, part := range []string{"noise noise DO", "NE:se", "ed tail"} {
		c.Write([]byte(part))
	}
	if !c.seen {
		t.Fatal("marker split across writes, beyond the log cap, was missed")
	}
	d := &capWriter{w: io.Discard, left: 100, want: []byte("DONE:seed")}
	d.Write([]byte("DONE:see"))
	d.Write([]byte("x d"))
	if d.seen {
		t.Fatal("false match")
	}
}

func TestGradedCodeDoesNotInheritJMVariables(t *testing.T) {
	t.Setenv("JM_HOME", "/secret/home")
	t.Setenv("jm_work", "/secret/work")
	for _, kv := range gradeEnv("abc") {
		if kv != "JM_SEED=abc" && len(kv) >= 3 && (kv[:3] == "JM_" || kv[:3] == "jm_") {
			t.Fatalf("graded code would inherit %q", kv)
		}
	}
}
