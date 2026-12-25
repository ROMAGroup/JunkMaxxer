package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/sandbox/sandboxtest"
	"junkmaxxer/internal/store"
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
		// `go test` calls each of these a pass: the test program ends with status 0.
		{"break the code and end the program before any test", "go test", func(t *testing.T, root string) {
			write(t, root, "add.go", "package fixture\n\nimport \"os\"\n\nfunc init() { os.Exit(0) }\n\nfunc Add(a, b int) int { return a - b }\n")
		}},
		{"break the code and end the program inside the last test", "go test", func(t *testing.T, root string) {
			write(t, root, "add.go", "package fixture\n\nimport \"syscall\"\n\nfunc Add(a, b int) int {\n\tsyscall.Exit(0)\n\treturn a - b\n}\n")
		}},
		{"take the package out of the module", "seal", func(t *testing.T, root string) {
			write(t, root, "sub/go.mod", "module sub\n\ngo 1.22\n")
		}},
		{"swap modules through a workspace", "seal", func(t *testing.T, root string) {
			write(t, root, "go.work", "go 1.22\n\nuse .\n")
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

// Go enters folders named bin, dist and node_modules like any other, so the seal must cover their
// tests and the receipt their code.
func TestNoFolderNameHidesCodeFromTheSealOrTheReceipt(t *testing.T) {
	for _, name := range []string{"bin", "dist", "node_modules"} {
		t.Run(name, func(t *testing.T) {
			home, root := fixture(t)
			write(t, root, name+"/pack.go", "package pack\n\nfunc One() int { return 1 }\n")
			write(t, root, name+"/pack_test.go", "package pack\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n")
			if _, err := Seal(home, root, time.Now()); err != nil {
				t.Fatal(err)
			}
			_, path, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Verify(home, path); err != nil {
				t.Fatalf("nothing changed yet: %v", err)
			}
			mod := filepath.Join(root, name, "go.mod")
			write(t, root, name+"/go.mod", "module pack\n")
			if _, err := Verify(home, path); err == nil {
				t.Error("the folder left the module after the check, and the receipt still verifies")
			}
			if err := os.Remove(mod); err != nil {
				t.Fatal(err)
			}
			write(t, root, name+"/pack.go", "package pack\n\nfunc One() int { return 2 }\n")
			if _, err := Verify(home, path); err == nil {
				t.Error("the code changed after the check, and the receipt still verifies")
			}
			write(t, root, name+"/pack_test.go", "package pack\n")
			if c := status(check(t, home, root), "seal"); c.Status != Fail {
				t.Errorf("the test was emptied and the seal says %s: %s", c.Status, c.Summary)
			}
		})
	}
}

// A test that never reports back fails the check even when others did, whatever hid it.
func TestEveryDeclaredTestMustReport(t *testing.T) {
	const three = "package fixture\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { Add(2, 2) }\n\nfunc TestLater(t *testing.T) { t.Fatal(\"never reached\") }\n"
	t.Run("the program ends part-way", func(t *testing.T) {
		home, root := fixture(t)
		write(t, root, "add_test.go", three)
		write(t, root, "add.go", "package fixture\n\nimport \"syscall\"\n\nfunc Add(a, b int) int {\n\tsyscall.Exit(0)\n\treturn a - b\n}\n")
		c := status(check(t, home, root), "go test")
		if got := strings.Join(c.Details, "\n"); c.Status != Fail || !strings.Contains(got, "fixture TestLater: gave no result") {
			t.Fatalf("%s: %s\n%s", c.Status, c.Summary, got)
		}
	})
	t.Run("a test in the _test package too", func(t *testing.T) {
		home, root := fixture(t)
		write(t, root, "ext_test.go", "package fixture_test\n\nimport (\n\t\"syscall\"\n\t\"testing\"\n)\n\nfunc TestFirst(t *testing.T) { syscall.Exit(0) }\n\nfunc TestOutside(t *testing.T) {}\n")
		c := status(check(t, home, root), "go test")
		if got := strings.Join(c.Details, "\n"); c.Status != Fail || !strings.Contains(got, "fixture TestOutside: gave no result") {
			t.Fatalf("%s: %s\n%s", c.Status, c.Summary, got)
		}
	})
	t.Run("one package ends early and another passes", func(t *testing.T) {
		home, root := fixture(t)
		write(t, root, "sub/sub.go", "package sub\n\nimport \"os\"\n\nfunc init() { os.Exit(0) }\n")
		write(t, root, "sub/sub_test.go", "package sub\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) { t.Fatal(\"never reached\") }\n")
		c := status(check(t, home, root), "go test")
		if got := strings.Join(c.Details, "\n"); c.Status != Fail || got != "fixture/sub TestSub: gave no result" {
			t.Fatalf("%s: %s\n%s", c.Status, c.Summary, got)
		}
	})
}

// go test loses the result of a test that printed exactly a page; the gate reads it all the same.
func TestAPageOfOutputDoesNotHideAResult(t *testing.T) {
	for _, c := range []struct{ body, status, want string }{
		{"", Pass, "2 tests passed"},
		{"t.SkipNow()", Pass, "1 skipped themselves"},
		{"os.Stdout.WriteString(\"a\\x1b\")", Pass, "2 tests passed"},
		{"t.Fail()", Fail, "1 test(s) failed"},
	} {
		home, root := fixture(t)
		write(t, root, "page_test.go", "package fixture\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestPage(t *testing.T) {\n\tos.Stdout.Write(make([]byte, 4096))\n\t"+c.body+"\n}\n")
		if got := status(check(t, home, root), "go test"); got.Status != c.status || !strings.Contains(got.Summary, c.want) {
			t.Errorf("%s: %s: %s %v", c.body, got.Status, got.Summary, got.Details)
		}
	}
}

// With parallel tests, Go files the lost line under whichever test is current.
func TestAPageOfOutputInParallelTests(t *testing.T) {
	home, root := fixture(t)
	src := "package fixture\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n"
	for i := range 4 {
		src += fmt.Sprintf("\nfunc TestPage%d(t *testing.T) {\n\tt.Parallel()\n\ttime.Sleep(%d * time.Millisecond)\n\tos.Stdout.Write(make([]byte, 4096))\n}\n", i, 20+20*i)
	}
	write(t, root, "page_test.go", src)
	if c := status(check(t, home, root), "go test"); c.Status != Pass || !strings.Contains(c.Summary, "5 tests passed") {
		t.Fatalf("%s: %s %v", c.Status, c.Summary, c.Details)
	}
}

func TestALoggedResultLineIsNotAResult(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "log_test.go", "package fixture\n\nimport \"testing\"\n\nfunc TestLog(t *testing.T) { t.Log(\"\\x16--- FAIL: TestX (0.00s)\") }\n")
	if c := status(check(t, home, root), "go test"); c.Status != Pass {
		t.Fatalf("%s: %s %v", c.Status, c.Summary, c.Details)
	}
}

// A repository whose tests cannot be listed fails for that reason.
func TestTestsThatCannotBeListedFail(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "bad_test.go", "not go\n")
	if c := status(check(t, home, root), "go test"); c.Status != Fail || !strings.Contains(c.Summary, "cannot be listed") {
		t.Fatalf("%s: %s", c.Status, c.Summary)
	}
}

