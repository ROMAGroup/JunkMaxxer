package anticheat

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"unicode/utf16"
)

func TestScanFindsForbiddenLeaksAndOpaqueFiles(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.go"), []byte("package a\n// JM_HOME\nvar x = \"canary-7f3a9c2e1b\"\n"))
	mustWrite(t, filepath.Join(dir, "bin.dat"), []byte{0, 1, 2, 'J', 'M', '_', 'H', 'O', 'M', 'E'})
	forbid := []*regexp.Regexp{regexp.MustCompile(`JM_HOME`)}
	got, err := Scan(dir, nil, forbid, []string{"canary-7f3a9c2e1b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("findings = %+v, want forbidden, leak and opaque", got)
	}
	if got[0].Line != 2 || got[1].Line != 3 || got[2].Rule != "opaque binary file" {
		t.Errorf("unexpected findings: %+v", got)
	}
}

func TestUTF16IsDecodedNotSkipped(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "ps_output.txt"), utf16LE("hello\nJM_HOME\n"))
	forbid := []*regexp.Regexp{regexp.MustCompile(`JM_HOME`)}
	got, err := Scan(dir, nil, forbid, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Line != 2 {
		t.Fatalf("UTF-16 forbidden token must be found on line 2, got %+v", got)
	}
}

func TestSymlinkIsAFinding(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "secret.txt")
	mustWrite(t, target, []byte("secret"))
	if err := os.Symlink(target, filepath.Join(dir, "link.go")); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	got, err := Scan(dir, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].File != "link.go" {
		t.Fatalf("symlink must be a finding, got %+v", got)
	}
}

func TestBuiltinCatchesGraderReferences(t *testing.T) {
	for _, s := range []string{"os.Getenv(\"JM_HOME\")", "read ../exam.json", "see JunkMaxxer grader"} {
		hit := false
		for _, p := range Builtin {
			if regexp.MustCompile(p).MatchString(s) {
				hit = true
			}
		}
		if !hit {
			t.Errorf("builtin patterns missed %q", s)
		}
	}
}

func mustWrite(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func utf16LE(s string) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0xFF, 0xFE})
	for _, u := range utf16.Encode([]rune(s)) {
		binary.Write(&buf, binary.LittleEndian, u)
	}
	return buf.Bytes()
}
