package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"junkmaxxer/internal/advise"
	"junkmaxxer/internal/bench"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/govern"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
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

func TestAdviceCannotDriveTheTerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	printAdvice(advise.Advice{Target: "app", Software: []advise.Item{{ID: "S1", Title: "ok\x1b]52;c;eA==\x07", What: "a\x1b[8mb"}}, Notes: []string{"agent not used: \x1b]0;t\x07"}})
	os.Stdout = old
	w.Close()
	if b, _ := io.ReadAll(r); strings.ContainsAny(string(b), "\x1b\x07") || !strings.Contains(string(b), "52;c") {
		t.Errorf("%q", b)
	}
}

func TestAdviseTryRange(t *testing.T) {
	t.Setenv("JM_HOME", t.TempDir())
	for _, n := range []string{"0", "5", "-1"} {
		if err := cmdAdvise([]string{"app", "-try", n}); err == nil || !strings.Contains(err.Error(), "1 to 4") {
			t.Errorf("-try %s: %v", n, err)
		}
	}
}

func TestChoosingAProviderDropsTheOldCommand(t *testing.T) {
	t.Setenv("JM_HOME", t.TempDir())
	set := func(args ...string) control.Agent {
		t.Helper()
		if err := cmdAgent(append([]string{"set"}, args...)); err != nil {
			t.Fatal(err)
		}
		home, _ := store.Home()
		c, err := control.Load(home)
		if err != nil {
			t.Fatal(err)
		}
		return c.Agent
	}
	if a := set("-harness", "codex"); a.Provider != control.ProviderCommand || a.Command[0] != "codex" {
		t.Fatalf("%+v", a)
	}
	if a := set("-provider", "subscription"); len(a.Command) != 0 || a.Harness != "" {
		t.Errorf("the prompt would still go to %v", a.Command)
	}
	if a := set("-provider", "subscription", "-command", "my-claude -p"); len(a.Command) != 2 {
		t.Errorf("a command given with the provider was dropped: %+v", a)
	}
	if a := set("-provider", "subscription", "-max-calls", "5"); len(a.Command) != 2 {
		t.Errorf("naming the same provider again dropped its command: %+v", a)
	}
	if err := cmdAgent([]string{"set", "-provider", "api", "-command", "x"}); err == nil {
		t.Error("a command the provider would never run was accepted")
	}
}

func TestHangup(t *testing.T) {
	if s := hangup().String(); s != "hangup" && runtime.GOOS != "plan9" {
		t.Errorf("%q", s)
	}
}

func TestCommandsShareTheBudget(t *testing.T) {
	t.Setenv(share.EnvVar, "")
	h := home(t) // 4096 MB
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	g := addGovernFlags(fs)
	if err := fs.Parse([]string{"-per-job-mb", "1024"}); err != nil {
		t.Fatal(err)
	}
	holder, err := share.Acquire(context.Background(), h, share.Ask{What: "t", Want: 1, PerJobMB: 3072, BudgetMB: 4096})
	if err != nil {
		t.Fatal(err)
	}
	p, err := g.plan()
	if err != nil {
		t.Fatal(err)
	}
	p, l, err := g.claim(p, []string{"x"}, 0, false)
	if err != nil || p.Jobs != 1 || l.Late {
		t.Errorf("beside 3072 of 4096 MB: %d jobs, %+v, %v", p.Jobs, l, err)
	}
	// A benchmark or a tuning run beside other work would record a time that means nothing.
	for name, f := range map[string]func([]string) error{"bench": cmdBench, "tune": cmdTune} {
		if err := f([]string{"-name", "x", "-n", "1", "-wait", "0s", "-per-job-mb", "1024", "--", "go", "version"}); !errors.Is(err, errNoRoom) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if names, _ := bench.Names(h); len(names) != 0 {
		t.Errorf("recorded all the same: %v", names)
	}
	l.Release()
	holder.Release()

	outer, err := share.Acquire(context.Background(), h, share.Ask{What: "t", Want: 4, PerJobMB: 256, BudgetMB: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Release()
	t.Setenv(share.EnvVar, outer.Env()[0][len(share.EnvVar)+1:])
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	asked := addGovernFlags(fs)
	if err := fs.Parse([]string{"-per-job-mb", fmt.Sprint(govern.DefaultPerJobMB)}); err != nil {
		t.Fatal(err)
	}
	if p, err := asked.plan(); err != nil || p.PerJobMB != govern.DefaultPerJobMB {
		t.Errorf("a number that was typed became %d (%v)", p.PerJobMB, err)
	}
	inner := addGovernFlags(flag.NewFlagSet("t", flag.ContinueOnError))
	if p, err := inner.plan(); err != nil || p.PerJobMB != 256 {
		t.Errorf("inside a command that needs 256 MB per job the default is %d (%v)", p.PerJobMB, err)
	}
}
