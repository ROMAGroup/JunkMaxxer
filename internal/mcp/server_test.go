package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// session feeds requests to Serve and returns the decoded response lines.
func session(t *testing.T, role Role, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := Serve(in, &out, role); err != nil {
		t.Fatal(err)
	}
	var resps []map[string]any
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("response is not JSON: %q", sc.Text())
		}
		resps = append(resps, m)
	}
	return resps
}

func toolNames(t *testing.T, resp map[string]any) []string {
	t.Helper()
	var names []string
	for _, tl := range resp["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	return names
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func TestHandshakeAndNotificationGetsNoReply(t *testing.T) {
	resps := session(t, RoleAgent,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
	)
	if len(resps) != 2 {
		t.Fatalf("got %d responses, want 2 (notification must not reply)", len(resps))
	}
	info := resps[0]["result"].(map[string]any)
	if info["protocolVersion"] != protocolVersion {
		t.Errorf("protocolVersion = %v", info["protocolVersion"])
	}
}

func TestAgentRoleCannotSeeGrading(t *testing.T) {
	resps := session(t, RoleAgent, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	names := toolNames(t, resps[0])
	for _, forbidden := range []string{"jm_grade", "jm_prepare", "jm_verify"} {
		if contains(names, forbidden) {
			t.Errorf("agent role lists %s; grading must be operator-only", forbidden)
		}
	}
	if !contains(names, "jm_status") {
		t.Error("agent role should still expose jm_status")
	}
}

func TestTaskToolsRespectRoles(t *testing.T) {
	agentNames := toolNames(t, session(t, RoleAgent, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)[0])
	for _, want := range []string{"jm_context", "jm_plan", "jm_queue_claim", "jm_msg_send", "jm_work_new"} {
		if !contains(agentNames, want) {
			t.Errorf("agent role missing %s", want)
		}
	}
	for _, forbidden := range []string{"jm_run", "jm_clean"} {
		if contains(agentNames, forbidden) {
			t.Errorf("agent role must not have %s: running tasks and deleting areas are operator-only", forbidden)
		}
	}
	opNames := toolNames(t, session(t, RoleOperator, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)[0])
	for _, want := range []string{"jm_run", "jm_clean"} {
		if !contains(opNames, want) {
			t.Errorf("operator role missing %s", want)
		}
	}
}

func TestOperatorRoleListsGrading(t *testing.T) {
	resps := session(t, RoleOperator, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if names := toolNames(t, resps[0]); !contains(names, "jm_grade") {
		t.Errorf("operator role missing jm_grade: %v", names)
	}
}

func TestAgentCannotCallGrade(t *testing.T) {
	resps := session(t, RoleAgent,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"jm_grade","arguments":{"run_id":"x"}}}`)
	if resps[0]["error"] == nil {
		t.Fatalf("calling jm_grade from the agent role must fail: %v", resps[0])
	}
}

func TestStatusCall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JM_HOME", home)
	writePolicyJSON(t, home, `{"ram_budget_mb":4096,"scratch_budget_gb":50}`)
	resps := session(t, RoleAgent,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"jm_status","arguments":{}}}`)
	result := resps[0]["result"].(map[string]any)
	if result["isError"] == true {
		t.Fatalf("jm_status failed: %v", result)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"parallel_jobs"`) {
		t.Errorf("status output missing parallel_jobs: %s", text)
	}
}

func TestContextCall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JM_HOME", home)
	writePolicyJSON(t, home, `{"ram_budget_mb":2048,"scratch_budget_gb":20,"protect":[],"device":{"storage_kind":"hdd","ram_total_mb":4096}}`)
	resps := session(t, RoleAgent,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"jm_context","arguments":{}}}`)
	result := resps[0]["result"].(map[string]any)
	if result["isError"] == true {
		t.Fatalf("jm_context failed: %v", result)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	for _, want := range []string{`"about"`, `"guidance_for_this_device"`, `"guidance_for_crappy_devices"`, `"root_cause_method"`, `"hdd"`} {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
			t.Errorf("context missing %s: %s", want, text)
		}
	}
}

func writePolicyJSON(t *testing.T, home, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, "policy.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSizeRefusesGradingHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JM_HOME", home)
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"jm_size","arguments":{"dir":"` +
		strings.ReplaceAll(home, `\`, `\\`) + `"}}}`
	resps := session(t, RoleAgent, req)
	result := resps[0]["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("jm_size must refuse the grading home, got %v", result)
	}
}

func TestBadJSONDoesNotEndSession(t *testing.T) {
	resps := session(t, RoleAgent, `{not json`, `{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	if len(resps) != 2 || resps[0]["error"] == nil || resps[1]["result"] == nil {
		t.Fatalf("parse error should be reported and the session should continue: %v", resps)
	}
}

func TestParseRole(t *testing.T) {
	if _, err := ParseRole("admin"); err == nil {
		t.Error("unknown role must be rejected")
	}
	if r, err := ParseRole("agent"); err != nil || r != RoleAgent {
		t.Errorf("ParseRole(agent) = %v, %v", r, err)
	}
}