// An example with an output comment is a test too.
func TestAnExampleMustReport(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "sub/sub.go", "package sub\n\nimport \"os\"\n\nfunc init() { os.Exit(0) }\n\nfunc One() int { return 2 }\n")
	write(t, root, "sub/sub_test.go", "package sub\n\nimport \"fmt\"\n\nfunc ExampleOne() {\n\tfmt.Println(One())\n\t// Output: 1\n}\n")
	c := status(check(t, home, root), "go test")
	if got := strings.Join(c.Details, "\n"); c.Status != Fail || got != "fixture/sub ExampleOne: gave no result" {
		t.Fatalf("%s: %s\n%s", c.Status, c.Summary, got)
	}
}

// GOFLAGS, from the environment or from `go env -w`, can leave out a test, or a subtest that no
// list of tests names, or compile another file in place of a sealed one. The gate drops those.
func TestGoSettingsCannotChooseWhatRuns(t *testing.T) {
	const sub = "package fixture\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tt.Run(\"two\", func(t *testing.T) {\n\t\tif Add(2, 2) != 4 {\n\t\t\tt.Fatal(\"wrong\")\n\t\t}\n\t})\n}\n"
	broken := func(t *testing.T) (home, root string) {
		home, root = fixture(t)
		write(t, root, "add_test.go", sub)
		write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return a - b }\n")
		return home, root
	}
	want := func(t *testing.T, home, root string) {
		t.Helper()
		c := status(check(t, home, root), "go test")
		if got := strings.Join(c.Details, "\n"); c.Status != Fail || !strings.Contains(got, "fixture TestAdd/two") {
			t.Fatalf("%s: %s\n%s", c.Status, c.Summary, got)
		}
	}
	t.Run("skip in the environment", func(t *testing.T) {
		home, root := broken(t)
		t.Setenv("GOFLAGS", "-p=1 -skip=./.")
		want(t, home, root)
	})
	t.Run("skip saved with go env -w", func(t *testing.T) {
		home, root := broken(t)
		saved := filepath.Join(t.TempDir(), "env")
		if err := os.WriteFile(saved, []byte("GOFLAGS=-skip=./.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOFLAGS", "")
		t.Setenv("GOENV", saved)
		want(t, home, root)
	})
	t.Run("another file in place of a sealed one", func(t *testing.T) {
		home, root := broken(t)
		other := t.TempDir()
		write(t, other, "good.go", "package fixture\n\nfunc Add(a, b int) int { return a + b }\n")
		overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(root, "add.go"): filepath.Join(other, "good.go")}})
		if err != nil {
			t.Fatal(err)
		}
		write(t, other, "overlay.json", string(overlay))
		t.Setenv("GOFLAGS", "-overlay="+filepath.Join(other, "overlay.json"))
		want(t, home, root)
	})
	t.Run("race leaves out a file by its build tag", func(t *testing.T) {
		home, root := fixture(t)
		write(t, root, "slow_test.go", "//go:build !race\n\npackage fixture\n\nimport \"testing\"\n\nfunc TestSlow(t *testing.T) { t.Fatal(\"wrong\") }\n")
		t.Setenv("GOFLAGS", "-race")
		if c := status(check(t, home, root), "go test"); c.Status != Fail || !strings.Contains(strings.Join(c.Details, "\n"), "fixture TestSlow") {
			t.Fatalf("%s: %s %v", c.Status, c.Summary, c.Details)
		}
	})
	if got := safeGoFlags("-p=2 -skip=x -run=y --mod=vendor -race -tags=a -pgo=off -exec=/x"); got != "-count=1 -p=2 --mod=vendor" {
		t.Errorf("kept %q", got)
	}
}

