package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/control"
)

// TestAgentCLIHelper is not a test of anything: it is the stand-in agent command that the tests
// below start. It reports what it was given.
func TestAgentCLIHelper(t *testing.T) {
	switch os.Getenv("AGENT_TEST_HELPER") {
	case "report":
		wd, _ := os.Getwd()
		ents, _ := os.ReadDir(".")
		in, _ := io.ReadAll(os.Stdin)
		b, _ := json.Marshal(map[string]any{"env": os.Environ(), "dir": wd, "files": len(ents), "stdin": string(in)})
		os.Stdout.Write(b)
		os.Exit(0)
	case "flood":
		os.Stdout.WriteString(strings.Repeat("x", 3<<20))
		os.Exit(0)
	}
}

func helperClient(t *testing.T, mode string) Client {
	t.Helper()
	t.Setenv("AGENT_TEST_HELPER", mode)
	cfg := control.Default().Agent
	cfg.Command = []string{os.Args[0], "-test.run=^TestAgentCLIHelper$"}
	c, err := New(cfg, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The agent program gets the question and nothing else of this machine: no key, no word of where
// the signing key lives, and an empty folder instead of the one the service runs in.
func TestTheAgentCommandSeesNoSecretsAndNoProject(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "fake-key-for-this-test")
	t.Setenv("JM_HOME", "/fake/judges-home")
	text, err := helperClient(t, "report").Ask(context.Background(), "sys", "question")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Env        []string
		Dir, Stdin string
		Files      int
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	if got.Stdin != "sys\n\nquestion" {
		t.Fatalf("stdin %q", got.Stdin)
	}
	for _, kv := range got.Env {
		if strings.Contains(kv, "fake-key-for-this-test") || strings.Contains(kv, "judges-home") {
			t.Errorf("the agent command was handed %s", kv)
		}
	}
	if wd, _ := os.Getwd(); got.Dir == wd || got.Files != 0 {
		t.Errorf("the agent command ran in %s with %d files, want an empty folder of its own", got.Dir, got.Files)
	}
}

func TestAgentAnswersAreBounded(t *testing.T) {
	text, err := helperClient(t, "flood").Ask(context.Background(), "", "x")
	if err != nil || len(text) != 1<<20 {
		t.Fatalf("%d bytes kept of a 3 MB answer, want 1 MB (%v)", len(text), err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"stop_reason":"end_turn","content":[{"type":"text","text":"`+strings.Repeat("x", 5<<20)+`"}]}`)
	}))
	defer srv.Close()
	a := &api{key: "k", model: "m", url: srv.URL, http: srv.Client()}
	if text, err := a.Ask(context.Background(), "", "x"); err == nil {
		t.Fatalf("a reply over the limit was read in full (%d bytes)", len(text))
	}
}

// The built-in command switches every tool off: a model that can run commands is no advisor.
func TestTheDefaultAgentHasNoTools(t *testing.T) {
	argv := DefaultCommand("some-model")
	i := slices.Index(argv, "--tools")
	if i < 0 || i+1 >= len(argv) || argv[i+1] != "" || !slices.Contains(argv, "--strict-mcp-config") {
		t.Fatalf("%q", argv)
	}
}

func TestTheAPIKeyIsNotInErrorsOrTheLedger(t *testing.T) {
	const key = "fake-key-for-this-test"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"type":"authentication_error","message":"bad key"}}`)
	}))
	defer srv.Close()
	home := t.TempDir()
	a := &api{key: key, model: "m", url: srv.URL, http: srv.Client()}
	_, err := Ask(context.Background(), home, control.Default().Agent, a, "test", "", "x")
	if err == nil {
		t.Fatal("want the 401")
	}
	ledger, rerr := os.ReadFile(ledgerPath(home))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if strings.Contains(err.Error(), key) || strings.Contains(string(ledger), key) || strings.Contains(a.Describe(), key) {
		t.Fatalf("the key leaked: %v\n%s", err, ledger)
	}
}

// Without a readable count of past calls there is no telling whether the limit is used up.
func TestAnUnreadableLedgerStopsCalls(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(ledgerPath(home), 0o700); err != nil { // a folder where the file should be
		t.Fatal(err)
	}
	f := &fake{answer: "{}"}
	if _, err := Ask(context.Background(), home, control.Default().Agent, f, "test", "", "x"); err == nil || f.calls != 0 {
		t.Fatalf("%d calls made, %v", f.calls, err)
	}
	if _, err := Recent(home, time.Now()); err == nil {
		t.Fatal("an unreadable ledger must not count as zero calls")
	}
}
