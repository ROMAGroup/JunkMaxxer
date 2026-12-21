package seal

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Manifest maps slash-separated relative paths to SHA-256 digests.
type Manifest map[string]string

// Build hashes every file under root whose relative path matches one of globs.
func Build(root string, globs []string, ignore []string) (Manifest, error) {
	m := Manifest{}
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
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !Matches(globs, rel) {
			return nil
		}
		sum, err := hashFile(p)
		if err != nil {
			return err
		}
		m[rel] = sum
		return nil
	})
	return m, err
}

// Digest fingerprints the whole manifest in one hash.
func (m Manifest) Digest() string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s\t%s\n", k, m[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

type Diff struct {
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
	Changed []string `json:"changed,omitempty"`
}

func (d Diff) Empty() bool {
	return len(d.Added) == 0 && len(d.Removed) == 0 && len(d.Changed) == 0
}

// Compare reports how got differs from want (the sealed baseline).
func Compare(want, got Manifest) Diff {
	var d Diff
	for p, h := range want {
		g, ok := got[p]
		switch {
		case !ok:
			d.Removed = append(d.Removed, p)
		case g != h:
			d.Changed = append(d.Changed, p)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			d.Added = append(d.Added, p)
		}
	}
	sort.Strings(d.Added)
	sort.Strings(d.Removed)
	sort.Strings(d.Changed)
	return d
}

// Matches reports whether rel matches any glob. "*" matches within one path segment,
// "**" matches any number of segments. Matching always ignores case: a case-sensitive system can
// then flag an extra file, which is the safe direction, and no OS check is needed.
func Matches(globs []string, rel string) bool {
	rel = strings.ToLower(rel)
	for _, g := range globs {
		g = normalize(strings.ToLower(g))
		if match(strings.Split(g, "/"), strings.Split(rel, "/")) {
			return true
		}
	}
	return false
}

// normalize puts a glob in the one form match understands: forward slashes, no "./" or doubled
// slashes, and a trailing slash meaning everything under that folder. Without this, "tests/" or
// ".\\tests\\*" would match nothing and silently leave those files unprotected.
func normalize(g string) string {
	g = strings.ReplaceAll(g, "\\", "/")
	dir := strings.HasSuffix(g, "/")
	g = path.Clean(g)
	if dir && g != "." && g != "/" {
		g += "/**"
	}
	return strings.TrimPrefix(g, "/")
}

func match(pat, name []string) bool {
	if len(pat) == 0 {
		return len(name) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if match(pat[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], name[0])
	return err == nil && ok && match(pat[1:], name[1:])
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