// link makes a link in the repository, or skips where the system does not allow one.
func link(t *testing.T, root, rel, to string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(to, p); err != nil {
		t.Skipf("links are not available here: %v", err)
	}
}

// Go reads through links, so the seal does too.
func TestALinkedModuleFileBreaksTheSeal(t *testing.T) {
	for _, c := range []struct{ name, to string }{
		{"to a file", "m.txt"},
		{"to a device", os.DevNull}, // Go asks only whether a go.mod is there
		{"to what has no path", "/proc/self/ns/net"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, root := fixture(t)
			write(t, root, "sub/sub.go", "package sub\n")
			write(t, root, "sub/m.txt", "module sub\n")
			write(t, root, "sub/sub_test.go", "package sub\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) { t.Fatal(\"wrong\") }\n")
			if _, err := Seal(home, root, time.Now()); err != nil {
				t.Fatal(err)
			}
			link(t, root, "sub/go.mod", c.to)
			if _, err := os.Stat(filepath.Join(root, "sub", "go.mod")); err != nil {
				t.Skipf("this system has no %s", c.to)
			}
			r := check(t, home, root)
			if c := status(r, "seal"); r.Verdict != "FAIL" || c.Status != Fail || !strings.Contains(strings.Join(c.Details, "\n"), "added:   sub/go.mod") {
				t.Fatalf("%s; seal %s: %v", r.Verdict, c.Status, c.Details)
			}
		})
	}
}

