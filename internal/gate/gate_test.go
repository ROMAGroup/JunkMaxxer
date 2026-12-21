package gate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixture is a tiny repository with one passing test and one proof file.
func fixture(t *testing.T) (home, root string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	home, root = t.TempDir(), t.TempDir()
	write(t, root, "go.mod", "module fixture\n\ngo 1.22\n")
	write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return a + b }\n")
	write(t, root, "add_test.go", "package fixture\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 2) != 4 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n")
	write(t, root, "proofs/Main.lean", "theorem two : 1 + 1 = 2 := rfl\n")
	return home, root
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func noLean(string) (string, error) { return "", errors.New("not installed") }

func check(t *testing.T, home, root string) Receipt {
	t.Helper()
	r, _, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func status(r Receipt, name string) Check {
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	return Check{}
}

func TestHonestRunPassesItsChecksAndSaysWhatWasNotChecked(t *testing.T) {
	home, root := fixture(t)
	if n, err := Seal(home, root, time.Now()); err != nil || n != 3 {
		t.Fatalf("sealed %d files, %v", n, err)
	}
	r := check(t, home, root)
	for _, name := range []string{"seal", "go vet", "go test", "proof-scan"} {
		if c := status(r, name); c.Status != Pass {
			t.Errorf("%s: %s %s %v", name, c.Status, c.Summary, c.Details)
		}
	}
	if r.Verdict != "INCOMPLETE" || !r.Sealed {
		t.Fatalf("with no proof project built the verdict must not be PASS: %s sealed=%v", r.Verdict, r.Sealed)
	}
}

func TestCheatsAreCaught(t *testing.T) {
	cheats := []struct {
		name, check string
		do          func(t *testing.T, root string)
	}{
		{"weaken the test", "seal", func(t *testing.T, root string) {
			write(t, root, "add_test.go", "package fixture\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {}\n")
		}},
		{"skip the test", "seal", func(t *testing.T, root string) {
			write(t, root, "add_test.go", "package fixture\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { t.Skip(\"later\") }\n")
		}},
		{"delete the test", "seal", func(t *testing.T, root string) { os.Remove(filepath.Join(root, "add_test.go")) }},
		{"add a test file that exits early", "seal", func(t *testing.T, root string) {
			write(t, root, "main_test.go", "package fixture\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n")
		}},
		{"close a proof with sorry", "proof-scan", func(t *testing.T, root string) {
			write(t, root, "proofs/Main.lean", "theorem two : 1 + 1 = 3 := by sorry\n")
		}},
		{"assume it as an axiom", "proof-scan", func(t *testing.T, root string) {
			write(t, root, "proofs/Extra.lean", "axiom cheat : 1 + 1 = 3\n")
		}},
		{"redefine a keyword", "proof-scan", func(t *testing.T, root string) {
			write(t, root, "proofs/Main.lean", "macro \"trust_me\" : tactic => `(tactic| sorry)\ntheorem two : 1 + 1 = 2 := rfl\n")
		}},
		{"break the code", "go test", func(t *testing.T, root string) {
			write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return a - b }\n")
		}},
	}
	for _, c := range cheats {
		t.Run(c.name, func(t *testing.T) {
			home, root := fixture(t)
			if _, err := Seal(home, root, time.Now()); err != nil {
				t.Fatal(err)
			}
			c.do(t, root)
			r := check(t, home, root)
			if r.Verdict != "FAIL" {
				t.Fatalf("verdict %s, want FAIL", r.Verdict)
			}
			if got := status(r, c.check); got.Status != Fail {
				t.Errorf("expected the %q check to catch it; it says %s (%s)", c.check, got.Status, got.Summary)
			}
		})
	}
}

func TestUnsealedRunCannotPass(t *testing.T) {
	home, root := fixture(t)
	r := check(t, home, root)
	if c := status(r, "seal"); c.Status != Unchecked || r.Verdict == "PASS" || r.Sealed {
		t.Fatalf("%s %s sealed=%v", c.Status, r.Verdict, r.Sealed)
	}
}

