package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/control"
)

func TestExtractJSON(t *testing.T) {
	got, err := ExtractJSON("Sure. {not json} here:\n```json\n{\"a\": {\"b\": 1}}\n``` done {\"c\":2}")
	if err != nil || string(got) != `{"a": {"b": 1}}` {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := ExtractJSON("no object here"); err == nil {
		t.Fatal("want an error")
	}
}

func TestUnwrapCLI(t *testing.T) {
	if s, err := unwrapCLI([]byte(`{"type":"result","result":"hello","is_error":false}`)); err != nil || s != "hello" {
		t.Fatalf("%q %v", s, err)
	}
	if _, err := unwrapCLI([]byte(`{"result":"not signed in","is_error":true}`)); err == nil {
		t.Fatal("an error envelope must be an error")
	}
	if s, err := unwrapCLI([]byte("plain text from another cli\n")); err != nil || s != "plain text from another cli" {
		t.Fatalf("%q %v", s, err)
	}
	if _, err := unwrapCLI(nil); err == nil {
		t.Fatal("empty output must be an error")
	}
}

func TestScrubbedDropsKeysAndNesting(t *testing.T) {
	out := scrubbed([]string{"PATH=/bin", "ANTHROPIC_API_KEY=k", "anthropic_auth_token=t", "CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "JM_HOME=/x", "HOME=/h"})
	if strings.Join(out, ",") != "PATH=/bin,HOME=/h" {
		t.Fatalf("%v", out)
	}
}

func TestAPIRequestShapeAndAnswer(t *testing.T) {
	var got map[string]any
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.Write([]byte(`{"stop_reason":"end_turn","content":[{"type":"thinking","thinking":""},{"type":"text","text":"{\"ok\":true}"}]}`))
	}))
	defer srv.Close()
	a := &api{key: "test-key", model: "claude-opus-5-5", url: srv.URL, http: srv.Client()}
	text, err := a.Ask(context.Background(), "sys", "hi")
	if err != nil || text != `{"ok":true}` {
		t.Fatalf("%q %v", text, err)
	}
	if hdr.Get("x-api-key") != "test-key" || hdr.Get("anthropic-version") == "" {
		t.Fatalf("headers: %v", hdr)
	}
	if got["model"] != "claude-opus-5-5" || got["system"] != "sys" || got["fallbacks"] != "default" {
		t.Fatalf("body: %v", got)
	}
	if _, has := got["tools"]; has {
		t.Fatal("the agent must be given no tools")
	}
}

