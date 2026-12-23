package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/gate"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/report"
	"junkmaxxer/internal/work"
)

// The test binary doubles as a build tool's stop command: started under that tool's name, it
// leaves a mark in the folder it runs in and exits.
func TestMain(m *testing.M) {
	if strings.HasPrefix(filepath.Base(os.Args[0]), "gradle") {
		os.WriteFile("stopped.txt", []byte(strings.Join(os.Args[1:], " ")), 0o600)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// output runs f and returns what it printed.
func output(t *testing.T, f func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	text := make(chan string)
	go func() { b, _ := io.ReadAll(r); text <- string(b) }()
	err = f()
	os.Stdout = old
	w.Close()
	return <-text, err
}

func home(t *testing.T, protect ...string) string {
	t.Helper()
	h := filepath.Join(t.TempDir(), "home")
	t.Setenv("JM_HOME", h)
	if _, err := policy.Save(h, policy.Policy{RAMBudgetMB: 4096, ScratchBudgetGB: 10, Protect: protect}); err != nil {
		t.Fatal(err)
	}
	return h
}

func there(p string) bool { _, err := os.Lstat(p); return err == nil }

var confirmRe = regexp.MustCompile(`-confirm (\w+)`)

func TestCacheStopRunsOnlyTheReviewedAction(t *testing.T) {
	home(t)
	bin := t.TempDir()
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	name := "gradle"
	if ext := filepath.Ext(os.Args[0]); strings.EqualFold(ext, ".exe") {
		name += ext
	}
	if err := os.WriteFile(filepath.Join(bin, name), self, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	reviewed, other := t.TempDir(), t.TempDir()
	stopped := func(dir string) bool { return there(filepath.Join(dir, "stopped.txt")) }

	text, err := output(t, func() error { return cmdCache([]string{"stop", "-dir", reviewed, "gradle-daemon"}) })
	m := confirmRe.FindStringSubmatch(text)
	if err != nil || m == nil || stopped(reviewed) {
		t.Fatalf("a dry run must only print the token: %v, stopped %v\n%s", err, stopped(reviewed), text)
	}
	for why, args := range map[string][]string{
		"a made-up token":           {"-dir", reviewed, "-confirm", "yes", "gradle-daemon"},
		"a token for another place": {"-dir", other, "-confirm", m[1], "gradle-daemon"},
	} {
		if _, err := output(t, func() error { return cmdCache(append([]string{"stop"}, args...)) }); err == nil || stopped(reviewed) || stopped(other) {
			t.Errorf("%s was accepted: %v", why, err)
		}
	}
	if _, err := output(t, func() error { return cmdCache([]string{"stop", "-dir", reviewed, "-confirm", m[1], "gradle-daemon"}) }); err != nil || !stopped(reviewed) {
		t.Fatalf("control: the reviewed action with its token must run: %v", err)
	}
	if _, err := output(t, func() error { return cmdCache([]string{"stop", "os-file-cache"}) }); err == nil {
		t.Error("the OS file cache has no stop")
	}
}

func TestCleanRemovesOnlyWithTheToken(t *testing.T) {
	root := t.TempDir()
	home(t, filepath.Join(root, "keep"))
	t.Setenv("JM_WORK", root)
	for _, name := range []string{"old", "keep"} {
		if _, err := work.New(root, name, "", "", true, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(root, "old")
	text, err := output(t, func() error { return cmdClean(nil) })
	m := confirmRe.FindStringSubmatch(text)
	if err != nil || m == nil || !there(old) {
		t.Fatalf("%v\n%s", err, text)
	}
	if _, err := output(t, func() error { return cmdClean([]string{"-confirm", "yes"}) }); err == nil || !there(old) {
		t.Fatalf("a made-up token was accepted: %v", err)
	}
	if _, err := output(t, func() error { return cmdClean([]string{"-confirm", m[1]}) }); err != nil || there(old) || !there(filepath.Join(root, "keep")) {
		t.Fatalf("%v, old there %v, keep there %v", err, there(old), there(filepath.Join(root, "keep")))
	}
}

func TestProtectedPlacesAreNotWrittenTo(t *testing.T) {
	keep := t.TempDir()
	h := home(t, keep)
	page := filepath.Join(keep, "page.html")
	write := func(out string) error {
		_, err := output(t, func() error { return cmdReport([]string{"-html", "-out", out}) })
		return err
	}
	before, _ := os.ReadFile(policy.Path(h))
	if err := write(policy.Path(h)); err == nil {
		t.Error("a report replaced policy.json")
	}
	if after, _ := os.ReadFile(policy.Path(h)); string(after) != string(before) {
		t.Fatal("policy.json was changed")
	}
	if err := write(page); err == nil || there(page) {
		t.Errorf("a report was written to a protected folder: %v", err)
	}
	if err := write(filepath.Join(report.Dir(h), "mine.html")); err != nil {
		t.Errorf("control: the report's own folder: %v", err)
	}
	t.Setenv("JM_WORK", keep)
	area := func() error {
		_, err := output(t, func() error { return cmdWork([]string{"new", "area"}) })
		return err
	}
	if err := area(); err == nil || there(filepath.Join(keep, "area")) {
		t.Errorf("an area was created in a protected folder: %v", err)
	}

	// With a policy that cannot be read, which places are protected is unknown.
	if err := os.WriteFile(policy.Path(h), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := write(page); err == nil || there(page) {
		t.Errorf("with a damaged policy a report was written to the protected folder: %v", err)
	}
	if err := area(); err == nil || there(filepath.Join(keep, "area")) {
		t.Errorf("with a damaged policy an area was created in the protected folder: %v", err)
	}
}

// A receipt is a yes to one repository. Shown for another, it must not read as a yes to that one.
func TestAReceiptIsForTheRepositoryItNames(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	h := home(t)
	easy, real := t.TempDir(), t.TempDir()
	for rel, body := range map[string]string{
		"go.mod":    "module easy\n\ngo 1.22\n",
		"a_test.go": "package easy\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(easy, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	noLean := func(string) (string, error) { return "", exec.ErrNotFound }
	rec, receipt, err := gate.Run(context.Background(), gate.Options{Home: h, Root: easy, LookPath: noLean})
	if err != nil {
		t.Fatal(err)
	}
	verify := func(args ...string) (string, error) {
		return output(t, func() error { return cmdCheck(append([]string{"verify"}, args...)) })
	}
	if text, _ := verify(receipt); !strings.Contains(text, "genuine") || !strings.Contains(text, rec.Root) {
		t.Errorf("the repository is not named: %s", text)
	}
	if text, _ := verify("-dir", easy, receipt); !strings.Contains(text, "genuine") {
		t.Errorf("control: %s", text)
	}
	if text, err := verify("-dir", real, receipt); err == nil || strings.Contains(text, "genuine") || !strings.Contains(err.Error(), "not for") {
		t.Errorf("a receipt for another repository was accepted: %v\n%s", err, text)
	}
	// After the receipt, -dir is no longer an option. It must not be dropped without a word.
	if text, err := verify(receipt, "-dir", real); err == nil || strings.Contains(text, "genuine") {
		t.Errorf("the repository asked about was ignored: %v\n%s", err, text)
	}
}