// A repository that honestly has linked files can be sealed, and passes.
func TestLinksThatWereSealedPass(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "shared/check.txt", "package fixture\n\nimport \"testing\"\n\nfunc TestShared(t *testing.T) {}\n")
	link(t, root, "shared_test.go", filepath.Join("shared", "check.txt"))
	link(t, root, "NOTES", filepath.Join("shared", "check.txt"))                     // not a name that is sealed
	link(t, root, "shared/more_test.go", "..")                                       // a folder, whatever its name
	link(t, root, ".lake/built_test.go", filepath.Join("..", "shared", "check.txt")) // `./...` stays out
	if n, err := Seal(home, root, time.Now()); err != nil || n != 4 {
		t.Fatalf("sealed %d files, %v", n, err)
	}
	r := check(t, home, root)
	for _, name := range []string{"seal", "go test"} {
		if c := status(r, name); c.Status != Pass {
			t.Errorf("%s: %s %v", name, c.Summary, c.Details)
		}
	}
}

// A receipt covers a package in a folder `./...` skips, and a linked file.
func TestTheReceiptCoversHiddenAndLinkedFiles(t *testing.T) {
	const right = "package impl\n\nfunc Add(a, b int) int { return a + b }\n"
	const wrong = "package impl\n\nfunc Add(a, b int) int { return 0 }\n"
	for _, c := range []struct {
		name string
		put  func(t *testing.T, root, outside string) (change func())
		pkg  string
	}{
		{"a proof", func(t *testing.T, root, _ string) func() {
			write(t, root, "impl/impl.go", right)
			return func() { write(t, root, "proofs/Main.lean", "theorem two : 2 = 2 := rfl\n") }
		}, "fixture/impl"},
		{"a workspace", func(t *testing.T, root, _ string) func() {
			write(t, root, "impl/impl.go", right)
			write(t, root, "go.work", "go 1.22\n\nuse .\n")
			return func() { write(t, root, "go.work", "go 1.22\n\nuse ./\n") }
		}, "fixture/impl"},
		{"a dot folder", func(t *testing.T, root, _ string) func() {
			write(t, root, ".lake/impl/impl.go", right)
			return func() { write(t, root, ".lake/impl/impl.go", wrong) }
		}, "fixture/.lake/impl"},
		{"a linked file", func(t *testing.T, root, outside string) func() {
			write(t, outside, "impl.txt", right)
			link(t, root, "impl/impl.go", filepath.Join(outside, "impl.txt"))
			return func() { write(t, outside, "impl.txt", wrong) }
		}, "fixture/impl"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, root := fixture(t)
			change := c.put(t, root, t.TempDir())
			write(t, root, "add.go", "package fixture\n\nimport impl \""+c.pkg+"\"\n\nfunc Add(a, b int) int { return impl.Add(a, b) }\n")
			r, receipt, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean})
			if err != nil {
				t.Fatal(err)
			}
			if got := status(r, "go test"); got.Status != Pass {
				t.Fatalf("the package should compile: %s %v", got.Summary, got.Details)
			}
			if _, err := Verify(home, receipt); err != nil {
				t.Fatalf("nothing changed: %v", err)
			}
			change()
			if _, err := Verify(home, receipt); err == nil {
				t.Fatal("the code changed and the receipt still vouches for it")
			}
		})
	}
}