func TestAPIErrors(t *testing.T) {
	status, body := 401, `{"error":{"type":"authentication_error","message":"bad key"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	a := &api{key: "k", model: "m", url: srv.URL, http: srv.Client()}
	if _, err := a.Ask(context.Background(), "", "x"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("%v", err)
	}
	status, body = 200, `{"stop_reason":"refusal","content":[]}`
	if _, err := a.Ask(context.Background(), "", "x"); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Fatalf("%v", err)
	}
}

func TestPlacePutsThePromptWhereTheCommandWantsIt(t *testing.T) {
	argv, stdin, err := place([]string{"tool", "-p", "{prompt}"}, "hello")
	if err != nil || strings.Join(argv, "|") != "tool|-p|hello" || stdin != "" {
		t.Fatalf("%v %q %v", argv, stdin, err)
	}
	argv, stdin, err = place([]string{"tool", "exec"}, "hello")
	if err != nil || strings.Join(argv, "|") != "tool|exec" || stdin != "hello" {
		t.Fatalf("%v %q %v", argv, stdin, err)
	}
	if _, _, err := place([]string{"tool", "{prompt}"}, strings.Repeat("x", maxArgPrompt+1)); err == nil {
		t.Fatal("a prompt too long for a command line must be refused, not truncated")
	}
}

func TestHarnessPresets(t *testing.T) {
	for _, name := range Harnesses() {
		argv, ok := Harness(name, "m1")
		if !ok || len(argv) < 2 || argv[0] != name || !strings.Contains(strings.Join(argv, " "), "m1") {
			t.Errorf("%s: %v %v", name, argv, ok)
		}
	}
	if _, ok := Harness("no-such-harness", ""); ok {
		t.Fatal("unknown harness")
	}
	explore := strings.Join(DefaultExploreCommand(""), " ")
	if !strings.Contains(explore, "--restricted") {
		t.Fatalf("the explore command must confine its file tools to the folder it starts in: %s", explore)
	}
	for _, tool := range []string{"Bash", "Write", "Edit"} {
		if strings.Contains(explore, tool) {
			t.Fatalf("the explore command must be read-only, but allows %s: %s", tool, explore)
		}
	}
}

func TestHTTPProviderShapeAndErrors(t *testing.T) {
	var got map[string]any
	var auth string
	status, body := 200, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"ok\":true}"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	cfg := control.Default().Agent
	cfg.Provider, cfg.URL, cfg.Model, cfg.APIKeyEnv = control.ProviderHTTP, srv.URL+"/v1/", "local-model", "MY_KEY"
	c, err := New(cfg, func(k string) string { return map[string]string{"MY_KEY": "secret"}[k] })
	if err != nil {
		t.Fatal(err)
	}
	text, err := c.Ask(context.Background(), "sys", "hi")
	if err != nil || text != `{"ok":true}` || auth != "Bearer secret" || got["model"] != "local-model" {
		t.Fatalf("%q %v auth=%q body=%v", text, err, auth, got)
	}
	msgs, _ := got["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("want a system and a user message: %v", got)
	}
	if _, has := got["tools"]; has {
		t.Fatal("the agent must be given no tools")
	}
	c, _ = New(cfg, func(string) string { return "" }) // a local server needs no key
	if _, err := c.Ask(context.Background(), "", "x"); err != nil || auth != "" {
		t.Fatalf("no key, no header: %v %q", err, auth)
	}
	body = `{"choices":[{"finish_reason":"length","message":{"content":"{\"cut"}}]}`
	if _, err := c.Ask(context.Background(), "", "x"); err == nil {
		t.Fatal("a truncated answer must be an error")
	}
	status, body = 500, `{"error":"boom"}`
	if _, err := c.Ask(context.Background(), "", "x"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("%v", err)
	}
}

type fake struct {
	answer string
	err    error
	calls  int
}

func (f *fake) Ask(context.Context, string, string) (string, error) {
	f.calls++
	return f.answer, f.err
}
func (f *fake) Describe() string { return "fake" }

func TestDailyLimitCountsFailuresToo(t *testing.T) {
	home := t.TempDir()
	cfg := control.Default().Agent
	cfg.MaxCallsPerDay = 2
	f := &fake{err: errors.New("boom")}
	for range 2 {
		if _, err := Ask(context.Background(), home, cfg, f, "test", "", "x"); err == nil {
			t.Fatal("want the provider's error")
		}
	}
	if _, err := Ask(context.Background(), home, cfg, f, "test", "", "x"); !errors.Is(err, ErrBudget) {
		t.Fatalf("third call must be refused by the limit, got %v", err)
	}
	if f.calls != 2 {
		t.Fatalf("provider called %d times, want 2", f.calls)
	}
	if n, _ := Recent(home, time.Now().Add(25*time.Hour)); n != 0 {
		t.Fatalf("calls older than 24h must not count, got %d", n)
	}
}

func TestNewRefusesMissingKeyAndCommand(t *testing.T) {
	cfg := control.Default().Agent
	cfg.Provider = control.ProviderAPI
	if _, err := New(cfg, func(string) string { return "" }); err == nil {
		t.Fatal("an empty key must be refused")
	}
	cfg.Provider, cfg.Command = control.ProviderSubscription, []string{"jm-no-such-agent-cli"}
	if _, err := New(cfg, os.Getenv); err == nil {
		t.Fatal("a command that is not installed must be refused")
	}
}

func TestPromptTextNeverRunsThroughACmdShim(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("cmd.exe only")
	}
	d := t.TempDir()
	shim, ran := filepath.Join(d, "tool.cmd"), filepath.Join(d, "ran.txt")
	if err := os.WriteFile(shim, []byte("@echo off\r\necho x>\""+ran+"\"\r\nmore\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := control.Default().Agent
	cfg.Provider, cfg.Command, cfg.TimeoutSec = control.ProviderCommand, []string{shim, "-p", "{prompt}"}, 60
	c, err := New(cfg, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Ask(context.Background(), "SYS", `named "&echo x`)
	if _, serr := os.Stat(ran); err == nil || serr == nil {
		t.Errorf("a batch file was given the prompt on its command line: %v", err)
	}
	cfg.Command = []string{shim}
	c, _ = New(cfg, os.Getenv)
	if out, err := c.Ask(context.Background(), "SYS", "SECOND LINE"); err != nil || !strings.Contains(out, "SECOND LINE") {
		t.Errorf("through stdin: %q %v", out, err)
	}
}

func TestExploreRunsInTheFolderItIsGiven(t *testing.T) {
	d := t.TempDir()
	c := &cli{argv: []string{os.Args[0]}, explore: []string{os.Args[0], "-test.run=^TestSayWhereProcess$", "say-where"}, timeout: time.Minute}
	out, err := c.Explore(context.Background(), d, "", "")
	real, _ := filepath.EvalSymlinks(d)
	if err != nil || !strings.Contains(out, filepath.Base(real)) {
		t.Errorf("%q %v", out, err)
	}
}

