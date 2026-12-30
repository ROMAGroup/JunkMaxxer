package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"junkmaxxer/internal/share"
)

// TestOnceHelper is the check that the tests below run, in a process of its own: it notes that it
// ran, and fails if there is a file named "bad" beside it.
func TestOnceHelper(t *testing.T) {
	note := os.Getenv("ONCE_HELPER_NOTE")
	if note == "" {
		t.Skip("only run by the tests below")
	}
	f, err := os.OpenFile(note, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("ran\n")
	f.Close()
	if _, err := os.Stat("bad"); err == nil {
		t.Fatal("bad is there")
	}
}

func TestOnce(t *testing.T) {
	t.Setenv(share.EnvVar, "")
	home(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, note := t.TempDir(), filepath.Join(t.TempDir(), "note")
	was, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(was) }) // before the folder is removed
	t.Setenv("ONCE_HELPER_NOTE", note)
	save := func(name, text string) {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	save("a.txt", "1")
	ran := func() int { b, _ := os.ReadFile(note); return strings.Count(string(b), "ran") }
	do := func(flags ...string) (string, error) {
		return output(t, func() error {
			return cmdOnce(append(flags, "--", exe, "-test.run=^TestOnceHelper$"))
		})
	}
	step := func(what string, wantRuns, wantExit int, wantText string, flags ...string) {
		t.Helper()
		out, err := do(flags...)
		code := exitCode(0)
		if err != nil && !errors.As(err, &code) {
			t.Fatalf("%s: %v", what, err)
		}
		if ran() != wantRuns || int(code) != wantExit || !strings.Contains(out, wantText) {
			t.Fatalf("%s: ran %d time(s), want %d; exit %d, want %d; want %q in:\n%s", what, ran(), wantRuns, code, wantExit, wantText, out)
		}
	}
	step("the first time", 1, 0, "on record")
	step("again", 1, 0, "NOT RUN: this check passed")
	step("-fresh", 2, 0, "a fresh run was asked for", "-fresh")
	save("a.txt", "2")
	step("after an edit", 3, 0, "different since the last pass: files")
	step("a pass older than allowed", 4, 0, "too old", "-max-age", "0s")
	save("bad", "")
	step("a failure", 5, 1, "bad is there")
	step("a failure is run again", 6, 1, "bad is there")
	if err := os.Remove("bad"); err != nil {
		t.Fatal(err)
	}
	step("back to files that passed", 6, 0, "NOT RUN")

	out, err := do("-json")
	var got struct {
		Once struct {
			Ran    bool
			Result struct{ Exit int }
		}
	}
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Once.Ran {
		t.Errorf("-json: %v\n%s", err, out)
	}
	if out, err := output(t, func() error { return cmdOnce([]string{"-stats"}) }); err != nil || !strings.Contains(out, "9 checks asked for, 6 ran") {
		t.Errorf("-stats: %v\n%s", err, out)
	}
	if _, err := output(t, func() error { return cmdOnce([]string{"-clear"}) }); err != nil {
		t.Error(err)
	}
	step("after -clear", 7, 0, "no pass of this command is on record")
}

func TestOnceSaysWhatIsWrong(t *testing.T) {
	home(t)
	for _, args := range [][]string{{}, {"-max-age", "1000h", "--", "x"}, {"-max-age", "-1s", "--", "x"}, {"-ignore", "", "--", "x"}} {
		if _, err := output(t, func() error { return cmdOnce(args) }); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}
