package judge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/store"
)

// With a policy that cannot be read, which folders are protected is unknown: nothing is judged,
// and the request waits until the operator has put it right.
func TestNothingIsJudgedWithAnUnreadablePolicy(t *testing.T) {
	j := newJudge(t)
	variant, run := labTarget(t, j, "prog")
	ran := false
	j.LabRun = func(a []string, d string, e []string, to time.Duration) (lab.Sample, error) {
		ran = true
		return run(a, d, e, to)
	}
	id, err := Submit(j.Spool, Request{Kind: KindLabTry, Target: "prog", Label: "x", Dir: variant})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(j.Home, "policy.json")
	if err := os.WriteFile(p, []byte(`{"protect": ["`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(j.Home, filepath.Join(t.TempDir(), "spool")); err == nil {
		t.Error("a spool was placed without knowing what is protected")
	}
	if _, err := j.protect(); err == nil {
		t.Error("an unreadable policy read as nothing protected")
	}
	if _, handled, err := j.ProcessOne(context.Background()); err == nil || handled || ran {
		t.Fatalf("handled %v, ran %v, %v", handled, ran, err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if res, handled := one(t, j); !handled || res.ID != id || res.Error != "" {
		t.Fatalf("after the policy is fixed the request is judged: %+v", res)
	}
}

// Settings that cannot be read stop the judgment, and the refusal does not say where the home is.
func TestUnreadableSandboxSettingsRunNothingAndLeakNoPath(t *testing.T) {
	j := newJudge(t)
	variant, run := labTarget(t, j, "prog")
	ran := false
	j.LabRun = func(a []string, d string, e []string, to time.Duration) (lab.Sample, error) {
		ran = true
		return run(a, d, e, to)
	}
	if err := os.WriteFile(sandbox.Path(j.Home), []byte(`{"mode":"contained"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Submit(j.Spool, Request{Kind: KindLabTry, Target: "prog", Label: "x", Dir: variant}); err != nil {
		t.Fatal(err)
	}
	res, handled := one(t, j)
	if !handled || ran || res.LabTry != nil || !strings.Contains(res.Error, "nothing was run") {
		t.Fatalf("ran %v, %+v", ran, res)
	}
	if strings.Contains(res.Error, "the-judges-home") || !strings.Contains(res.Error, "JM_HOME") {
		t.Fatalf("the refusal gives away where the home is: %s", res.Error)
	}
}

// A judge that trips over a request answers it with a signed refusal and lives on.
func TestACrashWhileJudgingIsARefusalNotAVerdict(t *testing.T) {
	j := newJudge(t)
	variant, _ := labTarget(t, j, "prog")
	j.LabRun = func([]string, string, []string, time.Duration) (lab.Sample, error) { panic("boom") }
	if _, err := Submit(j.Spool, Request{ID: "crash", Kind: KindLabTry, Target: "prog", Label: "x", Dir: variant}); err != nil {
		t.Fatal(err)
	}
	res, handled := one(t, j)
	if !handled || res.Verdict != "" || res.LabTry != nil || !strings.Contains(res.Error, "failed while judging") {
		t.Fatalf("%+v", res)
	}
	if _, err := Verify(j.Home, ResultPath(j.Spool, "crash")); err != nil {
		t.Fatal(err)
	}
}

// A path is resolved once, and the resolved folder is what is judged: the link can be pointed
// elsewhere afterwards without changing what the verdict is about.
func TestALinkedFolderIsJudgedByItsRealName(t *testing.T) {
	j := newJudge(t)
	variant, run := labTarget(t, j, "prog")
	real, err := filepath.EvalSymlinks(variant)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(variant, link); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	var dirs []string
	j.LabRun = func(a []string, d string, e []string, to time.Duration) (lab.Sample, error) {
		dirs = append(dirs, d)
		return run(a, d, e, to)
	}
	if _, err := Submit(j.Spool, Request{Kind: KindLabTry, Target: "prog", Label: "x", Dir: link}); err != nil {
		t.Fatal(err)
	}
	res, _ := one(t, j)
	if res.LabTry == nil || res.LabTry.Variant.Dir != real {
		t.Fatalf("%+v", res)
	}
	for _, d := range dirs {
		if d == link {
			t.Fatal("a command ran through the link")
		}
	}
}

func TestHiddenNULsAreRefused(t *testing.T) {
	j := newJudge(t)
	dir := t.TempDir()
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for name, c := range map[string]struct{ body, want string }{
		"in the folder":          {`{"id":"n","kind":"check","dir":` + q(dir+"\x00/x") + `}`, "not a path"},
		"a folder without end":   {`{"id":"n","kind":"check","dir":` + q(dir+strings.Repeat("/x", 2100)) + `}`, "not a path"},
		"in a setting":           {`{"id":"n","kind":"lab-try","target":"t","label":"a","env":[` + q("A=1\x00JM_HOME=/x") + `]}`, "not KEY=VALUE"},
		"a space in a name":      {`{"id":"n","kind":"lab-try","target":"t","label":"a","env":["A B=1"]}`, "not KEY=VALUE"},
		"a setting with no name": {`{"id":"n","kind":"lab-try","target":"t","label":"a","env":["=1"]}`, "not KEY=VALUE"},
	} {
		t.Run(name, func(t *testing.T) {
			drop(t, j, "n.json", c.body)
			res, handled := one(t, j)
			if !handled || !strings.Contains(res.Error, c.want) {
				t.Fatalf("want a refusal with %q, got %+v", c.want, res)
			}
			os.Remove(ResultPath(j.Spool, "n"))
		})
	}
}

func TestAClientChecksWhatItIsHanded(t *testing.T) {
	j := newJudge(t)
	if _, err := Wait(j.Spool, "../../etc/x", 0); err == nil || !strings.Contains(err.Error(), "invalid request id") {
		t.Errorf("an id that is a path: %v", err)
	}
	b, _ := json.Marshal(Result{ID: "someone-elses", Verdict: "PASS"})
	os.WriteFile(ResultPath(j.Spool, "mine"), b, 0o644)
	if _, err := Wait(j.Spool, "mine", time.Second); err == nil || !strings.Contains(err.Error(), "someone-elses") {
		t.Errorf("another request's result was taken for mine: %v", err)
	}
	huge, err := os.Create(ResultPath(j.Spool, "huge"))
	if err != nil {
		t.Fatal(err)
	}
	if err := huge.Truncate(maxResultBytes + 1); err != nil { // no data is written
		t.Fatal(err)
	}
	huge.Close()
	if _, err := Wait(j.Spool, "huge", time.Second); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("a result without end: %v", err)
	}
}

// The same key signs seals, receipts and lab records. A signature made for one of those must not
// pass as the judge's on a result.
func TestASignatureForAnotherRecordIsNotAResultSignature(t *testing.T) {
	j := newJudge(t)
	key, err := store.Key(j.Home)
	if err != nil {
		t.Fatal(err)
	}
	r := Result{ID: "x", Error: "refused"}
	b, _ := json.Marshal(r)
	m := hmac.New(sha256.New, key)
	m.Write(b) // how receipts and lab records are signed: the bare JSON
	r.MAC = hex.EncodeToString(m.Sum(nil))
	b, _ = json.Marshal(r)
	p := filepath.Join(t.TempDir(), "result.json")
	os.WriteFile(p, b, 0o600)
	if _, err := Verify(j.Home, p); err == nil {
		t.Fatal("a signature without the judge's own mark was accepted")
	}
	if _, err := Verify(j.Home, filepath.Join(t.TempDir(), "missing.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing result: %v", err)
	}
}
