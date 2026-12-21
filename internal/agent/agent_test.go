package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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
