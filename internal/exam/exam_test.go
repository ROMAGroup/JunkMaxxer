package exam

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exam.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDefaultsAndIDMustMatchFolder(t *testing.T) {
	root := t.TempDir()
	good := filepath.Join(root, "fizz")
	write(t, good, `{"id":"fizz","protected":["*_test.go"],"command":["go","test"]}`)
	e, err := Load(good)
	if err != nil || e.TimeoutSec != 120 || e.MaxGrades != 10 || e.LeakMinLen != 12 {
		t.Fatalf("%+v %v", e, err)
	}
	// An id that differs from its folder would be graded against exams/<id>: another exam.
	bad := filepath.Join(root, "foo")
	write(t, bad, `{"id":"bar","protected":["*_test.go"],"command":["go","test"]}`)
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "folder") {
		t.Fatalf("mismatched id accepted: %v", err)
	}
}

func TestLoadRejectsIncompleteExams(t *testing.T) {
	for name, body := range map[string]string{
		"nocmd":     `{"id":"nocmd","protected":["a"]}`,
		"noprotect": `{"id":"noprotect","command":["x"]}`,
		"badre":     `{"id":"badre","protected":["a"],"command":["x"],"forbid":["("]}`,
		"negative":  `{"id":"negative","protected":["a"],"command":["x"],"timeout_sec":-1}`,
	} {
		dir := filepath.Join(t.TempDir(), name)
		write(t, dir, body)
		if _, err := Load(dir); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