// TestSayWhereProcess is not a test: it is the command that the one above runs.
func TestSayWhereProcess(t *testing.T) {
	if os.Args[len(os.Args)-1] != "say-where" {
		return
	}
	d, _ := os.Getwd()
	d, _ = filepath.EvalSymlinks(d)
	fmt.Print("in ", d)
	os.Exit(0)
}

func TestHTTPErrorsCarryNoCredential(t *testing.T) {
	cfg := control.Default().Agent
	cfg.Provider, cfg.URL, cfg.Model, cfg.APIKeyEnv = control.ProviderHTTP, "http://uLEAK:pwLEAK@127.0.0.1:1/v1?k=qLEAK", "m", "K"
	c, err := New(cfg, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Ask(context.Background(), "", "x"); err == nil || strings.Contains(err.Error()+c.Describe(), "LEAK") {
		t.Errorf("%v / %s", err, c.Describe())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte("bad\x1b[8m key " + r.Header.Get("Authorization")))
	}))
	defer srv.Close()
	cfg.URL = srv.URL
	c, _ = New(cfg, func(string) string { return "keyLEAK" })
	if _, err := c.Ask(context.Background(), "", "x"); err == nil || strings.Contains(err.Error(), "LEAK") || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("%v", err)
	}
}

func TestAnEchoedAPIKeyIsNotInTheError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"type": "x", "message": "bad key " + r.Header.Get("x-api-key")}})
	}))
	defer srv.Close()
	a := &api{key: "keyLEAK", model: "m", url: srv.URL, http: srv.Client()}
	if _, err := a.Ask(context.Background(), "", "x"); err == nil || strings.Contains(err.Error(), "LEAK") {
		t.Errorf("%v", err)
	}
}

func TestTheEnvelopeSaysWhyACommandFailed(t *testing.T) {
	c := &cli{argv: []string{os.Args[0], "-test.run=^TestFailingAgentProcess$", "failing-agent"}, timeout: time.Minute}
	_, err := c.Ask(context.Background(), "", "x")
	if err == nil || !strings.Contains(err.Error(), "LIMIT-REACHED") || strings.Contains(err.Error(), "is_error") {
		t.Errorf("%v", err)
	}
}

// TestFailingAgentProcess is not a test: it is the command the test above runs.
func TestFailingAgentProcess(t *testing.T) {
	if os.Args[len(os.Args)-1] != "failing-agent" {
		return
	}
	os.Stdout.WriteString(`{"type":"result","is_error":true,"result":"LIMIT-REACHED"}`)
	os.Exit(1)
}

func TestTheServiceIsRefusedFirst(t *testing.T) {
	home, cfg := t.TempDir(), control.Default().Agent
	for limit, want := range map[int64]int{0: 0, 1: 1, 2: 1, 3: 2, 4: 2} {
		cfg.MaxCallsPerDay = limit
		home = t.TempDir()
		made := 0
		for range 6 {
			if _, err := AskInBackground(context.Background(), home, cfg, okClient{}, "evolve", "", ""); err == nil {
				made++
			} else if !errors.Is(err, ErrBudget) {
				t.Fatal(err)
			}
		}
		if made != want {
			t.Errorf("limit %d: the service made %d calls, want %d", limit, made, want)
		}
	}
}

type okClient struct{}

func (okClient) Ask(context.Context, string, string) (string, error) { return "ok", nil }
func (okClient) Describe() string                                    { return "ok" }

func TestExploringGetsTimeForManyTurns(t *testing.T) {
	c := &cli{explore: []string{os.Args[0], "-test.run=^TestAnsweringAgentProcess$", "answering-agent"}, timeout: time.Millisecond}
	if got, err := c.Explore(context.Background(), t.TempDir(), "", "x"); err != nil || got != "ANSWER" {
		t.Errorf("%q %v", got, err)
	}
}

// TestAnsweringAgentProcess is not a test: it is the command the test above runs.
func TestAnsweringAgentProcess(t *testing.T) {
	if os.Args[len(os.Args)-1] == "answering-agent" {
		os.Stdout.WriteString("ANSWER")
		os.Exit(0)
	}
}

func TestAPromptThatWasNeverSentIsNotACall(t *testing.T) {
	home, cfg := t.TempDir(), control.Default().Agent
	c := &cli{argv: []string{"tool", "{prompt}"}, timeout: time.Second}
	if _, err := Ask(context.Background(), home, cfg, c, "advise", "", strings.Repeat("x", maxArgPrompt+1)); err == nil {
		t.Fatal("a prompt too long for an argument was accepted")
	}
	if n, err := Recent(home, time.Now()); n != 0 || err != nil {
		t.Errorf("%d call(s) counted, %v", n, err)
	}
}
