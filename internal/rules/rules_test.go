package rules

import (
	"bufio"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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
		case "chunks":
			got = Chunks(in[0], in[1])
		case "chunkLen":
			got = ChunkLen(in[0], in[1], in[2])
		case "chunkOK":
			got = b2n(ChunkOK(in[0], in[1], in[2], in[3], in[4] == 1))
		case "retry":
			got = Retry(in[0], in[1] == 1, in[2])
		case "installNext":
			got = InstallNext(in[0] == 1, in[1] == 1, in[2] == 1, in[3] == 1, in[4] == 1)
		case "sessionNext":
			got = SessionNext(in[0], in[1])
		case "remoteMay":
			got = b2n(RemoteMay(in[0] == 1, in[1] == 1, in[2] == 1))
		case "writeOK":
			got = b2n(WriteOK(in[0] == 1, in[1] == 1, in[2] == 1))
		case "remotePause":
			got = RemotePause(in[0])
		case "shareJobs":
			got = ShareJobs(in[0], in[1], in[2], in[3], in[4], in[5] == 1, in[6] == 1)
		case "shareMB":
			got = ShareMB(in[0], in[1], in[2])
		case "onceNext":
			got = OnceNext(in[0] == 1, in[1] == 1, in[2] == 1, in[3] == 1, in[4], in[5])
		case "onceKeep":
			got = b2n(OnceKeep(in[0] == 1, in[1] == 1))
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
	for _, f := range []string{"jobs", "admit", "clamp", "keep", "slow", "throttle", "leaseLive", "agentMayRun",
		"chunks", "chunkLen", "chunkOK", "retry", "installNext", "sessionNext",
		"remoteMay", "writeOK", "remotePause", "shareJobs", "shareMB", "onceNext", "onceKeep"} {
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

// The other end of a cable can claim any number at all.
func TestDeployEdges(t *testing.T) {
	const big = int64(1) << 62
	if Chunks(-1, 10) != 0 || Chunks(10, 0) != 0 {
		t.Error("Chunks of nothing is nothing")
	}
	for _, i := range []int64{-1, -big, 2, big} {
		if ChunkOK(100, 64, i, 64, true) || ChunkOK(100, 64, i, 0, true) || ChunkOK(100, 64, i, -5, true) {
			t.Errorf("chunk %d does not exist and must be refused", i)
		}
	}
	if s := SessionNext(-3, 99); s != SessClosed {
		t.Errorf("an unknown state and event gave %d, not closed", s)
	}
}

// A command line can ask for any number of jobs of any size: the product must not wrap around into
// a small or negative claim that everything fits beside.
func TestShareEdges(t *testing.T) {
	const big = int64(1) << 62
	if got := ShareMB(4096, big, big); got != 4096 {
		t.Errorf("a huge claim is %d MB, want the whole budget", got)
	}
	if got := ShareJobs(4096, 4096, big, big, big, true, true); got != 0 {
		t.Errorf("a huge ask beside a full ledger got %d jobs, want to wait", got)
	}
	if got := ShareJobs(big, 4096, 512, 8, 1, true, true); got != 0 {
		t.Errorf("an overfull ledger gave %d jobs", got)
	}
}

// A theorem about a function nothing calls protects nothing. That happened once: the ledger was
// proved about Admit while internal/chunk kept its own comparison.
func TestEveryRuleIsUsedByTheProgram(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	unused := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.IsExported() {
				unused[fn.Name.Name] = true
			}
		}
	}
	if len(unused) < 15 {
		t.Fatalf("only %d rules found", len(unused))
	}
	for _, dir := range []string{filepath.Join("..", "..", "internal"), filepath.Join("..", "..", "cmd")} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if s, ok := n.(*ast.SelectorExpr); ok {
					if x, ok := s.X.(*ast.Ident); ok && x.Name == "rules" {
						delete(unused, s.Sel.Name)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for name := range unused {
		t.Errorf("rules.%s is proved in Lean but no code calls it", name)
	}
}
