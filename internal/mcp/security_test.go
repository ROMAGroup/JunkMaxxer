package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/exam"
	"junkmaxxer/internal/grade"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/work"
)

// call runs one tool through the server and returns its text. refused covers both ways of saying
// no: a tool error, and no such tool for this role.
func call(t *testing.T, role Role, tool string, args any) (text string, refused bool) {
	t.Helper()
	a, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	r := session(t, role, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, a))[0]
	if e, bad := r["error"].(map[string]any); bad {
		return e["message"].(string), true
	}
	res := r["result"].(map[string]any)
	return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"] == true
}

type obj = map[string]any

func newHome(t *testing.T, p policy.Policy) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "the-judges-home")
	t.Setenv("JM_HOME", home)
	p.RAMBudgetMB, p.ScratchBudgetGB = 4096, 10
	if _, err := policy.Save(home, p); err != nil {
		t.Fatal(err)
	}
	return home
}

// Not being listed is not enough: a client can call a tool it was never shown.
func TestAgentCannotCallOperatorTools(t *testing.T) {
	newHome(t, policy.Policy{})
	for _, tool := range []string{"jm_prepare", "jm_grade", "jm_verify", "jm_run", "jm_clean"} {
		if text, refused := call(t, RoleAgent, tool, obj{}); !refused || !strings.Contains(text, "unknown tool") {
			t.Errorf("%s from the agent role: %s", tool, text)
		}
	}
}