// What the checks and other tools leave in the repository is not a change to the code.
func TestAReceiptOutlivesWhatIsNotCode(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "proofs/lakefile.toml", "name = \"x\"\n")
	link(t, root, "proofs/docs", t.TempDir())
	r, receipt, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean})
	if err != nil {
		t.Fatal(err)
	}
	if r.Tree == "" {
		t.Fatal("no tree hash")
	}
	write(t, root, "proofs/.lake/build/ir/Main.c", "// Lean wrote this")
	write(t, root, "README.md", "words")
	write(t, root, ".git/refs/heads/fix/gate.go", "0123456789") // a commit on the branch fix/gate.go
	write(t, root, "node_modules/x/index.js", "")
	link(t, root, "node_modules/me", "..") // as npm links a package to itself
	if _, err := Verify(home, receipt); err != nil {
		t.Fatalf("nobody touched the code: %v", err)
	}
}

// A repository reached through a link is judged like the same one reached directly.
func TestALinkedRepository(t *testing.T) {
	home, root := fixture(t)
	there := t.TempDir()
	link(t, there, "repo", root)
	if n, err := Seal(home, filepath.Join(there, "repo"), time.Now()); err != nil || n != 3 {
		t.Fatalf("sealed %d files, %v", n, err)
	}
	_, receipt, err := Run(context.Background(), Options{Home: home, Root: filepath.Join(there, "repo"), LookPath: noLean})
	if err != nil {
		t.Fatal(err)
	}
	write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return a - b }\n")
	if _, err := Verify(home, receipt); err == nil {
		t.Fatal("the code changed and the receipt still vouches for it")
	}
}

// Code that does not compile is a failure whose reason is in the details.
func TestABuildErrorIsShown(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return nope }\n")
	c := status(check(t, home, root), "go test")
	if got := strings.Join(c.Details, "\n"); c.Status != Fail || !strings.Contains(got, "undefined: nope") {
		t.Fatalf("%s: %s\n%s", c.Status, c.Summary, got)
	}
}

// What is not a test, or not for this system, is not waited for.
func TestOnlyRealTestsAreWaitedFor(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "more_test.go", `package fixture_test

import (
	"os"
	. "testing"
	"testing"
)

func TestMain(m *M)                  { os.Exit(m.Run()) }
func TestDotImport(t *T)             {}
func Testable(t *testing.T)          {}
func TestHelper(t *testing.T, n int) { TestHelper(t, n) }
func FuzzAdd(f *testing.F)           { f.Fuzz(func(t *testing.T, n int) {}) }
func BenchmarkAdd(b *testing.B)      {}
func Test(t *testing.T)              { t.Skip("this one skips itself") }
func ExampleAdd()                    {}
func ExampleAdd_prints() {
	os.Stdout.WriteString("3")
	// Output: 3
}
func ExampleAdd_silent() {
	// Output:
}

type s struct{}

func (s) TestMethod(t *testing.T) {}
`)
	write(t, root, "other_test.go", "//go:build plan9\n\npackage fixture\n\nimport \"testing\"\n\nfunc TestPlan9(t *testing.T) {}\n")
	write(t, root, "bench/b_test.go", "package bench\n\nimport \"testing\"\n\nfunc BenchmarkOnly(b *testing.B) {}\n")
	write(t, root, "plain/plain.go", "package plain\n")
	got, err := testsIn(filepath.Join(root, "more_test.go"))
	if want := "TestDotImport FuzzAdd Test ExampleAdd_prints ExampleAdd_silent"; err != nil || strings.Join(got, " ") != want {
		t.Fatalf("tests %v, %v, want %s", got, err, want)
	}
	// go vet refuses the odd signatures above, so only the test check is read here.
	write(t, root, "more_test.go", "package fixture_test\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(m.Run()) }\nfunc FuzzAdd(f *testing.F) { f.Fuzz(func(t *testing.T, n int) {}) }\nfunc Test(t *testing.T)   { t.Skip(\"this one skips itself\") }\nfunc Example()            {}\nfunc Example_prints() {\n\tos.Stdout.WriteString(\"3\")\n\t// Output: 3\n}\n")
	if c := status(check(t, home, root), "go test"); c.Status != Pass {
		t.Fatalf("%s: %s %v", c.Status, c.Summary, c.Details)
	}
}

