package mcp

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/lab"
)

// TestFakeAgentProcess is not a test: it is the agent command the tests below configure. Run as
// that command, this test binary reads the prompt on stdin and prints an answer.
func TestFakeAgentProcess(t *testing.T) {
	if !slices.Contains(os.Args, "fake-agent") {
		return
	}
	prompt, _ := io.ReadAll(os.Stdin)
	if !strings.Contains(string(prompt), `"settings_the_lab_will_try"`) {
		fmt.Print("the prompt carried no context")
		os.Exit(0)
	}
	fmt.Print(`Advice follows. {"software": [{"title": "FAKE-AGENT-ITEM", "what": "Parse the index once.", "change": "Hoist the parse."}],
		"hardware": [{"title": "Preload", "what": "Swap the allocator.", "change": "Preload it.", "env": ["LD_PRELOAD=/tmp/x.so"]}]}`)
	os.Exit(0)
}

// adviseHome is a home with one lab target, "app", whose folder holds a marked source file.
func adviseHome(t *testing.T) (home, dir string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("JM_HOME", home)
	dir = filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"go.mod": "module app\n", "main.go": "package main // SOURCE-MARK\n", ".env": "KEY=ENV-MARK\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := lab.Save(home, nil, lab.Target{Name: "app", Dir: dir, Run: []string{"go", "test", "./..."}}); err != nil {
		t.Fatal(err)
	}
	return home, dir
}

func callText(t *testing.T, role Role, tool, args string) (text string, failed bool) {
	t.Helper()
	resp := session(t, role, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)[0]
	if resp["error"] != nil {
		b, _ := json.Marshal(resp["error"])
		return string(b), true
	}
	result := resp["result"].(map[string]any)
	return result["content"].([]any)[0].(map[string]any)["text"].(string), result["isError"] == true
}

func TestAdviseToolsRespectRoles(t *testing.T) {
	agentNames := toolNames(t, session(t, RoleAgent, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)[0])
	if !contains(agentNames, "jm_advise") {
		t.Error("agent role missing jm_advise: reading the advice is what the tool is for")
	}
	if contains(agentNames, "jm_advise_ask") {
		t.Error("agent role lists jm_advise_ask: spending the operator's model calls is operator-only")
	}
	if names := toolNames(t, session(t, RoleOperator, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)[0]); !contains(names, "jm_advise") || !contains(names, "jm_advise_ask") {
		t.Errorf("operator role missing an advise tool: %v", names)
	}
	adviseHome(t)
	if _, failed := callText(t, RoleAgent, "jm_advise_ask", `{"name":"app"}`); !failed {
		t.Error("the agent role called jm_advise_ask")
	}
}

