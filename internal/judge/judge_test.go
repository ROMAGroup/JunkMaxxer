package judge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/gate"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/sandbox/sandboxtest"
	"junkmaxxer/internal/store"
)

func noLean(string) (string, error) { return "", errors.New("not installed") }

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// repo is a tiny module with one passing test, like the gate's own fixture.
func repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	root := t.TempDir()
	write(t, root, "go.mod", "module fixture\n\ngo 1.22\n")
	write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return a + b }\n")
	write(t, root, "add_test.go", "package fixture\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 2) != 4 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n")
	return root
}

// newJudge is a judge with its own home and spool, both in temp folders, that needs no Lean.
func newJudge(t *testing.T) Judge {
	t.Helper()
	j := Judge{Home: filepath.Join(t.TempDir(), "the-judges-home"), Spool: filepath.Join(t.TempDir(), "spool"), LookPath: noLean}
	if err := os.MkdirAll(j.Home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(j.Home, j.Spool); err != nil {
		t.Fatal(err)
	}
	return j
}

// drop puts a file into the spool the way a client that ignores every rule would.
func drop(t *testing.T, j Judge, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(requestsDir(j.Spool), name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func one(t *testing.T, j Judge) (Result, bool) {
	t.Helper()
	res, handled, err := j.ProcessOne(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res, handled
}

func pending(t *testing.T, j Judge) int {
	t.Helper()
	n, err := Pending(j.Spool)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCheckRequestEndToEnd(t *testing.T) {
	j := newJudge(t)
	root := repo(t)
	if _, err := gate.Seal(j.Home, root, time.Now()); err != nil {
		t.Fatal(err)
	}
	req := Request{ID: "check-1", Kind: KindCheck, Dir: root}
	id, err := Submit(j.Spool, req)
	if err != nil || id != "check-1" || pending(t, j) != 1 {
		t.Fatalf("%q, %v, pending %d", id, err, pending(t, j))
	}
	if _, handled := one(t, j); !handled {
		t.Fatal("the request was not picked up")
	}
	res, err := Wait(j.Spool, id, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// No Lean here, so the honest verdict is INCOMPLETE; the Go checks did run and pass.
	if res.Error != "" || res.Verdict != "INCOMPLETE" || res.Check == nil || !res.Check.Sealed {
		t.Fatalf("%+v", res)
	}
	var passed int
	for _, c := range res.Check.Checks {
		if (c.Name == "seal" || c.Name == "go vet" || c.Name == "go test") && c.Status == gate.Pass {
			passed++
		}
	}
	if passed != 3 {
		t.Fatalf("seal, go vet and go test should have passed: %+v", res.Check.Checks)
	}
	raw, _ := Encode(req)
	if res.RequestSHA != Digest(raw) || res.Request != string(raw) {
		t.Fatalf("the result does not name the request that was written: %q %s", res.Request, res.RequestSHA)
	}
	if !strings.HasPrefix(res.Sandbox, "none") {
		t.Fatalf("the result must say where the code ran: %q", res.Sandbox)
	}
	path := ResultPath(j.Spool, id)
	if v, err := Verify(j.Home, path); err != nil || v.Verdict != "INCOMPLETE" {
		t.Fatalf("a fresh result must verify: %v", err)
	}
	if pending(t, j) != 0 {
		t.Fatal("the request must be removed once it is answered")
	}
	if _, handled := one(t, j); handled {
		t.Fatal("nothing is left to judge")
	}

	// Editing the verdict is caught.
	b, _ := os.ReadFile(path)
	forged := filepath.Join(t.TempDir(), "forged.json")
	if !strings.Contains(string(b), `"INCOMPLETE"`) {
		t.Fatal("test assumption: the verdict is in the file")
	}
	os.WriteFile(forged, []byte(strings.ReplaceAll(string(b), `"INCOMPLETE"`, `"PASS"`)), 0o644)
	if _, err := Verify(j.Home, forged); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("an edited result must be rejected: %v", err)
	}

	// The verdict is the code's, not a constant: break the code, ask again.
	write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return a - b }\n")
	id, err = Submit(j.Spool, Request{Kind: KindCheck, Dir: root})
	if err != nil {
		t.Fatal(err)
	}
	one(t, j)
	res, err = Wait(j.Spool, id, time.Second)
	if err != nil || res.Verdict != "FAIL" {
		t.Fatalf("broken code: %+v, %v", res, err)
	}
	if _, err := Verify(j.Home, ResultPath(j.Spool, id)); err != nil {
		t.Fatalf("a FAIL is a genuine result too: %v", err)
	}
}

func TestHostileRequestsGetASignedRefusal(t *testing.T) {
	j := newJudge(t)
	root := repo(t)
	inside := filepath.Join(j.Home, "gate")
	protected := t.TempDir()
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	pol, _ := json.Marshal(map[string]any{"ram_budget_mb": 1024, "scratch_budget_gb": 1, "protect": []string{protected}})
	if err := os.WriteFile(filepath.Join(j.Home, "policy.json"), pol, 0o600); err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	check := func(id, dir string) string { return fmt.Sprintf(`{"id":%s,"kind":"check","dir":%s}`, q(id), q(dir)) }
	manyEnv := strings.Repeat(`"A=1",`, maxEnv) + `"A=1"`
	// Written out by hand: filepath.Join would tidy the ".." away before the judge ever saw it.
	sep := string(filepath.Separator)
	climb := root + sep + ".." + sep + filepath.Base(filepath.Dir(j.Home)) + sep + "the-judges-home"

	cases := []struct {
		name, file, body, want string
	}{
		{"oversized", "big.json", `{"id":"big","kind":"check","dir":"` + strings.Repeat("x", MaxRequestBytes) + `"}`, "larger than"},
		{"unknown field", "f1.json", `{"id":"f1","kind":"check","dir":` + q(root) + `,"as_user":"root"}`, "known fields"},
		{"a second object after the first", "f2.json", check("f2", root) + check("f2", root), "after its JSON object"},
		{"not JSON", "f3.json", "please run my tests", "not a JSON object"},
		{"not text", "f4.json", "{\"id\":\"f4\",\"kind\":\"check\",\"dir\":\"\xff\xfe\"}", "not UTF-8"},
		{"empty", "f5.json", "", "not a JSON object"},
		{"relative path", "p1.json", check("p1", "some/repo"), "absolute path"},
		{"the home itself", "p2.json", check("p2", j.Home), "overlaps the grading home"},
		{"a folder inside the home", "p3.json", check("p3", inside), "overlaps the grading home"},
		{"a folder that contains the home", "p4.json", check("p4", filepath.Dir(j.Home)), "overlaps the grading home"},
		{"a path that climbs into the home", "p5.json", check("p5", climb), "overlaps the grading home"},
		{"a protected folder", "p6.json", check("p6", protected), "protected location"},
		{"a folder that does not exist", "p7.json", check("p7", filepath.Join(root, "nope")), "does not exist"},
		{"no folder", "p8.json", `{"id":"p8","kind":"check"}`, "needs dir"},
		{"an id that is not the file name", "i1.json", check("other", root), "must be its file name"},
		{"an id that is a path", "i2.json", check("../../i2", root), "must be its file name"},
		{"no id", "i3.json", `{"kind":"check","dir":` + q(root) + `}`, "must be its file name"},
		{"a file name that is not an id", "bad name.json", check("bad name", root), "not a valid id"},
		{"unknown kind", "k1.json", `{"id":"k1","kind":"exec","dir":` + q(root) + `}`, "unknown kind"},
		{"no kind", "k2.json", `{"id":"k2","dir":` + q(root) + `}`, "unknown kind"},
		{"a check with settings", "k3.json", `{"id":"k3","kind":"check","dir":` + q(root) + `,"env":["GOFLAGS=-run=^$"]}`, "nothing else"},
		{"lab-try: a target that is a path", "l1.json", `{"id":"l1","kind":"lab-try","target":"../../x","label":"a"}`, "needs a target and a label"},
		{"lab-try: no label", "l2.json", `{"id":"l2","kind":"lab-try","target":"t"}`, "needs a target and a label"},
		{"lab-try: a JM_ setting", "l3.json", `{"id":"l3","kind":"lab-try","target":"t","label":"a","env":["JM_HOME=/tmp/x"]}`, "cannot be set by a variant"},
		{"lab-try: PATH", "l4.json", `{"id":"l4","kind":"lab-try","target":"t","label":"a","env":["Path=/evil"]}`, "cannot be set by a variant"},
		{"lab-try: a setting that is not one", "l5.json", `{"id":"l5","kind":"lab-try","target":"t","label":"a","env":["NOEQUALS"]}`, "not KEY=VALUE"},
		{"lab-try: too many settings", "l6.json", `{"id":"l6","kind":"lab-try","target":"t","label":"a","env":[` + manyEnv + `]}`, "at most"},
		{"lab-try: a variant folder in the home", "l7.json", `{"id":"l7","kind":"lab-try","target":"t","label":"a","dir":` + q(inside) + `}`, "overlaps the grading home"},
		{"lab-try: a target that was never defined", "l8.json", `{"id":"l8","kind":"lab-try","target":"t","label":"a","dir":` + q(root) + `}`, "no lab target"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			drop(t, j, c.file, c.body)
			res, handled := one(t, j)
			if !handled {
				t.Fatal("the bad request was not dealt with")
			}
			if !strings.Contains(res.Error, c.want) || res.Check != nil || res.LabTry != nil || res.Verdict != "" {
				t.Fatalf("want a refusal with %q and no verdict, got %+v", c.want, res)
			}
			if strings.Contains(strings.ToLower(res.Error), "the-judges-home") && !strings.Contains(c.body, "the-judges-home") {
				t.Errorf("the refusal gives away where the home is: %s", res.Error)
			}
			// The refusal is on disk, signed, under an id that is safe as a file name.
			if !store.ValidName(res.ID) {
				t.Fatalf("result id %q", res.ID)
			}
			v, err := Verify(j.Home, ResultPath(j.Spool, res.ID))
			wantSHA := Digest([]byte(c.body))
			if len(c.body) > MaxRequestBytes {
				wantSHA = "" // not read to the end, so not fingerprinted
			}
			if err != nil || v.Error != res.Error || v.RequestSHA != wantSHA {
				t.Fatalf("the refusal must be a signed result naming the request: %+v, %v", v, err)
			}
			// And the request is gone: no retry, no loop.
			if pending(t, j) != 0 {
				t.Fatal("the bad request is still in the spool")
			}
			if _, again := one(t, j); again {
				t.Fatal("the bad request was dealt with twice")
			}
		})
	}

	t.Run("a link to the key is not opened", func(t *testing.T) {
		key, err := store.Key(j.Home)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(j.Home, "key"), filepath.Join(requestsDir(j.Spool), "link.json")); err != nil {
			t.Skip("this system did not let the test create a link")
		}
		res, handled := one(t, j)
		if !handled || !strings.Contains(res.Error, "not a regular file") || res.RequestSHA != "" || res.Request != "" {
			t.Fatalf("%+v", res)
		}
		if b, _ := os.ReadFile(ResultPath(j.Spool, "link")); strings.Contains(string(b), string(key)) {
			t.Fatal("the key is in the result")
		}
		if _, err := os.Stat(filepath.Join(j.Home, "key")); err != nil || pending(t, j) != 0 {
			t.Fatal("the link must be removed and the key left alone")
		}
	})
}

// labTarget defines a lab target and returns a runner that plays a workload taking 1.0 s in the
// baseline's folder and 0.5 s anywhere else, with a little noise.
func labTarget(t *testing.T, j Judge, name string) (variant string, run lab.Runner) {
	t.Helper()
	base, variant := t.TempDir(), t.TempDir()
	write(t, base, "main.txt", "baseline")
	write(t, variant, "main.txt", "variant")
	if err := lab.Save(j.Home, nil, lab.Target{Name: name, Dir: base, Run: []string{"workload"}}); err != nil {
		t.Fatal(err)
	}
	n := 0
	return variant, func(argv []string, dir string, env []string, timeout time.Duration) (lab.Sample, error) {
		n++
		sec := 0.5
		if dir == base {
			sec = 1.0
		}
		return lab.Sample{WallSec: sec + float64(n%3)*0.001, CPUPerWall: 1, OutputSHA: "same"}, nil
	}
}

func TestLabTryRequestEndToEnd(t *testing.T) {
	j := newJudge(t)
	variant, run := labTarget(t, j, "prog")
	j.LabRun = run
	req := Request{ID: "try-1", Kind: KindLabTry, Target: "prog", Label: "half-time", Dir: variant, Env: []string{"WORKERS=2"}}
	if _, err := Submit(j.Spool, req); err != nil {
		t.Fatal(err)
	}
	one(t, j)
	res, err := Wait(j.Spool, "try-1", time.Second)
	if err != nil || res.Error != "" || res.LabTry == nil {
		t.Fatalf("%+v, %v", res, err)
	}
	if res.Verdict != lab.Faster || res.LabTry.Decision.Verdict != lab.Faster || res.LabTry.Variant.Label != "half-time" {
		t.Fatalf("a variant that takes half the time: %+v", res.LabTry)
	}
	path := ResultPath(j.Spool, "try-1")
	if _, err := Verify(j.Home, path); err != nil {
		t.Fatalf("a fresh result must verify: %v", err)
	}
	if h, forged, err := lab.History(j.Home, "prog"); err != nil || len(h) != 1 || forged != 0 {
		t.Fatalf("the experiment must be in the lab's own signed history: %d, %d forged, %v", len(h), forged, err)
	}

	b, _ := os.ReadFile(path)
	tamper := func(name string, edit func(string) string, want string) {
		t.Run(name, func(t *testing.T) {
			edited := edit(string(b))
			if edited == string(b) {
				t.Fatal("test assumption: the edit changes the file")
			}
			p := filepath.Join(t.TempDir(), "result.json")
			os.WriteFile(p, []byte(edited), 0o644)
			if _, err := Verify(j.Home, p); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got %v, want an error with %q", err, want)
			}
		})
	}
	tamper("a changed timing", func(s string) string { return strings.Replace(s, `"baseline_sec": [`, `"baseline_sec": [9,`, 1) }, "signature")
	tamper("a changed label", func(s string) string { return strings.ReplaceAll(s, "half-time", "my-idea") }, "signature")
	tamper("a changed request", func(s string) string { return strings.Replace(s, `WORKERS=2`, `WORKERS=9`, 1) }, "signature")
	tamper("a removed signature", func(s string) string {
		var r Result
		json.Unmarshal([]byte(s), &r)
		r.MAC = ""
		out, _ := json.Marshal(r)
		return string(out)
	}, "signature")
	tamper("not a result at all", func(string) string { return "PASS" }, "not a result")

	t.Run("a result signed by another home", func(t *testing.T) {
		if _, err := Verify(t.TempDir(), path); err == nil || !strings.Contains(err.Error(), "signature") {
			t.Fatalf("%v", err)
		}
	})

	// Even with the key, a result must hang together: this is what Verify checks beyond the
	// signature, shown by signing inconsistent results with the real key.
	key, _ := store.Key(j.Home)
	signed := func(edit func(*Result)) string {
		var r Result
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		edit(&r)
		r.MAC, _ = sign(key, r)
		out, _ := json.Marshal(r)
		p := filepath.Join(t.TempDir(), "result.json")
		os.WriteFile(p, out, 0o644)
		return p
	}
	other, _ := Encode(Request{ID: "try-1", Kind: KindLabTry, Target: "another", Label: "half-time"})
	for name, c := range map[string]struct {
		edit func(*Result)
		want string
	}{
		"a request that is not the one the digest names": {func(r *Result) { r.Request = string(other) }, "digest"},
		"a verdict for another target":                   {func(r *Result) { r.Request, r.RequestSHA = string(other), Digest(other) }, "does not answer"},
		"a verdict that differs from its record":         {func(r *Result) { r.Verdict = lab.Slower }, "does not answer"},
		"a verdict of the wrong kind":                    {func(r *Result) { r.Check, r.LabTry = &gate.Receipt{Verdict: lab.Faster}, nil }, "does not answer"},
		"a verdict under another id":                     {func(r *Result) { r.ID = "try-2" }, "carries request"},
		"a verdict with no request":                      {func(r *Result) { r.Request = "" }, "no readable request"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Verify(j.Home, signed(c.edit)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
		})
	}
	if _, err := Verify(j.Home, signed(func(*Result) {})); err != nil {
		t.Fatalf("control: re-signing the unedited result must verify: %v", err)
	}
}

func TestClientNeedsNoHome(t *testing.T) {
	j := newJudge(t)
	// The client's environment points at a home that does not exist and must stay that way.
	ghost := filepath.Join(t.TempDir(), "no-home-here")
	config := t.TempDir()
	t.Setenv("JM_HOME", ghost)
	for _, k := range []string{"APPDATA", "XDG_CONFIG_HOME", "HOME", "USERPROFILE"} {
		t.Setenv(k, config)
	}
	id, err := Submit(j.Spool, Request{Kind: KindLabTry, Target: "undefined", Label: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := Pending(j.Spool); err != nil || n != 1 {
		t.Fatalf("%d, %v", n, err)
	}
	if _, err := Wait(j.Spool, id, 150*time.Millisecond); err == nil || !strings.Contains(err.Error(), "is the judge running") {
		t.Fatalf("with no judge the client must time out and say why: %v", err)
	}
	if _, handled := one(t, j); !handled { // the judge has its home passed in, not from the environment
		t.Fatal("not picked up")
	}
	res, err := Wait(j.Spool, id, time.Second)
	if err != nil || res.ID != id || !strings.Contains(res.Error, "no lab target") {
		t.Fatalf("%+v, %v", res, err)
	}
	if _, err := os.Stat(ghost); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the client created or opened a home")
	}
	if ents, _ := os.ReadDir(config); len(ents) != 0 {
		t.Fatalf("the client wrote into the user's config folder: %v", ents)
	}

	for name, c := range map[string]struct {
		spool string
		req   Request
		want  string
	}{
		"no spool there":       {filepath.Join(t.TempDir(), "nothing"), Request{Kind: KindCheck, Dir: "/x"}, "no judge spool"},
		"an id that is a path": {j.Spool, Request{ID: "../x", Kind: KindCheck, Dir: "/x"}, "invalid request id"},
		"an unknown kind":      {j.Spool, Request{Kind: "grade"}, "unknown kind"},
		"a used id":            {j.Spool, Request{ID: id, Kind: KindCheck, Dir: "/x"}, "used already"},
		"too large":            {j.Spool, Request{Kind: KindCheck, Dir: strings.Repeat("x", MaxRequestBytes)}, "at most"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Submit(c.spool, c.req); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "nothing")); err == nil {
		t.Fatal("a client must not create a spool")
	}
}

func TestOldestFirstAndACapOnWaiting(t *testing.T) {
	j := newJudge(t)
	const extra = 3
	start := time.Now().Add(-time.Hour)
	for i := range MaxPending + extra {
		name := fmt.Sprintf("r%03d", i)
		drop(t, j, name+".json", fmt.Sprintf(`{"id":%q,"kind":"lab-try","target":"undefined","label":"x"}`, name))
		// Written in order, but aged in reverse: the last one written is the oldest.
		when := start.Add(time.Duration(MaxPending+extra-i) * time.Second)
		if err := os.Chtimes(filepath.Join(requestsDir(j.Spool), name+".json"), when, when); err != nil {
			t.Fatal(err)
		}
	}
	// A client sees the queue as full.
	if _, err := Submit(j.Spool, Request{Kind: KindCheck, Dir: "/x"}); err == nil || !strings.Contains(err.Error(), "already waiting") {
		t.Fatalf("%v", err)
	}
	res, handled := one(t, j)
	oldest := fmt.Sprintf("r%03d", MaxPending+extra-1)
	if !handled || res.ID != oldest || !strings.Contains(res.Error, "no lab target") {
		t.Fatalf("the oldest request (%s) is judged first: %+v", oldest, res)
	}
	// The newest beyond the cap were refused in the same pass, each with a signed answer.
	for i := range extra {
		v, err := Verify(j.Home, ResultPath(j.Spool, fmt.Sprintf("r%03d", i)))
		if err != nil || !strings.Contains(v.Error, "requests are waiting") {
			t.Fatalf("r%03d: %+v, %v", i, v, err)
		}
	}
	if n := pending(t, j); n != MaxPending-1 {
		t.Fatalf("%d waiting, want %d", n, MaxPending-1)
	}
	if res, _ := one(t, j); res.ID != fmt.Sprintf("r%03d", MaxPending+extra-2) {
		t.Fatalf("then the next oldest, got %s", res.ID)
	}
}

func TestResultsAreWrittenOnce(t *testing.T) {
	j := newJudge(t)
	drop(t, j, "same.json", `{"id":"same","kind":"exec"}`)
	first, _ := one(t, j)
	before, _ := os.ReadFile(ResultPath(j.Spool, "same"))
	// The same id again, this time asking for something else.
	drop(t, j, "same.json", `{"id":"same","kind":"lab-try","target":"t","label":"x"}`)
	second, handled := one(t, j)
	after, _ := os.ReadFile(ResultPath(j.Spool, "same"))
	if !handled || !strings.Contains(second.Error, "exists already") || string(before) != string(after) || len(before) == 0 {
		t.Fatalf("first %+v, second %+v", first, second)
	}
	if pending(t, j) != 0 {
		t.Fatal("the repeated request must be dropped")
	}
}

// A request the judge cannot remove (another user's file, say) is answered once and then
// stepped over: it is not judged again, and it does not keep the judge spinning or starve the
// requests behind it.
func TestARequestThatCannotBeRemovedIsAnsweredOnce(t *testing.T) {
	j := newJudge(t)
	j.remove = func(string) error { return errors.New("not yours to remove") }
	drop(t, j, "stuck.json", `{"id":"stuck","kind":"exec"}`)
	first, handled := one(t, j)
	if !handled || !strings.Contains(first.Error, "unknown kind") {
		t.Fatalf("%+v", first)
	}
	before, _ := os.ReadFile(ResultPath(j.Spool, "stuck"))
	for range 3 {
		if res, handled := one(t, j); handled {
			t.Fatalf("the stuck request was dealt with again: %+v", res)
		}
	}
	if after, _ := os.ReadFile(ResultPath(j.Spool, "stuck")); string(after) != string(before) || pending(t, j) != 1 {
		t.Fatal("its one result must stand, and the file is still there")
	}
	// A request that arrives later is still served.
	drop(t, j, "later.json", `{"id":"later","kind":"exec"}`)
	if res, handled := one(t, j); !handled || res.ID != "later" {
		t.Fatalf("%+v", res)
	}
	// With nothing but the stuck file left, Serve idles: it reports nothing.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	reports := 0
	if err := j.Serve(ctx, 20*time.Millisecond, func(Result, error) { reports++ }); err != nil || reports != 0 {
		t.Fatalf("%v, %d reports", err, reports)
	}
}

// A folder planted under a request's name is refused and cleared away like any other bad request.
func TestAFolderInPlaceOfARequest(t *testing.T) {
	j := newJudge(t)
	write(t, requestsDir(j.Spool), "folder.json/inner/file.txt", "x")
	res, handled := one(t, j)
	if !handled || !strings.Contains(res.Error, "not a regular file") || pending(t, j) != 0 {
		t.Fatalf("%+v, %d waiting", res, pending(t, j))
	}
	if _, err := Verify(j.Home, ResultPath(j.Spool, "folder")); err != nil {
		t.Fatal(err)
	}
}

func TestOneJudgeAtATime(t *testing.T) {
	j := newJudge(t)
	drop(t, j, "a.json", `{"id":"a","kind":"exec"}`)
	unlock, err := lock(j.Home)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := j.ProcessOne(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second judge must stand back: %v", err)
	}
	unlock()
	if _, handled := one(t, j); !handled {
		t.Fatal("after the first judge is done the next one works")
	}
	// A lock left by a judge that died is taken over once it has gone stale.
	path := filepath.Join(j.Home, "judge", "lock")
	if err := os.WriteFile(path, []byte("dead"), 0o600); err != nil {
		t.Fatal(err)
	}
	drop(t, j, "b.json", `{"id":"b","kind":"exec"}`)
	if _, _, err := j.ProcessOne(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("a fresh lock is respected: %v", err)
	}
	old := time.Now().Add(-2 * lockStale)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, handled := one(t, j); !handled {
		t.Fatal("a stale lock must not stop the judge for ever")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("the lock must be released")
	}
}

func TestAnInterruptedJudgmentIsNotAVerdict(t *testing.T) {
	j := newJudge(t)
	root := repo(t)
	id, err := Submit(j.Spool, Request{Kind: KindCheck, Dir: root})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, handled, err := j.ProcessOne(ctx); handled || !errors.Is(err, context.Canceled) {
		t.Fatalf("handled=%v, %v", handled, err)
	}
	if _, err := os.Stat(ResultPath(j.Spool, id)); err == nil {
		t.Fatal("an interrupted check wrote a result: its killed commands would read as a FAIL")
	}
	if pending(t, j) != 1 {
		t.Fatal("the request must wait for the next start")
	}
	// Serve returns when its context ends, and reports nothing for the interrupted request.
	reported := 0
	if err := j.Serve(ctx, time.Millisecond, func(Result, error) { reported++ }); err != nil || reported != 0 {
		t.Fatalf("%v, %d reported", err, reported)
	}
}

func TestServeAnswersWhatArrives(t *testing.T) {
	j := newJudge(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Result, 4)
	done := make(chan error, 1)
	go func() {
		done <- j.Serve(ctx, 20*time.Millisecond, func(r Result, err error) {
			if err == nil {
				got <- r
			}
		})
	}()
	for _, id := range []string{"s1", "s2"} {
		if _, err := Submit(j.Spool, Request{ID: id, Kind: KindLabTry, Target: "undefined", Label: "x"}); err != nil {
			t.Fatal(err)
		}
		if res, err := Wait(j.Spool, id, 20*time.Second); err != nil || !strings.Contains(res.Error, "no lab target") {
			t.Fatalf("%+v, %v", res, err)
		}
		if r := <-got; r.ID != id {
			t.Fatalf("reported %s, want %s", r.ID, id)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSpoolPlacement(t *testing.T) {
	parent := t.TempDir()
	home := filepath.Join(parent, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	def, err := SpoolDir(home)
	if err != nil || def != filepath.Join(parent, "home-spool") || store.Overlaps(home, def) {
		t.Fatalf("the default spool is beside the home, never inside it: %q, %v", def, err)
	}
	if err := Ensure(home, def); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"requests", "results"} {
		if st, err := os.Stat(filepath.Join(def, d)); err != nil || !st.IsDir() {
			t.Fatalf("%s was not created", d)
		}
	}
	chosen := filepath.Join(t.TempDir(), "shared", "spool")
	if err := sandbox.Save(home, sandbox.Config{Spool: chosen}); err != nil {
		t.Fatal(err)
	}
	if got, err := SpoolDir(home); err != nil || got != chosen {
		t.Fatalf("%q, %v", got, err)
	}
	protected := t.TempDir()
	pol, _ := json.Marshal(map[string]any{"ram_budget_mb": 1024, "scratch_budget_gb": 1, "protect": []string{protected}})
	os.WriteFile(filepath.Join(home, "policy.json"), pol, 0o600)
	for name, spool := range map[string]string{
		"inside the home":           filepath.Join(home, "spool"),
		"the home itself":           home,
		"a folder holding the home": parent,
		"a protected folder":        filepath.Join(protected, "spool"),
		"a relative path":           "spool",
	} {
		t.Run(name, func(t *testing.T) {
			if err := Ensure(home, spool); err == nil {
				t.Fatal("accepted")
			}
			if _, _, err := (Judge{Home: home, Spool: spool}).ProcessOne(context.Background()); err == nil {
				t.Fatal("a judge served from it")
			}
		})
	}
	if _, err := os.Stat(filepath.Join(home, "spool")); err == nil {
		t.Fatal("a refused spool was created anyway")
	}
}

// TestHelperSleep is not a test of anything. Other tests start this test binary as a command
// that takes a while, because there is no such command that exists on every system.
func TestHelperSleep(t *testing.T) {
	if os.Getenv("JUDGE_TEST_SLEEP") == "1" {
		time.Sleep(helperSleep)
	}
}

const helperSleep = 3 * time.Second

func TestLabRunner(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	dir := t.TempDir()
	want, err := lab.RealRunner([]string{"go", "version"}, dir, nil, time.Minute)
	if err != nil || want.ExitCode != 0 || want.OutputSHA == "" {
		t.Fatalf("%+v, %v", want, err)
	}
	same := func(t *testing.T, got lab.Sample) {
		t.Helper()
		if got.ExitCode != 0 || got.TimedOut || got.OutputSHA != want.OutputSHA || got.LogBytes != want.LogBytes || got.WallSec <= 0 {
			t.Fatalf("got %+v, lab.RealRunner gives %+v", got, want)
		}
	}

	t.Run("mode none is lab.RealRunner", func(t *testing.T) {
		run := LabRunner(sandbox.Sandbox{Config: sandbox.Config{Mode: sandbox.ModeNone}})
		got, err := run([]string{"go", "version"}, dir, []string{"GOFLAGS=-p=1"}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		same(t, got)
		if s, err := run([]string{"go", "no-such-subcommand"}, dir, nil, time.Minute); err != nil || s.ExitCode == 0 {
			t.Fatalf("a failing command is a sample with its exit code: %+v, %v", s, err)
		}
	})

	t.Run("container mode goes through the engine", func(t *testing.T) {
		engine, log := sandboxtest.FakeEngine(t)
		home := filepath.Join(t.TempDir(), "the-judges-home")
		sb := sandbox.Sandbox{Home: home, LookPath: func(string) (string, error) { return engine, nil },
			Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img"}}
		run := LabRunner(sb)
		got, err := run([]string{"go", "version"}, dir, []string{"GOFLAGS=-p=1", "JM_SEED=1"}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		same(t, got)
		calls := sandboxtest.Calls(t, log)
		if len(calls) != 1 {
			t.Fatalf("%d engine calls", len(calls))
		}
		line := strings.Join(calls[0], " ")
		// One folder, the one the lab runs in, read-write; the setting passed; no JM_ one.
		if !strings.Contains(line, ":/jm/m0 -w /jm/m0 -e GOFLAGS=-p=1 img go version") || strings.Contains(line, ":ro") ||
			strings.Contains(line, "JM_") || strings.Count(line, " -v ") != 1 || !strings.Contains(line, "--network none") {
			t.Fatalf("engine command: %s", line)
		}

		// A run that outlives its timeout: the sample says so, and the container is removed.
		started := time.Now()
		got, err = run([]string{os.Args[0], "-test.run=^TestHelperSleep$"}, dir, []string{"JUDGE_TEST_SLEEP=1"}, 300*time.Millisecond)
		// The stand-in engine was killed, not the helper it started (which is the very thing a
		// real engine needs `rm -f` for). Let the helper finish before its folder is removed.
		defer func() { time.Sleep(time.Until(started.Add(helperSleep + time.Second))) }()
		if err != nil || !got.TimedOut {
			t.Fatalf("%+v, %v", got, err)
		}
		calls = sandboxtest.Calls(t, log)
		last := calls[len(calls)-1]
		if len(last) != 3 || last[0] != "rm" || last[1] != "-f" || !strings.HasPrefix(last[2], "jm-") {
			t.Fatalf("after a timeout the engine must be told to remove the container, got %q", last)
		}

		// The home is refused as a place to run, before any engine is started.
		os.MkdirAll(home, 0o700)
		if _, err := run([]string{"go", "version"}, home, nil, time.Minute); err == nil || !strings.Contains(err.Error(), "overlaps JM_HOME") {
			t.Fatalf("%v", err)
		}
	})

	t.Run("container mode without an engine runs nothing", func(t *testing.T) {
		sb := sandbox.Sandbox{Home: t.TempDir(), LookPath: noLean, Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img"}}
		if _, err := LabRunner(sb)([]string{"go", "version"}, dir, nil, time.Minute); err == nil || !strings.Contains(err.Error(), "neither docker nor podman") {
			t.Fatalf("%v", err)
		}
	})
}

// A lab-try through the judge with the home set to container mode and no engine: nothing may
// run on this machine, and the answer must say why.
func TestLabTryInContainerModeNeverFallsBackToThisMachine(t *testing.T) {
	j := newJudge(t)
	variant, _ := labTarget(t, j, "prog")
	j.Sandbox = &sandbox.Sandbox{Home: j.Home, LookPath: noLean, Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img"}}
	id, err := Submit(j.Spool, Request{Kind: KindLabTry, Target: "prog", Label: "x", Dir: variant})
	if err != nil {
		t.Fatal(err)
	}
	res, _ := one(t, j)
	if res.ID != id || res.LabTry != nil || !strings.Contains(res.Error, "neither docker nor podman") || !strings.HasPrefix(res.Sandbox, "container") {
		t.Fatalf("%+v", res)
	}
}

// The lab remembers baseline timings for a while. In container mode the judge must not let a
// remembered baseline meet a variant timed another way.
func TestContainedExperimentsDoNotReuseABaseline(t *testing.T) {
	try := func(t *testing.T, j Judge, variant, id string) lab.Result {
		t.Helper()
		if _, err := Submit(j.Spool, Request{ID: id, Kind: KindLabTry, Target: "prog", Label: id, Dir: variant}); err != nil {
			t.Fatal(err)
		}
		res, _ := one(t, j)
		if res.LabTry == nil {
			t.Fatalf("%+v", res)
		}
		return *res.LabTry
	}
	t.Run("control: run directly, the second experiment reuses the first one's baseline", func(t *testing.T) {
		j := newJudge(t)
		variant, run := labTarget(t, j, "prog")
		j.LabRun = run
		try(t, j, variant, "first")
		if r := try(t, j, variant, "second"); r.BaselineReuse == 0 {
			t.Fatal("the lab no longer reuses a baseline, so the test below proves nothing: revisit forgetBaseline")
		}
	})
	t.Run("contained", func(t *testing.T) {
		j := newJudge(t)
		variant, run := labTarget(t, j, "prog")
		j.LabRun = run
		try(t, j, variant, "direct") // leaves a baseline timed directly
		j.Sandbox = &sandbox.Sandbox{Home: j.Home, Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img"}}
		if r := try(t, j, variant, "contained-1"); r.BaselineReuse != 0 {
			t.Fatalf("a contained experiment reused %d baseline runs timed directly", r.BaselineReuse)
		}
		j.Sandbox = nil
		if r := try(t, j, variant, "direct-again"); r.BaselineReuse != 0 {
			t.Fatalf("a direct experiment reused %d baseline runs timed in a container", r.BaselineReuse)
		}
	})
}

// --- real containers: skipped unless an engine is on PATH and an image is named ---

func realEngine(t *testing.T, env string) sandbox.Sandbox {
	t.Helper()
	image := os.Getenv(env)
	if image == "" {
		t.Skipf("%s is not set: the real-container test was not run", env)
	}
	home := filepath.Join(t.TempDir(), "the-judges-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	sb := sandbox.Sandbox{Home: home, Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: image, MemoryMB: 1024}}
	if _, err := sb.Engine(); err != nil {
		t.Skip("no container engine on PATH: the real-container test was not run")
	}
	return sb
}

// TestContainerLabRunner times commands in a real container (JM_TEST_CONTAINER_IMAGE, an image
// with a shell, pulled beforehand).
func TestContainerLabRunner(t *testing.T) {
	sb := realEngine(t, "JM_TEST_CONTAINER_IMAGE")
	dir := t.TempDir()
	write(t, dir, "in.txt", "from the host\n")
	run := LabRunner(sb)
	s, err := run([]string{"sh", "-c", "cat in.txt && echo $SETTING > out.txt && pwd"}, dir, []string{"SETTING=arrived"}, 3*time.Minute)
	if err != nil || s.ExitCode != 0 || s.TimedOut || s.OutputSHA == "" || s.LogBytes == 0 {
		t.Fatalf("%+v, %v", s, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "out.txt")); err != nil || strings.TrimSpace(string(b)) != "arrived" {
		t.Fatalf("the run's folder is mounted read-write and its settings arrive: %q, %v", b, err)
	}
	again, err := run([]string{"sh", "-c", "cat in.txt && echo $SETTING > out.txt && pwd"}, dir, []string{"SETTING=arrived"}, 3*time.Minute)
	if err != nil || again.OutputSHA != s.OutputSHA {
		t.Fatalf("the same command must give the same output fingerprint: %+v, %v", again, err)
	}
	if s, err := run([]string{"sh", "-c", "exit 3"}, dir, nil, 3*time.Minute); err != nil || s.ExitCode != 3 {
		t.Fatalf("exit status must come back: %+v, %v", s, err)
	}
	// What a container start costs here. This is added to every timed run in container mode.
	var starts []string
	for range 3 {
		s, err := run([]string{"true"}, dir, nil, 3*time.Minute)
		if err != nil || s.ExitCode != 0 {
			t.Fatalf("%+v, %v", s, err)
		}
		starts = append(starts, fmt.Sprintf("%.2fs", s.WallSec))
	}
	t.Logf("wall time of `true` in a container, three runs: %v", starts)
	if s, err := run([]string{"sleep", "300"}, dir, nil, 5*time.Second); err != nil || !s.TimedOut {
		t.Fatalf("a timeout must be reported: %+v, %v", s, err)
	}
}

// TestContainerCheckThroughTheSpool runs the gate's Go checks in a real container
// (JM_TEST_CONTAINER_GO_IMAGE, an image with the Go toolchain, pulled beforehand). The
// fixture's own test asserts where it is running, so `go test` passing is the proof.
func TestContainerCheckThroughTheSpool(t *testing.T) {
	sb := realEngine(t, "JM_TEST_CONTAINER_GO_IMAGE")
	j := Judge{Home: sb.Home, Spool: filepath.Join(t.TempDir(), "spool"), LookPath: noLean, Sandbox: &sb}
	root := repo(t)
	write(t, root, "where_test.go", `package fixture

import (
	"os"
	"strings"
	"testing"
)

func TestWhere(t *testing.T) {
	wd, _ := os.Getwd()
	if !strings.HasPrefix(wd, "/jm/m0") {
		t.Fatalf("running in %s, not in the container's mount", wd)
	}
	if err := os.WriteFile("written-by-the-test", []byte("x"), 0o644); err == nil {
		t.Fatal("the repository is writable from inside the container")
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(strings.ToUpper(kv), "JM_") || strings.Contains(kv, "must-not-arrive") {
			t.Fatalf("the judge's environment reached the test: %s", kv)
		}
	}
}
`)
	t.Setenv("JM_HOME", sb.Home)
	t.Setenv("HOST_ONLY_SETTING", "must-not-arrive")
	if _, err := gate.Seal(j.Home, root, time.Now()); err != nil {
		t.Fatal(err)
	}
	id, err := Submit(j.Spool, Request{Kind: KindCheck, Dir: root})
	if err == nil {
		t.Fatal("a client must not be able to use a spool the judge has not created")
	}
	if err := Ensure(j.Home, j.Spool); err != nil {
		t.Fatal(err)
	}
	if id, err = Submit(j.Spool, Request{Kind: KindCheck, Dir: root}); err != nil {
		t.Fatal(err)
	}
	res, handled := one(t, j)
	if !handled || res.ID != id || res.Check == nil {
		t.Fatalf("%+v", res)
	}
	for _, c := range res.Check.Checks {
		t.Logf("%-10s %-12s %5.1fs %s %v", c.Status, c.Name, c.Seconds, c.Summary, c.Details)
		if (c.Name == "seal" || c.Name == "go vet" || c.Name == "go test") && c.Status != gate.Pass {
			t.Errorf("%s did not pass in the container", c.Name)
		}
	}
	if res.Verdict != "INCOMPLETE" || !strings.HasPrefix(res.Check.Sandbox, "container") {
		t.Fatalf("verdict %s, sandbox %q", res.Verdict, res.Check.Sandbox)
	}
	if _, err := os.Stat(filepath.Join(root, "written-by-the-test")); err == nil {
		t.Fatal("the test wrote into the repository on the host")
	}
	if _, err := Verify(j.Home, ResultPath(j.Spool, id)); err != nil {
		t.Fatal(err)
	}
}
