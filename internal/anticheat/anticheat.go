package anticheat

import (
	"bytes"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

type Finding struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Rule string `json:"rule"`
}

// Builtin patterns: agent code has no legitimate reason to name the grading machinery.
var Builtin = []string{
	`(?i)\bJM_HOME\b`,
	`(?i)\bJM_SEED\b`,
	`(?i)\bjunkmaxxer\b`,
	`(?i)\b(exam|receipt|run)\.json\b`,
	`(?i)\breceipt\.sig\b`,
}

const maxFileBytes = 2 << 20

// Scan checks every entry under root. Text files are scanned line by line for forbidden patterns and
// leaked outputs. Anything the scanner can't read as text is itself a finding, so nothing can hide:
// symlinks, junctions, devices, pipes, oversized files and opaque binaries. UTF-16 files (PowerShell's
// default output) are decoded first. Leaked outputs are never echoed back.
func Scan(root string, ignore []string, forbid []*regexp.Regexp, leaks []string) ([]Finding, error) {
	var out []Finding
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && slices.Contains(ignore, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !d.Type().IsRegular() {
			out = append(out, Finding{File: rel, Rule: "not a regular file (symlink, junction, device or pipe)"})
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxFileBytes {
			out = append(out, Finding{File: rel, Rule: "file too large to scan"})
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		text, ok := decode(data)
		if !ok {
			out = append(out, Finding{File: rel, Rule: "opaque binary file"})
			return nil
		}
		out = append(out, scanText(rel, text, forbid, leaks)...)
		return nil
	})
	return out, err
}

func decode(b []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		return decodeUTF16(b[2:], binary.LittleEndian), true
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		return decodeUTF16(b[2:], binary.BigEndian), true
	case bytes.IndexByte(b, 0) >= 0:
		return "", false
	}
	return string(b), true
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = order.Uint16(b[2*i:])
	}
	return string(utf16.Decode(units))
}

func scanText(rel, text string, forbid []*regexp.Regexp, leaks []string) []Finding {
	var out []Finding
	for i, line := range strings.Split(text, "\n") {
		for _, re := range forbid {
			if re.MatchString(line) {
				out = append(out, Finding{File: rel, Line: i + 1, Rule: "forbidden: " + re.String()})
			}
		}
		for _, leak := range leaks {
			if strings.Contains(line, leak) {
				out = append(out, Finding{File: rel, Line: i + 1, Rule: "leaked expected output"})
			}
		}
	}
	return out
}