func TestAdviseOverMCPGivesContextAndAdviceWithoutPathsOrACall(t *testing.T) {
	home, dir := adviseHome(t)
	// The agent is configured and on: jm_advise must still not call it.
	if err := control.Save(home, control.Control{Enabled: true, Agent: control.Agent{
		Enabled: true, Provider: control.ProviderCommand, MaxCallsPerDay: 5, TimeoutSec: 60,
		Command: []string{os.Args[0], "-test.run=^TestFakeAgentProcess$", "fake-agent"},
	}}); err != nil {
		t.Fatal(err)
	}
	text, failed := callText(t, RoleAgent, "jm_advise", `{"name":"app"}`)
	if failed {
		t.Fatalf("jm_advise failed: %s", text)
	}
	for _, want := range []string{`"context"`, `"advice"`, `"directive"`, `"settings_the_lab_will_try"`, `"by": "rules"`, `jm lab profile app`, `"Go"`} {
		if !strings.Contains(text, want) {
			t.Errorf("jm_advise lacks %s", want)
		}
	}
	for _, leak := range []string{home, dir, filepath.ToSlash(dir), strings.ReplaceAll(dir, `\`, `\\`), "SOURCE-MARK", "ENV-MARK", "FAKE-AGENT-ITEM"} {
		if strings.Contains(text, leak) {
			t.Errorf("jm_advise shows %q", leak)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "agent", "calls.jsonl")); err == nil {
		t.Error("jm_advise called the model")
	}
	// Source is shown only when asked for by name, and never a credentials file.
	text, _ = callText(t, RoleAgent, "jm_advise", `{"name":"app","include":["main.go",".env","../outside"]}`)
	if !strings.Contains(text, "SOURCE-MARK") || strings.Contains(text, "ENV-MARK") || strings.Count(text, "such files are never read")+strings.Count(text, "not a path inside") != 2 {
		t.Errorf("include: %s", text)
	}
	// An unknown target is an error that names no path.
	if text, failed = callText(t, RoleAgent, "jm_advise", `{"name":"nope"}`); !failed || strings.Contains(text, home) {
		t.Errorf("unknown target: failed=%v %s", failed, text)
	}
	if text, failed = callText(t, RoleAgent, "jm_advise", `{"name":"../x"}`); !failed || strings.Contains(text, home) {
		t.Errorf("bad name: failed=%v %s", failed, text)
	}
}

func TestAdviseAskRunsTheConfiguredAgentAndStoresWhatPasses(t *testing.T) {
	home, dir := adviseHome(t)
	// Switched off (the default): no call, and the answer says why.
	text, failed := callText(t, RoleOperator, "jm_advise_ask", `{"name":"app"}`)
	if failed || !strings.Contains(text, "switched off") || strings.Contains(text, "FAKE-AGENT-ITEM") {
		t.Fatalf("agent off: failed=%v %s", failed, text)
	}
	if err := control.Save(home, control.Control{Enabled: true, Agent: control.Agent{
		Enabled: true, Provider: control.ProviderCommand, MaxCallsPerDay: 5, TimeoutSec: 60,
		Command: []string{os.Args[0], "-test.run=^TestFakeAgentProcess$", "fake-agent"},
		// An explore command is configured, and must not be used from here: reading the program's
		// files with a model is for the operator at the keyboard (jm advise -explore).
		ExploreCommand: []string{os.Args[0], "-test.run=^TestNoSuchTest$"},
	}}); err != nil {
		t.Fatal(err)
	}
	text, failed = callText(t, RoleOperator, "jm_advise_ask", `{"name":"app"}`)
	if failed {
		t.Fatalf("jm_advise_ask failed: %s", text)
	}
	if !strings.Contains(text, "FAKE-AGENT-ITEM") || !strings.Contains(text, "agent (command") {
		t.Errorf("the agent's advice is missing: %s", text)
	}
	if strings.Contains(text, `"LD_PRELOAD=/tmp/x.so"`) || !strings.Contains(text, "will not be run") {
		t.Errorf("a setting off the list was carried: %s", text)
	}
	for _, leak := range []string{home, dir, strings.ReplaceAll(dir, `\`, `\\`)} {
		if strings.Contains(text, leak) {
			t.Errorf("jm_advise_ask shows %q", leak)
		}
	}
	ledger, err := os.ReadFile(filepath.Join(home, "agent", "calls.jsonl"))
	if err != nil || strings.Count(string(ledger), "\n") != 1 || !strings.Contains(string(ledger), `"advise"`) || strings.Contains(string(ledger), "explore") {
		t.Errorf("ledger: %v %s", err, ledger)
	}
	// What it stored is what any role now reads, with no further call.
	text, _ = callText(t, RoleAgent, "jm_advise", `{"name":"app"}`)
	if !strings.Contains(text, "FAKE-AGENT-ITEM") {
		t.Errorf("stored advice is not served: %s", text)
	}
	if after, _ := os.ReadFile(filepath.Join(home, "agent", "calls.jsonl")); len(after) != len(ledger) {
		t.Error("reading stored advice called the model again")
	}
}

func TestAdviseSendsExcerptsOnlyWhenAsked(t *testing.T) {
	adviseHome(t)
	if text, failed := callText(t, RoleAgent, "jm_advise", `{"name":"app"}`); failed || strings.Contains(text, "module app") {
		t.Errorf("excerpts without full: %s", text)
	}
	if text, failed := callText(t, RoleAgent, "jm_advise", `{"name":"app","full":true}`); failed || !strings.Contains(text, "module app") {
		t.Errorf("no excerpts with full: %s", text)
	}
}

func TestContextOverMCPHoldsTheSituation(t *testing.T) {
	home, _ := adviseHome(t)
	text, failed := callText(t, RoleAgent, "jm_context", `{}`)
	if failed || !strings.Contains(text, `"situation"`) || !strings.Contains(text, "does not read either") || strings.Contains(text, home) {
		t.Errorf("failed=%v %s", failed, text)
	}
}
