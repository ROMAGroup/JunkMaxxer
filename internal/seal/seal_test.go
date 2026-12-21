package seal

import (
	"testing"
)

func TestMatches(t *testing.T) {
	cases := []struct {
		glob, name string
		want       bool
	}{
		{"tests/**", "tests/a/b.go", true},
		{"tests/**", "src/a.go", false},
		{"*_public_test.go", "fizz_public_test.go", true},
		{"*_public_test.go", "sub/fizz_public_test.go", false},
		{"**", "any/deep/file", true},
	}
	for _, c := range cases {
		if got := Matches([]string{c.glob}, c.name); got != c.want {
			t.Errorf("Matches(%q, %q) = %v, want %v", c.glob, c.name, got, c.want)
		}
	}
}

func TestMatchesIgnoresCase(t *testing.T) {
	if !Matches([]string{"*_public_test.go"}, "FIZZ_PUBLIC_TEST.GO") {
		t.Error("protected globs must match regardless of case, so no OS can slip a file past them")
	}
}

func TestCompare(t *testing.T) {
	want := Manifest{"a": "1", "b": "2", "c": "3"}
	got := Manifest{"a": "1", "b": "x", "d": "4"}
	d := Compare(want, got)
	if len(d.Changed) != 1 || d.Changed[0] != "b" {
		t.Errorf("Changed = %v, want [b]", d.Changed)
	}
	if len(d.Removed) != 1 || d.Removed[0] != "c" {
		t.Errorf("Removed = %v, want [c]", d.Removed)
	}
	if len(d.Added) != 1 || d.Added[0] != "d" {
		t.Errorf("Added = %v, want [d]", d.Added)
	}
	if !Compare(want, want).Empty() {
		t.Error("identical manifests should produce an empty diff")
	}
}

func TestGlobSpellingsAreNormalized(t *testing.T) {
	for _, g := range []string{"tests/", "./tests/**", `.\tests\**`, "tests//**", "/tests/**"} {
		if !Matches([]string{g}, "tests/a/b_test.go") {
			t.Errorf("glob %q should cover files under tests/", g)
		}
		if Matches([]string{g}, "src/a.go") {
			t.Errorf("glob %q must not match outside tests/", g)
		}
	}
}
