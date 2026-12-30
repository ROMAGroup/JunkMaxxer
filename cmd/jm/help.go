package main

import (
	"fmt"
	"strings"
)

func isHelp(s string) bool { return s == "help" || s == "-h" || s == "-help" || s == "--help" }

// parsesFlags names the commands whose first argument is a flag, so that -h lists them. The others
// take a subcommand or nothing.
var parsesFlags = map[string]bool{"directive": true, "env": true, "exec": true, "once": true, "bench": true, "cache": true, "probe": true,
	"tune": true, "hwtest": true, "context": true, "size": true, "mcp": true, "check": true, "report": true, "ui": true,
	"setup": true, "box": true, "deploy": true, "join": true, "devices": true, "share": true, "run": true, "clean": true}

// usageFor returns the lines of the usage text about one command, continuation lines included.
func usageFor(name string) string {
	var b strings.Builder
	in := false
	for _, l := range strings.Split(usage, "\n") {
		if strings.HasPrefix(l, "  jm ") {
			in = false
			for _, alt := range strings.Split(l, " | ") { // "jm on | jm off"
				f := strings.Fields(alt)
				in = in || len(f) > 1 && f[0] == "jm" && f[1] == name
			}
		} else if !strings.HasPrefix(l, "      ") {
			in = false
		}
		if in {
			b.WriteString(l + "\n")
		}
	}
	if b.Len() == 0 {
		return "  jm " + name + "\n"
	}
	return b.String()
}

// unknownCommand names what was typed and the nearest command, instead of burying both under the
// whole usage text.
func unknownCommand(name string, cmds map[string]func([]string) error) string {
	best, bestD := "", 3 // more than two edits away is a different word, not a typo
	for c := range cmds {
		if d := edits(name, c); d < len(c) && d <= len(name) && (d < bestD || d == bestD && c < best) {
			best, bestD = c, d
		}
	}
	msg := fmt.Sprintf("jm: unknown command %q", name)
	if best != "" {
		msg += fmt.Sprintf("; did you mean `jm %s`?", best)
	}
	return msg + "\njm help lists the commands"
}

// edits is the number of single-character insertions, deletions, substitutions and swaps of
// neighbours between two words.
func edits(a, b string) int {
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}