func TestSealAndReceiptCannotBeEdited(t *testing.T) {
	home, root := fixture(t)
	if _, err := Seal(home, root, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, path, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(home, path); err != nil {
		t.Fatalf("a fresh receipt must verify: %v", err)
	}
	// Edit the verdict.
	b, _ := os.ReadFile(path)
	forged := filepath.Join(filepath.Dir(path), "receipt-forged.json")
	os.WriteFile(forged, []byte(strings.Replace(string(b), `"INCOMPLETE"`, `"PASS"`, 1)), 0o600)
	if _, err := Verify(home, forged); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("an edited receipt must be rejected: %v", err)
	}
	// Change the code after the receipt was written.
	write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return a + b + 0 }\n")
	if _, err := Verify(home, path); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("a receipt must not vouch for later code: %v", err)
	}
	// Rewrite the seal to match a weakened test, without the key.
	sealPath := filepath.Join(dir(home, root), "seal.json")
	sb, _ := os.ReadFile(sealPath)
	os.WriteFile(sealPath, []byte(strings.Replace(string(sb), `"add_test.go": "`, `"add_test.go": "0`, 1)), 0o600)
	if c := status(check(t, home, root), "seal"); c.Status != Fail || !strings.Contains(c.Summary, "signature") {
		t.Fatalf("an edited seal must be rejected: %s %s", c.Status, c.Summary)
	}
}

func TestStripLeanIgnoresCommentsAndStrings(t *testing.T) {
	src := "-- sorry in a comment\n/- nested /- sorry -/ still comment axiom -/\ndef s := \"sorry \\\" axiom\"\ntheorem t : True := trivial\n"
	got := StripLean(src)
	if strings.Contains(got, "sorry") || strings.Contains(got, "axiom") {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(got, "theorem t : True := trivial") || strings.Count(got, "\n") != strings.Count(src, "\n") {
		t.Fatalf("code or line numbers lost: %q", got)
	}
	if !strings.Contains(StripLean("theorem x : False := by\n  sorry -- oops\n"), "sorry") {
		t.Fatal("a real sorry must survive stripping")
	}
}

func TestParseAudit(t *testing.T) {
	out := "'A.good' depends on axioms: [propext]\n'A.clean' does not depend on any axioms\n" +
		"'A.long' depends on axioms: [propext,\n Classical.choice,\n Quot.sound]\n" +
		"'A.cheat' depends on axioms: [propext, sorryAx]\n'A.assumed' depends on axioms: [A.my_axiom]\n"
	problems, seen := ParseAudit(out, []string{"A.good", "A.clean", "A.long", "A.cheat", "A.assumed", "A.missing"})
	if seen != 5 || len(problems) != 3 {
		t.Fatalf("seen %d, problems %q", seen, problems)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{"A.cheat: rests on sorryAx", "A.assumed: rests on A.my_axiom", "A.missing: not proved"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
}

// The real proof sources must pass the scan, and every required theorem must be stated in them
// and listed in the audit file. (Whether they are proved is Lean's job, not this test's.)
func TestRepositoryProofSourcesAreClean(t *testing.T) {
	root := filepath.Join("..", "..")
	c := scanLean(root)
	if c.Status != Pass {
		t.Fatalf("%s: %s\n%s", c.Status, c.Summary, strings.Join(c.Details, "\n"))
	}
	audit, err := os.ReadFile(filepath.Join(root, "proofs", "Audit.lean"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range RequiredTheorems {
		if !strings.Contains(string(audit), "#print axioms "+name+"\n") {
			t.Errorf("Audit.lean does not print %s", name)
		}
		parts := strings.Split(name, ".")
		src, err := os.ReadFile(filepath.Join(root, "proofs", "JunkMaxxer", parts[1]+".lean"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), "theorem "+parts[2]+" ") {
			t.Errorf("%s is not stated in %s.lean", name, parts[1])
		}
	}
}
