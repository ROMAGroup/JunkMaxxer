// Command mutate measures how tightly the Lean vectors hold the Go decision core. It breaks
// internal/rules in one small way at a time (a comparison, an operator, a constant, a condition)
// and runs the agreement test on each broken copy. A mutant that still passes is a place where the
// Go code could drift from what was proved without anybody noticing.
//
//	go run ./tools/mutate [-file deploy.go] [-j 4]
//
// Nothing in the repository is changed: the broken copies are given to the compiler with -overlay.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type mutant struct {
	file, where, what string
	key               string // function, change and which occurrence of it: stable when lines move
	src               []byte
}

// equivalent mutants compute the same answer for every input the function is specified for, so no
// test can catch them. Each needs its reason.
var equivalent = map[string]string{
	"Chunks <= -> < #1":      "0 bytes make (0+c-1)/c = 0 chunks anyway",
	"Keep > -> >= #1":        "before = 0 is refused by the second half: after*100 <= 0 is false for after > 0",
	"Slow > -> >= #1":        "baseline = 0 is refused by the second half: rate*100 < 0 is false",
	"Throttle 100 -> 101 #1": "the outer min(jobs, ...) already caps the result",
}

var swaps = map[token.Token]token.Token{
	token.LSS: token.LEQ, token.LEQ: token.LSS, token.GTR: token.GEQ, token.GEQ: token.GTR,
	token.EQL: token.NEQ, token.NEQ: token.EQL, token.LAND: token.LOR, token.LOR: token.LAND,
	token.ADD: token.SUB, token.SUB: token.ADD, token.MUL: token.ADD, token.QUO: token.MUL,
}

func mutants(path string) ([]mutant, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []mutant
	fnName, count := "", map[string]int{}
	add := func(pos token.Pos, what string) {
		k := fnName + " " + what
		count[k]++
		var b bytes.Buffer
		if format.Node(&b, fset, f) == nil {
			p := fset.Position(pos)
			out = append(out, mutant{path, fmt.Sprintf("%s:%d:%d", filepath.Base(path), p.Line, p.Column), what, fmt.Sprintf("%s #%d", k, count[k]), b.Bytes()})
		}
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		fnName = fn.Name.Name
		ast.Inspect(fn, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if to, ok := swaps[n.Op]; ok {
					was := n.Op
					n.Op = to
					add(n.OpPos, was.String()+" -> "+to.String())
					n.Op = was
				}
			case *ast.BasicLit:
				if v, err := strconv.Atoi(n.Value); err == nil {
					was := n.Value
					n.Value = strconv.Itoa(v + 1)
					add(n.Pos(), was+" -> "+n.Value)
					n.Value = was
				}
			case *ast.UnaryExpr:
				if n.Op == token.NOT {
					was := n.X
					n.X = &ast.UnaryExpr{Op: token.NOT, X: was}
					add(n.Pos(), "! dropped")
					n.X = was
				}
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && (id.Name == "min" || id.Name == "max") {
					was := id.Name
					id.Name = map[string]string{"min": "max", "max": "min"}[was]
					add(n.Pos(), was+" -> "+id.Name)
					id.Name = was
				}
			case *ast.ReturnStmt:
				// A named constant returned: another action or state than the proved one.
				if len(n.Results) == 1 {
					if id, ok := n.Results[0].(*ast.Ident); ok && (strings.HasPrefix(id.Name, "Inst") || strings.HasPrefix(id.Name, "Sess")) {
						n.Results[0] = &ast.BinaryExpr{X: id, Op: token.ADD, Y: &ast.BasicLit{Kind: token.INT, Value: "1"}}
						add(n.Pos(), id.Name+" -> "+id.Name+"+1")
						n.Results[0] = id
					}
				}
			}
			return true
		})
	}
	return out, nil
}

func main() {
	only := flag.String("file", "", "mutate only this file of internal/rules")
	j := flag.Int("j", 4, "mutants tested at the same time")
	flag.Parse()
	files, _ := filepath.Glob(filepath.Join("internal", "rules", "*.go"))
	var all []mutant
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || (*only != "" && filepath.Base(f) != *only) {
			continue
		}
		m, err := mutants(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, "mutate:", err)
			os.Exit(1)
		}
		all = append(all, m...)
	}
	if len(all) == 0 {
		fmt.Fprintln(os.Stderr, "mutate: nothing to mutate; run it from the repository root")
		os.Exit(1)
	}
	// A package whose tests fail anyway would "catch" every mutant.
	if out, err := exec.Command("go", "test", "-count=1", "-vet=off", "./internal/rules").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "mutate: the tests fail without any mutant, so nothing can be said:\n%s", out)
		os.Exit(1)
	}
	tmp, err := os.MkdirTemp("", "jm-mutate-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "mutate:", err)
		os.Exit(1)
	}
	verdict := make([]string, len(all))
	work := make(chan int)
	var wg sync.WaitGroup
	for range max(*j, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				verdict[i] = try(tmp, i, all[i])
			}
		}()
	}
	for i := range all {
		work <- i
	}
	close(work)
	wg.Wait()
	os.RemoveAll(tmp)
	survived, broken, same := 0, 0, 0
	for i, m := range all {
		switch verdict[i] {
		case "survived":
			if equivalent[m.key] != "" {
				same++
				continue
			}
			survived++
			fmt.Printf("SURVIVED  %s  %s\n", m.where, m.key)
		case "broken":
			broken++
		}
	}
	fmt.Printf("%d mutants: %d caught, %d survived, %d equivalent (reasons in the source), %d did not compile\n", len(all), len(all)-survived-broken-same, survived, same, broken)
	if survived > 0 {
		os.Exit(1)
	}
}

func try(tmp string, i int, m mutant) string {
	src := filepath.Join(tmp, fmt.Sprintf("m%d.go", i))
	over := filepath.Join(tmp, fmt.Sprintf("m%d.json", i))
	abs, _ := filepath.Abs(m.file)
	b, _ := json.Marshal(map[string]map[string]string{"Replace": {abs: src}})
	if os.WriteFile(src, m.src, 0o600) != nil || os.WriteFile(over, b, 0o600) != nil {
		return "broken"
	}
	out, err := exec.Command("go", "test", "-vet=off", "-overlay", over, "./internal/rules").CombinedOutput()
	switch {
	case err == nil:
		return "survived"
	case bytes.Contains(out, []byte("[build failed]")):
		return "broken"
	}
	return "caught"
}