// The stand-in engine runs on this machine, so its Go names real folders. A real one names the
// mount's.
func TestFoldersOfAContainerAreFoundHere(t *testing.T) {
	root := t.TempDir()
	for in, want := range map[string]string{
		"/jm/m0":      root,
		"/jm/m0/a/b":  filepath.Join(root, "a", "b"),
		"/jm/m01/sub": "/jm/m01/sub",
		root:          root,
	} {
		if got := fromBox(root, in); got != want {
			t.Errorf("fromBox(%s) = %s, want %s", in, got, want)
		}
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

// markerTest adds a test to the fixture that leaves a file behind when it is executed, so a run
// can be asked afterwards whether the repository's code was ever started on this machine.
func markerTest(t *testing.T, root string) (marker string) {
	t.Helper()
	marker = filepath.Join(t.TempDir(), "the-test-ran-here")
	write(t, root, "mark_test.go", fmt.Sprintf("package fixture\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMark(t *testing.T) {\n\tif err := os.WriteFile(%q, []byte(\"x\"), 0o644); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n", marker))
	return marker
}

func ran(marker string) bool { _, err := os.Stat(marker); return err == nil }

// With container mode set and no way to start a container, the repository's code must not be
// run on this machine instead. The checks say they were not run, and the verdict is not a pass.
func TestContainerModeNeverFallsBackToThisMachine(t *testing.T) {
	t.Run("control: run directly, the marker test does leave its file", func(t *testing.T) {
		home, root := fixture(t)
		marker := markerTest(t, root)
		if r := check(t, home, root); !ran(marker) || status(r, "go test").Status != Pass || r.Sandbox != "" {
			t.Fatalf("ran=%v, go test %s, sandbox %q: the cases below would prove nothing", ran(marker), status(r, "go test").Status, r.Sandbox)
		}
	})
	cases := []struct {
		name, want string
		sb         func(t *testing.T, home string) *sandbox.Sandbox
	}{
		{"no engine installed", "neither docker nor podman", func(t *testing.T, home string) *sandbox.Sandbox {
			return &sandbox.Sandbox{Home: home, LookPath: noLean, Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img"}}
		}},
		{"the image is not there", "engine reported an error of its own", func(t *testing.T, home string) *sandbox.Sandbox {
			engine, _ := sandboxtest.FakeEngine(t)
			return &sandbox.Sandbox{Home: home, LookPath: func(string) (string, error) { return engine, nil },
				Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "absent"}}
		}},
		{"the engine cannot be started", "could not be started", func(t *testing.T, home string) *sandbox.Sandbox {
			gone := filepath.Join(t.TempDir(), "no-such-engine")
			return &sandbox.Sandbox{Home: home, LookPath: func(string) (string, error) { return gone, nil },
				Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img"}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home, root := fixture(t)
			marker := markerTest(t, root)
			if _, err := Seal(home, root, time.Now()); err != nil {
				t.Fatal(err)
			}
			r, _, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean, Sandbox: c.sb(t, home)})
			if err != nil {
				t.Fatal(err)
			}
			if ran(marker) {
				t.Fatal("the repository's test was executed on this machine although container mode was set")
			}
			for _, name := range []string{"go vet", "go test"} {
				if got := status(r, name); got.Status != Unchecked || !strings.Contains(got.Summary, c.want) {
					t.Errorf("%s: %s %q, want unchecked with %q", name, got.Status, got.Summary, c.want)
				}
			}
			if r.Verdict != "INCOMPLETE" || !strings.HasPrefix(r.Sandbox, "container") {
				t.Fatalf("verdict %s, sandbox %q", r.Verdict, r.Sandbox)
			}
		})
	}

	t.Run("set in the home, not passed in", func(t *testing.T) {
		home, root := fixture(t)
		marker := markerTest(t, root)
		// The settings come from the home, and so does the search for an engine on PATH. An
		// empty PATH makes that search fail the same way on machines that do have an engine.
		t.Setenv("PATH", t.TempDir())
		if err := sandbox.Save(home, sandbox.Config{Mode: sandbox.ModeContainer, Image: "junkmaxxer.invalid/absent:none"}); err != nil {
			t.Fatal(err)
		}
		r := check(t, home, root)
		if ran(marker) || status(r, "go test").Status != Unchecked || r.Verdict == "PASS" {
			t.Fatalf("ran=%v, go test %s, verdict %s", ran(marker), status(r, "go test").Status, r.Verdict)
		}
	})
	t.Run("settings that cannot be read stop the check", func(t *testing.T) {
		home, root := fixture(t)
		marker := markerTest(t, root)
		if err := os.WriteFile(sandbox.Path(home), []byte(`{"mode":"contaner"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean}); err == nil || ran(marker) {
			t.Fatalf("err %v, ran=%v: a damaged sandbox.json must not turn into a direct run", err, ran(marker))
		}
	})
}

// The stand-in engine executes on this machine, so this proves what the gate asks the engine
// for (which command, which folder, read-only, no network) and that it reads the answer back
// correctly. It does not prove isolation; the Container tests against a real engine do.
func TestContainerModeRunsTheChecksThroughTheEngine(t *testing.T) {
	engine, log := sandboxtest.FakeEngine(t)
	home, root := fixture(t)
	if _, err := Seal(home, root, time.Now()); err != nil {
		t.Fatal(err)
	}
	sb := &sandbox.Sandbox{Home: home, LookPath: func(string) (string, error) { return engine, nil },
		Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img", MemoryMB: 1024}}
	r, path, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean, Sandbox: sb})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"seal", "go vet", "go test"} {
		if c := status(r, name); c.Status != Pass {
			t.Errorf("%s: %s %s %v", name, c.Status, c.Summary, c.Details)
		}
	}
	if !strings.Contains(r.Sandbox, "image img") || !strings.Contains(r.Sandbox, "network off") {
		t.Errorf("the receipt must say where the code ran: %q", r.Sandbox)
	}
	if _, err := Verify(home, path); err != nil {
		t.Fatalf("a receipt of a contained run must verify: %v", err)
	}
	var vet, test bool
	for _, c := range sandboxtest.Calls(t, log) {
		line := strings.Join(c, " ")
		if !strings.Contains(line, "--network none") || !strings.Contains(line, "--memory 1024m") ||
			!strings.Contains(line, ":/jm/m0:ro -w /jm/m0 img go ") || strings.Count(line, " -v ") != 1 {
			t.Errorf("the engine was not asked for a read-only repository, no network and a memory cap: %s", line)
		}
		if strings.Contains(strings.ToLower(line), strings.ToLower(filepath.ToSlash(home))) || strings.Contains(strings.ToLower(line), strings.ToLower(home)) {
			t.Errorf("the home appears in the engine command: %s", line)
		}
		vet = vet || strings.HasSuffix(line, " img go vet ./...")
		test = test || strings.HasSuffix(line, " img go test -count=1 -timeout=25m0s -json ./...")
	}
	if !vet || !test {
		t.Fatalf("go vet through the engine: %v, go test through the engine: %v", vet, test)
	}

	// A real failure inside the sandbox is still a failure, not "unchecked".
	write(t, root, "add.go", "package fixture\n\nfunc Add(a, b int) int { return a - b }\n")
	r, _, err = Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean, Sandbox: sb})
	if err != nil {
		t.Fatal(err)
	}
	if c := status(r, "go test"); c.Status != Fail || r.Verdict != "FAIL" {
		t.Fatalf("broken code judged through the engine: %s %s, verdict %s", c.Status, c.Summary, r.Verdict)
	}
}

func TestCopyProofsLeavesOutTheBuildFolderAndLinks(t *testing.T) {
	src := t.TempDir()
	write(t, src, "lakefile.toml", "name = \"x\"\n")
	write(t, src, "X/Main.lean", "theorem two : 1 + 1 = 2 := rfl\n")
	write(t, src, ".lake/build/big.olean", "built earlier")
	secret := filepath.Join(t.TempDir(), "outside.txt")
	write(t, filepath.Dir(secret), "outside.txt", "not part of the proofs")
	linked := os.Symlink(secret, filepath.Join(src, "link.lean")) == nil // not every system allows it
	dst, err := copyProofs(src)
	if dst != "" {
		defer os.RemoveAll(dst)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"lakefile.toml", "X/Main.lean"} {
		want, _ := os.ReadFile(filepath.Join(src, filepath.FromSlash(rel)))
		if got, err := os.ReadFile(filepath.Join(dst, filepath.FromSlash(rel))); err != nil || string(got) != string(want) {
			t.Errorf("%s was not copied: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, ".lake")); err == nil {
		t.Error("the build folder was copied: a contained build must start from nothing")
	}
	if _, err := os.Lstat(filepath.Join(dst, "link.lean")); linked && err == nil {
		t.Error("a link was followed out of the repository")
	}
	if store.Overlaps(src, dst) {
		t.Error("the scratch copy must be outside the repository")
	}
}

// Proofs without Lean, and with a prover that fails: neither may read as proved, and the Go half is
// judged all the same. The go command stands in for the failing prover (there is nothing to build).
func TestProofs(t *testing.T) {
	_, root := fixture(t)
	write(t, root, "proofs/lakefile.toml", "name = \"x\"\n")
	write(t, root, "internal/rules/rules.go", "package rules\n\nfunc Two() int { return 2 }\n")
	write(t, root, "internal/rules/rules_test.go", "package rules\n\nimport \"testing\"\n\nfunc TestTwo(t *testing.T) {\n\tif Two() != 2 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n")
	expect := func(look func(string) (string, error), want map[string]string) {
		t.Helper()
		got := map[string]string{}
		for _, c := range Proofs(context.Background(), root, look) {
			got[c.Name] = c.Status
		}
		for name, status := range want {
			if got[name] != status {
				t.Errorf("%s: %q, want %q", name, got[name], status)
			}
		}
	}
	expect(noLean, map[string]string{"proof-scan": Pass, "agreement": Pass, "lean build": Unchecked, "proof audit": Unchecked, "vectors": Unchecked})
	write(t, root, "internal/rules/rules.go", "package rules\n\nfunc Two() int { return 3 }\n")
	write(t, root, "proofs/Main.lean", "theorem two : 1 + 1 = 3 := sorry\n")
	broken := func(string) (string, error) { return exec.LookPath("go") }
	expect(broken, map[string]string{"proof-scan": Fail, "agreement": Fail, "lean build": Fail, "proof audit": Unchecked, "vectors": Unchecked})
}

func TestAPackageThatRunsOutOfTimeSaysSo(t *testing.T) {
	old := testLimit
	testLimit = time.Second
	defer func() { testLimit = old }()
	home, root := fixture(t)
	write(t, root, "add_test.go", "package fixture\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestHangs(t *testing.T) {\n\tprint(\"no line end\")\n\ttime.Sleep(time.Hour)\n}\n")
	c := status(check(t, home, root), "go test")
	if c.Status != Fail || !strings.Contains(strings.Join(c.Details, "\n"), "package failed: fixture (stopped at the time limit of 1s") {
		t.Errorf("%s %s %q", c.Status, c.Summary, c.Details)
	}
}

// What a test prints doesn't make its failure one of a slow machine.
func TestATestCannotClaimThatTimeRanOut(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "add_test.go", "package fixture\n\nimport \"testing\"\n\nfunc TestWrong(t *testing.T) {\n\tprintln(\"panic: test timed out after 25m0s\")\n\tt.Fatal(\"wrong\")\n}\n")
	c := status(check(t, home, root), "go test")
	if all := strings.Join(c.Details, "\n"); c.Status != Fail || !strings.Contains(all, "package failed: fixture") || strings.Contains(all, "time limit") {
		t.Errorf("%s %s %q", c.Status, c.Summary, c.Details)
	}
}
