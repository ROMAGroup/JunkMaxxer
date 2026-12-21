package rules

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestVectors ties this package to the Lean definitions under proofs/: every vector there was
// computed from the Lean side, and the Go function must give the same answer. proofs/vectors.source
// says who computed the file: "lean" (lake exe vectors) or "transliteration" (the bootstrap, made
// by hand-translating the Lean definitions before Lean had been run on this machine).
func TestVectors(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "proofs", "vectors.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b2n := func(b bool) int64 {
		if b {
			return 1
		}
		return 0
	}
	seen := map[string]int{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		var v struct {
			F   string  `json:"f"`
			In  []int64 `json:"in"`
			Out int64   `json:"out"`
		}
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Fatalf("line %d: %v", n, err)
		}
		in := v.In
		var got int64
		switch v.F {
		case "jobs":
			got = Jobs(in[0], in[1], in[2])
		case "admit":
			got = b2n(Admit(in[0], in[1], in[2]))
		case "clamp":
			got = Clamp(in[0], in[1], in[2])
		case "keep":
			got = b2n(Keep(in[0], in[1], in[2]))
		case "slow":
			got = b2n(Slow(in[0], in[1], in[2]))
		case "throttle":
			got = Throttle(in[0], in[1])
		case "leaseLive":
			got = b2n(LeaseLive(in[0], in[1], in[2]))
		case "agentMayRun":
			got = b2n(AgentMayRun(in[0] == 1, in[1] == 1))
		default:
			t.Fatalf("line %d: no Go function is wired to %q", n, v.F)
		}
		if got != v.Out {
			t.Errorf("line %d: %s%v = %d in Go, %d in Lean", n, v.F, in, got, v.Out)
		}
		seen[v.F]++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"jobs", "admit", "clamp", "keep", "slow", "throttle", "leaseLive", "agentMayRun"} {
		if seen[f] == 0 {
			t.Errorf("no vectors for %s: the file was cut down", f)
		}
	}
}

// Negative and zero inputs never reach these functions from validated policy, but they must still
// behave: no panic, and the safe answer.
func TestEdges(t *testing.T) {
	if Jobs(-5, -100, 256) != 1 || Jobs(8, 1000, -1) != 7 || Jobs(0, 0, 0) != 1 {
		t.Error("Jobs must return at least 1 for any input")
	}
	if Throttle(-3, 50) != 1 || Throttle(10, -20) != 1 || Throttle(10, 1000) != 10 {
		t.Errorf("Throttle edges: %d %d %d", Throttle(-3, 50), Throttle(10, -20), Throttle(10, 1000))
	}
	if Keep(-10, -20, 5) {
		t.Error("Keep must refuse non-positive times")
	}
	if !Admit(5, 5, -1) || Admit(5, 5, 9) {
		t.Error("Admit: a non-positive budget is unenforced; over budget is refused")
	}
}
