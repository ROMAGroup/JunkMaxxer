package store

import "strings"

// ScrubPath replaces every spelling of one folder's path in s with a fixed word. It is for the
// paths that must not leave the machine: this home, a program's own folder, the user's home folder.
// Most contain the user's name.
func ScrubPath(s, path, with string) string {
	path = strings.TrimRight(path, `/\`)
	if len(path) < 3 {
		return s // a root: replacing it would rewrite every path in the text
	}
	variants := []string{path}
	slashed, backed := strings.ReplaceAll(path, `\`, "/"), strings.ReplaceAll(path, "/", `\`)
	// Also as JSON and source code write it, with every backslash doubled.
	spellings := []string{slashed, backed, strings.ReplaceAll(backed, `\`, `\\`)}
	if len(path) > 3 && path[1] == ':' { // and as Unix-like shells on Windows do
		spellings = append(spellings, "/"+path[:1]+slashed[2:])
	}
	for _, v := range spellings {
		if v != path {
			variants = append(variants, v)
		}
	}
	for _, v := range variants {
		if len(s) < len(v) {
			continue
		}
		var b strings.Builder
		for i := 0; i < len(s); {
			if i+len(v) <= len(s) && strings.EqualFold(s[i:i+len(v)], v) {
				b.WriteString(with)
				i += len(v)
				continue
			}
			b.WriteByte(s[i])
			i++
		}
		s = b.String()
	}
	return s
}
