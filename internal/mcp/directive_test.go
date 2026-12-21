package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"junkmaxxer/internal/directive"
)

func TestHandshakeCarriesDirective(t *testing.T) {
	for _, role := range []Role{RoleAgent, RoleOperator} {
		resps := session(t, role, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
		got, _ := resps[0]["result"].(map[string]any)["instructions"].(string)
		if !strings.Contains(got, directive.Text) || !strings.Contains(got, directive.Hash()) {
			t.Fatalf("%s: initialize instructions lack the directive: %q", role, got)
		}
	}
}

func TestAgentGetsDirectiveAndEnvButNoExec(t *testing.T) {
	resps := session(t, RoleAgent, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	names := toolNames(t, resps[0])
	for _, want := range []string{"jm_directive", "jm_env", "jm_cache"} {
		if !contains(names, want) {
			t.Errorf("agent role missing %s", want)
		}
	}
	if contains(names, "jm_exec") {
		t.Error("agent role must not run arbitrary commands over MCP")
	}
	if names[0] != "jm_directive" {
		t.Errorf("first tool is %s; the directive should be listed first", names[0])
	}
}

func TestDirectiveAndEnvTools(t *testing.T) {
	t.Setenv("JM_HOME", t.TempDir()) // no policy: env must fall back to 1 job, not guess
	resps := session(t, RoleAgent,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"jm_directive","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"jm_env","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"jm_env","arguments":{"jobs":-1}}}`,
	)
	text := func(i int) (string, bool) {
		r := resps[i]["result"].(map[string]any)
		return r["content"].([]any)[0].(map[string]any)["text"].(string), r["isError"].(bool)
	}
	var d directive.Info
	s, isErr := text(0)
	if isErr || json.Unmarshal([]byte(s), &d) != nil || d.Text != directive.Text {
		t.Fatalf("jm_directive: %s", s)
	}
	var env struct {
		Jobs   int    `json:"jobs"`
		Source string `json:"source"`
	}
	s, isErr = text(1)
	if isErr || json.Unmarshal([]byte(s), &env) != nil || env.Jobs != 1 || env.Source != "default" {
		t.Fatalf("jm_env without policy: %s", s)
	}
	if _, isErr = text(2); !isErr {
		t.Fatal("negative jobs accepted")
	}
}

func TestServerSurvivesOversizedAndNonObjectMessages(t *testing.T) {
	huge := `{"jsonrpc":"2.0","id":1,"method":"ping","params":"` + strings.Repeat("x", maxMessageBytes) + `"}`
	resps := session(t, RoleAgent,
		huge,
		`[{"jsonrpc":"2.0","id":2,"method":"ping"}]`,
		`{not json`,
		`{"jsonrpc":"2.0","id":3,"method":"ping"}`,
	)
	if len(resps) != 4 {
		t.Fatalf("got %d responses, want 4: the server must answer every message and keep serving", len(resps))
	}
	code := func(i int) float64 { return resps[i]["error"].(map[string]any)["code"].(float64) }
	if code(0) != errInvalidRequest || code(1) != errInvalidRequest || code(2) != errParse {
		t.Fatalf("error codes %v %v %v", code(0), code(1), code(2))
	}
	if resps[3]["error"] != nil || resps[3]["id"].(float64) != 3 {
		t.Fatalf("a valid request after bad ones must still be served: %v", resps[3])
	}
}

func TestHomePathIsWithheldOverMCP(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JM_HOME", home)
	resps := session(t, RoleAgent,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"jm_context","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"jm_env","arguments":{}}}`,
	)
	for i, r := range resps {
		text := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		var decoded any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			t.Fatal(err)
		}
		plain, _ := json.Marshal(decoded) // undo JSON escaping of path separators before searching
		if strings.Contains(string(plain), strings.ReplaceAll(home, `\`, `\\`)) || strings.Contains(text, home) {
			t.Errorf("response %d hands the agent the home path", i)
		}
	}
}
