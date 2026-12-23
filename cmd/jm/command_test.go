package main

import (
	"slices"
	"strings"
	"testing"
)

func TestSplitCommand(t *testing.T) {
	for in, want := range map[string][]string{
		`claude -p`:                              {"claude", "-p"},
		`  codex   exec  --skip-git-repo-check `: {"codex", "exec", "--skip-git-repo-check"},
		`claude -p --tools ""`:                   {"claude", "-p", "--tools", ""},
		`"C:\Program Files\tool\agent.exe" run`:  {`C:\Program Files\tool\agent.exe`, "run"},
		`sh -c 'my agent --json "x y"'`:          {"sh", "-c", `my agent --json "x y"`},
		`tool --name=a" "b`:                      {"tool", "--name=a b"},
		"a\tb":                                   {"a", "b"},
		`gemini -p {prompt}`:                     {"gemini", "-p", "{prompt}"},
	} {
		got, err := splitCommand(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("splitCommand(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "   ", `claude "-p`, `claude 'x`} {
		if got, err := splitCommand(in); err == nil {
			t.Errorf("splitCommand(%q) = %q, want an error", in, got)
		}
	}
}

// What `jm agent` prints as the configured command is what a person copies into
// `jm agent set -command "..."`: it has to read back as the same arguments.
func TestJoinCommandReadsBackTheSame(t *testing.T) {
	for _, argv := range [][]string{
		{"claude", "-p", "--tools", "", "--output-format", "json"},
		{`C:\Program Files\tool\agent.exe`, "run", "{prompt}"},
		{"sh", "-c", `agent --json "x y"`},
		{"sh", "-c", "agent --name 'x y'"},
		{"tool", `say"hi"`},
		{"tool", "it's"},
		{"a\tb"},
	} {
		shown := joinCommand(argv)
		back, err := splitCommand(shown)
		if err != nil || !slices.Equal(back, argv) {
			t.Errorf("%q shown as %s reads back as %q (%v)", argv, shown, back, err)
		}
	}
}

func TestWrapText(t *testing.T) {
	text := "Each parse waits on the disk, so the program spends most of a run not computing: averyveryverylongwordthatcannotbebroken and on."
	lines := wrapText(text, 30)
	if strings.Join(lines, " ") != text {
		t.Errorf("wrapping changed the text: %q", lines)
	}
	for _, l := range lines {
		if len(l) > 30 && strings.Contains(l, " ") {
			t.Errorf("line of %d characters: %q", len(l), l)
		}
	}
	if len(lines) < 4 {
		t.Errorf("%d lines", len(lines))
	}
	if got := wrapText("  \n ", 30); len(got) != 0 {
		t.Errorf("blank text gave %q", got)
	}
	if got := wrapText("a  b\n c", 30); !slices.Equal(got, []string{"a b c"}) {
		t.Errorf("%q", got)
	}
}
