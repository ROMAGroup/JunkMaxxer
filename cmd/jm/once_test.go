package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/once"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
)

// TestOnceHelper is the check that the tests below run, in a process of its own: it notes that it
// ran, and fails if there is a file named "bad" beside it.
func TestOnceHelper(t *testing.T) {
	if until := os.Getenv("ONCE_HELPER_CHILD"); until != "" { // the child that a check leaves behind
		for end := time.Now().Add(time.Minute); time.Now().Before(end) && !there(until) && there(filepath.Dir(until)); {
			time.Sleep(50 * time.Millisecond)
		}
		return
	}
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
	if text := os.Getenv("ONCE_HELPER_WRITES"); text != "" {
		if err := os.WriteFile("a.txt", []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if long, err := time.ParseDuration(os.Getenv("ONCE_HELPER_SLEEPS")); err == nil {
		time.Sleep(long)
	}
	if _, err := os.Stat(note + ".slow"); err == nil {
		time.Sleep(time.Minute)
	}
	if os.Getenv("ONCE_HELPER_LEAVES_A_CHILD") != "" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		c := exec.Command(exe, "-test.run=^TestOnceHelper$")
		c.Dir = os.TempDir() // not in a folder that the test removes
		c.Env = append(os.Environ(), "ONCE_HELPER_CHILD="+note+".end")
		c.Stdout = os.Stdout // which keeps the output open
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnce(t *testing.T) {
	t.Setenv(share.EnvVar, "")
	h := home(t)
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
	got := struct {
		Once   struct{ Ran bool }
		Result struct {
			ExitCode int `json:"exit_code"`
			Tail     []string
		}
	}{}
	got.Once.Ran = true
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Once.Ran || len(got.Result.Tail) == 0 {
		t.Errorf("-json: %v\n%s", err, out)
	}
	if out, err := output(t, func() error { return cmdOnce([]string{"-stats"}) }); err != nil || !strings.Contains(out, "9 checks asked for, 6 ran") {
		t.Errorf("-stats: %v\n%s", err, out)
	}
	if _, err := output(t, func() error { return cmdOnce([]string{"-clear"}) }); err != nil {
		t.Error(err)
	}
	step("after -clear", 7, 0, "no pass of this command is on record")

	// The file is saved while the check runs: a pass, but nobody knows of what.
	t.Setenv("ONCE_HELPER_WRITES", "3")
	step("a check that changes a file", 8, 0, "the project's files changed while it ran")
	step("and again, now that the file is as it leaves it", 9, 0, "on record")
	step("so that it is known", 9, 0, "NOT RUN")
	t.Setenv("ONCE_HELPER_WRITES", "")

	t.Setenv("ONCE_HELPER_SLEEPS", "1m")
	step("a check that is stopped", 10, 124, "", "-timeout", "8s")
	if out, _ := output(t, func() error { return cmdOnce([]string{"-stats"}) }); !strings.Contains(out, "10 ran") {
		t.Errorf("-stats: %s", out)
	}
	t.Setenv("ONCE_HELPER_SLEEPS", "")

	// It said "passed", and something of it still runs: nobody knows how that ends. The child is told
	// to end after the two steps, and when one of them fails: Windows does not delete a program that
	// runs, and Go deletes this one when the tests end.
	endChild := func() { os.WriteFile(note+".end", nil, 0o600) }
	t.Cleanup(func() { endChild(); time.Sleep(200 * time.Millisecond) })
	t.Setenv("ONCE_HELPER_LEAVES_A_CHILD", "1")
	step("a check that leaves a child", 11, 0, "")
	step("is not known", 12, 0, "")
	t.Setenv("ONCE_HELPER_LEAVES_A_CHILD", "")
	endChild()

	// Stopped for the time it took, which says nothing about the files: no failure to remember.
	save("a.txt", "4")
	if err := os.WriteFile(note+".slow", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	step("a check that is stopped once", 13, 124, "", "-timeout", "8s")
	if err := os.Remove(note + ".slow"); err != nil {
		t.Fatal(err)
	}
	step("and passes the next time", 14, 0, "passed, and on record")

	// Trouble with the records is no reason not to run the check.
	if err := os.WriteFile(filepath.Join(h, "key"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	step("with a damaged key", 15, 0, "its result is not kept")
}

func TestOnceSaysWhatIsWrong(t *testing.T) {
	home(t)
	for _, args := range [][]string{{}, {"-max-age", "1000h", "--", "x"}, {"-max-age", "-1s", "--", "x"}, {"-ignore", "", "--", "x"}} {
		if _, err := output(t, func() error { return cmdOnce(args) }); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

// -timeout is a limit for the whole command, also while it waits for somebody else's run.
func TestOnceDoesNotWaitLongerThanItsTimeout(t *testing.T) {
	h := home(t)
	dir := t.TempDir()
	was, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(was) })
	key, err := store.Key(h)
	if err != nil {
		t.Fatal(err)
	}
	book, argv := once.Open(h), []string{"go", "version"}
	print, err := once.Take(once.Look{Dir: ".", Argv: argv, Env: os.Environ(), Notes: book.Dir(), Secret: key})
	if err != nil {
		t.Fatal(err)
	}
	other, err := book.Begin(context.Background(), once.Ask{Print: print, MaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Finish(once.Result{}, nil)
	_, err = output(t, func() error { return cmdOnce(append([]string{"-timeout", "1s", "--"}, argv...)) })
	if code := exitCode(0); !errors.As(err, &code) || code != 124 {
		t.Errorf("ended with %v, want 124", err)
	}
}