func TestWorkAreasAreOnlyCreatedWhereAllowed(t *testing.T) {
	keep := t.TempDir()
	home := newHome(t, policy.Policy{Protect: []string{keep}})
	refused := func(why, root string) {
		t.Helper()
		t.Setenv("JM_WORK", root)
		if text, no := call(t, RoleAgent, "jm_work_new", obj{"name": "area"}); !no {
			t.Errorf("%s: created %s", why, text)
		}
		if _, err := os.Stat(filepath.Join(root, "area")); root != "" && err == nil {
			t.Errorf("%s: the folder is there", why)
		}
	}
	refused("JM_WORK not set", "")
	refused("inside the home", filepath.Join(home, "work")) // the operator's own areas
	refused("a protected folder", keep)
	free := t.TempDir()
	t.Setenv("JM_WORK", free)
	if text, no := call(t, RoleAgent, "jm_work_new", obj{"name": "area"}); no {
		t.Fatalf("control: %s", text)
	}
	if err := os.WriteFile(policy.Path(home), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("a protected folder, with a policy that cannot be read", keep)
}

func TestCleanNeedsTheTokenAndKeepsWhatIsProtected(t *testing.T) {
	root := t.TempDir()
	newHome(t, policy.Policy{Protect: []string{filepath.Join(root, "keep")}})
	t.Setenv("JM_WORK", root)
	for _, name := range []string{"old", "keep"} {
		if _, err := work.New(root, name, "", "", true, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	there := func(name string) bool { _, err := os.Stat(filepath.Join(root, name)); return err == nil }
	text, no := call(t, RoleOperator, "jm_clean", obj{})
	if no || !there("old") {
		t.Fatalf("a dry run removed something: %s", text)
	}
	var dry struct {
		Applied bool
		Plan    struct{ Token string }
	}
	if err := json.Unmarshal([]byte(text), &dry); err != nil || dry.Applied || dry.Plan.Token == "" {
		t.Fatalf("%+v, %v", dry, err)
	}
	if text, no := call(t, RoleOperator, "jm_clean", obj{"confirm": "yes"}); !no || !there("old") {
		t.Fatalf("a made-up token was accepted: %s", text)
	}
	if text, no := call(t, RoleOperator, "jm_clean", obj{"confirm": dry.Plan.Token}); no || there("old") || !there("keep") {
		t.Fatalf("old there %v, keep there %v: %s", there("old"), there("keep"), text)
	}
}

// With JM_WORK set to a folder that holds the home, an area around the home is not removable.
func TestCleanNeverRemovesTheHome(t *testing.T) {
	root := t.TempDir()
	area, err := work.New(root, "area", "", "", true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(area, "home")
	t.Setenv("JM_HOME", home)
	t.Setenv("JM_WORK", root)
	if _, err := policy.Save(home, policy.Policy{RAMBudgetMB: 4096, ScratchBudgetGB: 10}); err != nil {
		t.Fatal(err)
	}
	var dry struct {
		Plan struct {
			Token string
			Items []any
		}
	}
	text, _ := call(t, RoleOperator, "jm_clean", obj{})
	if err := json.Unmarshal([]byte(text), &dry); err != nil || len(dry.Plan.Items) != 0 {
		t.Errorf("the home is up for removal: %s", text)
	}
	call(t, RoleOperator, "jm_clean", obj{"confirm": dry.Plan.Token})
	if _, err := os.Stat(policy.Path(home)); err != nil {
		t.Fatal("the home was removed")
	}
}

func TestManifestsAreReadStrictly(t *testing.T) {
	newHome(t, policy.Policy{})
	m := obj{"id": "t", "source": t.TempDir(), "split": "none", "command": []string{"x"}}
	if text, no := call(t, RoleAgent, "jm_plan", obj{"manifest": m}); no {
		t.Fatalf("control: %s", text)
	}
	m["max_output_gb"] = 1 // a limit the sender believes in, and nothing enforces
	if text, no := call(t, RoleAgent, "jm_plan", obj{"manifest": m}); !no {
		t.Fatalf("an unknown field was passed over in silence: %s", text)
	}
}

func TestVerifyOverMCPRefusesAnEditedReceipt(t *testing.T) {
	home := newHome(t, policy.Policy{})
	dir, err := store.ExamDir(home, "e")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "starter"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "starter", "a_test.txt"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "exam.json"), []byte(`{"id":"e","starter":"starter","protected":["*_test.txt"],"command":["jm-test-no-such-command"]}`), 0o600)
	ex, err := exam.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	id, err := grade.Prepare(home, ex, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if text, no := call(t, RoleOperator, "jm_grade", obj{"run_id": id}); no || !strings.Contains(text, `"passed": false`) {
		t.Fatalf("%s", text)
	}
	if text, no := call(t, RoleOperator, "jm_verify", obj{"run_id": id}); no || !strings.Contains(text, `"passed": false`) {
		t.Fatalf("control: %s", text)
	}
	run, _ := store.RunDir(home, id)
	p := filepath.Join(run, "receipt.json")
	b, _ := os.ReadFile(p)
	os.WriteFile(p, []byte(strings.Replace(string(b), `"passed": false`, `"passed": true`, 1)), 0o600)
	if text, no := call(t, RoleOperator, "jm_verify", obj{"run_id": id}); !no {
		t.Fatalf("an edited receipt verified: %s", text)
	}
}

// Who proposed a variant is part of its signed record, so a name is only taken if it is one.
func TestLabTryRecordsNoMadeUpAuthors(t *testing.T) {
	home := newHome(t, policy.Policy{})
	base, variant := t.TempDir(), t.TempDir()
	if err := lab.Save(home, nil, lab.Target{Name: "app", Dir: base, Run: []string{"jm-test-no-such-command"}, Build: []string{"go", "no-such-subcommand"}}); err != nil {
		t.Fatal(err)
	}
	for given, want := range map[string]string{"bob": "agent bob", "operator\nverdict: faster": "agent"} {
		text, _ := call(t, RoleAgent, "jm_lab_try", obj{"name": "app", "label": "x", "dir": variant, "agent": given})
		var r lab.Result
		if err := json.Unmarshal([]byte(text), &r); err != nil || r.Variant.By != want {
			t.Errorf("agent %q was recorded as %q, want %q (%v: %s)", given, r.Variant.By, want, err, text)
		}
	}
	if text, no := call(t, RoleAgent, "jm_lab_try", obj{"name": "app", "label": "y", "dir": filepath.Join(home, "lab"), "agent": "bob"}); !no {
		t.Errorf("a variant inside the home was tried: %s", text)
	}
}

// Errors often name a file. Over MCP none of them may say where the home is.
func TestErrorsDoNotSayWhereTheHomeIs(t *testing.T) {
	home := filepath.Join(t.TempDir(), "the-judges-home")
	t.Setenv("JM_HOME", home)
	t.Setenv("JM_WORK", filepath.Join(home, "exams"))
	try := func(when string) {
		t.Helper()
		for tool, args := range map[string]obj{
			"jm_status":      {},
			"jm_plan":        {"manifest": obj{"id": "t", "source": t.TempDir(), "split": "none", "command": []string{"x"}}},
			"jm_work_new":    {"name": "a"},
			"jm_lab_profile": {"name": "none"},
		} {
			text, no := call(t, RoleAgent, tool, args)
			if !no {
				t.Errorf("%s, %s: want an error, got %s", when, tool, text)
			}
			if strings.Contains(text, "the-judges-home") {
				t.Errorf("%s, %s: %s", when, tool, text)
			}
		}
	}
	try("no home yet")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policy.Path(home), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	try("damaged policy")
	// Reached through a link, the home has two names, and an error may use either.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(home, link); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	t.Setenv("JM_HOME", link)
	try("a linked home")
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{link, real} {
		if text := withoutHome("open " + filepath.Join(name, "keys") + ": denied"); strings.Contains(text, name) {
			t.Error(text)
		}
	}
}
