package main

import (
	"strings"
	"testing"
)

func TestEveryCommandIsInTheUsageAndTheReverse(t *testing.T) {
	cmds := commands()
	for name := range cmds {
		if name == "hwtest-worker" || name == "version" {
			continue // started by hwtest, not by a person; and one that needs no words
		}
		if u := usageFor(name); !strings.Contains(u, "jm "+name) || strings.Count(u, "\n") == 1 && len(strings.Fields(u)) == 2 {
			t.Errorf("jm %s is not explained in the usage text", name)
		}
	}
	for name := range parsesFlags {
		if cmds[name] == nil {
			t.Errorf("parsesFlags names %q, which is no command", name)
		}
	}
	for _, l := range strings.Split(usage, "\n") {
		if f := strings.Fields(l); strings.HasPrefix(l, "  jm ") && f[1] != "help" && cmds[f[1]] == nil {
			t.Errorf("the usage text offers `jm %s`, which does not exist", f[1])
		}
	}
}

func TestUnknownCommandSuggestsTheNearest(t *testing.T) {
	for typed, want := range map[string]string{"reprot": "report", "stauts": "status", "benhc": "bench", "u": "ui", "x": "", "zzzzzz": ""} {
		got := unknownCommand(typed, commands())
		if !strings.Contains(got, `"`+typed+`"`) || !strings.Contains(got, "jm help") {
			t.Errorf("%q", got)
		}
		if (want == "") == strings.Contains(got, "did you mean") || !strings.Contains(got, want) {
			t.Errorf("%s: want %q in %q", typed, want, got)
		}
	}
}

func TestHelpListsTheFlagsOfCommandsThatDelete(t *testing.T) {
	for _, c := range []string{"run", "clean"} {
		if !parsesFlags[c] {
			t.Errorf("jm %s -h does not explain its flags", c)
		}
	}
}
