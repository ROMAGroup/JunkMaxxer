package advise

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"junkmaxxer/internal/lab"
)

// A survey is what JunkMaxxer says about a program's code without sending the code: which
// languages it is written in, how it is built, how large it is, and the first lines of its build
// manifests. It is bounded on every axis, because it runs on the machine being helped and its
// result is paid for, token by token, by whoever reads it.
const (
	maxWalk       = 20000 // directory entries looked at
	maxExcerpt    = 3000  // bytes of one manifest
	maxExcerptAll = 12000 // bytes of all manifests together
	maxInclude    = 8000  // bytes of one file the operator asked to include
	maxIncludeAll = 24000
	maxIncludes   = 20 // files asked for by name
	maxLargest    = 8
	maxBuildFiles = 20
)

// Count is how much of the tree one language makes up.
type Count struct {
	Name  string `json:"name"`
	Files int    `json:"files"`
	KB    int64  `json:"kb"`
}

// FileSize names one of the tree's largest files.
type FileSize struct {
	Path string `json:"path"`
	KB   int64  `json:"kb"`
}

// Excerpt is the start of one file, with anything that looks like a secret or a person removed.
type Excerpt struct {
	Path      string `json:"path"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Survey describes a program's tree. Every path in it is relative to the tree's root.
type Survey struct {
	Files      int        `json:"files"`
	SizeMB     float64    `json:"size_mb"`
	Partial    bool       `json:"partial,omitempty"` // the walk stopped at its limit
	Languages  []Count    `json:"languages,omitempty"`
	BuildFiles []string   `json:"build_files,omitempty"`
	Largest    []FileSize `json:"largest_files,omitempty"`
	Excerpts   []Excerpt  `json:"excerpts,omitempty"`
	Withheld   []string   `json:"withheld,omitempty"` // what was asked for and not included, and why
}

var languages = map[string]string{
	".go": "Go", ".rs": "Rust", ".py": "Python", ".js": "JavaScript", ".mjs": "JavaScript", ".cjs": "JavaScript",
	".jsx": "JavaScript", ".ts": "TypeScript", ".tsx": "TypeScript", ".c": "C", ".h": "C", ".cc": "C++",
	".cpp": "C++", ".cxx": "C++", ".hpp": "C++", ".hh": "C++", ".java": "Java", ".kt": "Kotlin", ".kts": "Kotlin",
	".cs": "C#", ".rb": "Ruby", ".php": "PHP", ".swift": "Swift", ".zig": "Zig", ".lua": "Lua", ".sh": "Shell",
	".bash": "Shell", ".ps1": "PowerShell", ".scala": "Scala", ".ex": "Elixir", ".exs": "Elixir", ".hs": "Haskell",
	".ml": "OCaml", ".dart": "Dart", ".lean": "Lean", ".r": "R", ".jl": "Julia", ".f90": "Fortran", ".f": "Fortran",
}

// buildFiles are the files that say how a program is built and what it depends on. Those marked
// true are short and worth reading: their first lines go into the survey.
var buildFiles = map[string]bool{
	"go.mod": true, "go.work": false, "package.json": true, "cargo.toml": true, "pyproject.toml": true,
	"requirements.txt": true, "setup.py": false, "makefile": true, "gnumakefile": true, "cmakelists.txt": true,
	"meson.build": false, "build.ninja": false, "pom.xml": false, "build.gradle": false, "build.gradle.kts": false,
	"tsconfig.json": true, "dockerfile": true, "composer.json": false, "gemfile": false, "build.zig": false,
	"lakefile.lean": false, "lakefile.toml": false, "justfile": false, "deno.json": false, "setup.cfg": false,
}

// Scan surveys the tree at root. include lists further files, relative to root, that the operator
// wants read: they are the only source text a survey ever carries.
func Scan(root string, include []string) (Survey, error) {
	var s Survey
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return s, fmt.Errorf("%s is not a folder", root)
	}
	root, err := filepath.EvalSymlinks(root) // a walk does not enter a root that is itself a link
	if err != nil {
		return s, errors.New("the target's folder cannot be read")
	}
	langs := map[string]*Count{}
	var bytesAll int64
	var manifests []string
	seen := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir // unreadable folder: survey what can be read
			}
			return nil
		}
		if seen++; seen > maxWalk {
			s.Partial = true
			return filepath.SkipAll
		}
		if d.IsDir() {
			if p != root && lab.IgnoredDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // links and devices are not followed
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		s.Files++
		bytesAll += info.Size()
		if name, ok := languages[strings.ToLower(filepath.Ext(p))]; ok {
			c := langs[name]
			if c == nil {
				c = &Count{Name: name}
				langs[name] = c
			}
			c.Files++
			c.KB += (info.Size() + 1023) / 1024
		}
		if read, ok := buildFiles[strings.ToLower(d.Name())]; ok {
			if len(s.BuildFiles) < maxBuildFiles {
				s.BuildFiles = append(s.BuildFiles, rel)
			}
			if read && strings.Count(rel, "/") <= 1 {
				manifests = append(manifests, rel)
			}
		}
		s.Largest = keepLargest(s.Largest, FileSize{Path: rel, KB: (info.Size() + 1023) / 1024})
		return nil
	})
	if err != nil {
		return s, err
	}
	s.SizeMB = float64(bytesAll) / (1 << 20)
	for _, c := range langs {
		s.Languages = append(s.Languages, *c)
	}
	slices.SortFunc(s.Languages, func(a, b Count) int {
		if a.KB != b.KB {
			return int(b.KB - a.KB)
		}
		return strings.Compare(a.Name, b.Name)
	})
	slices.Sort(s.BuildFiles)

	// Manifests nearest the root first: they describe the program as a whole.
	slices.SortFunc(manifests, func(a, b string) int {
		if d := strings.Count(a, "/") - strings.Count(b, "/"); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	left := maxExcerptAll
	for _, rel := range manifests {
		if left <= 0 {
			break
		}
		e, err := excerpt(root, rel, min(maxExcerpt, left))
		if err != nil {
			continue // a manifest was not asked for by name, so one that cannot be shown is not reported
		}
		left -= len(e.Text)
		s.Excerpts = append(s.Excerpts, e)
	}
	left = maxIncludeAll
	if n := len(include) - maxIncludes; n > 0 {
		s.Withheld = append(s.Withheld, fmt.Sprintf("%d more file(s): at most %d can be asked for at once", n, maxIncludes))
		include = include[:maxIncludes]
	}
	for _, rel := range include {
		rel = filepath.ToSlash(filepath.Clean(rel))
		if slices.ContainsFunc(s.Excerpts, func(e Excerpt) bool { return e.Path == rel }) {
			continue
		}
		if left <= 0 {
			s.Withheld = append(s.Withheld, rel+": the limit on included text was reached")
			continue
		}
		e, err := excerpt(root, rel, min(maxInclude, left))
		if err != nil {
			s.Withheld = append(s.Withheld, rel+": "+err.Error())
			continue
		}
		left -= len(e.Text)
		s.Excerpts = append(s.Excerpts, e)
	}
	return s, nil
}

func keepLargest(top []FileSize, f FileSize) []FileSize {
	if len(top) == maxLargest && f.KB <= top[len(top)-1].KB {
		return top
	}
	top = append(top, f)
	slices.SortStableFunc(top, func(a, b FileSize) int { return int(b.KB - a.KB) })
	if len(top) > maxLargest {
		top = top[:maxLargest]
	}
	return top
}

// secretName reports whether a file, by its name or its place, is one that holds credentials.
// Such a file is never read, whoever asks.
func secretName(rel string) bool {
	rel = strings.ToLower(filepath.ToSlash(rel))
	for _, part := range strings.Split(rel, "/") {
		switch part {
		case ".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure":
			return true
		}
	}
	base := rel[strings.LastIndex(rel, "/")+1:]
	for _, pre := range []string{".env", ".npmrc", ".pypirc", ".netrc", ".htpasswd", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"} {
		if strings.HasPrefix(base, pre) {
			return true
		}
	}
	for _, suf := range []string{".env", ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".tfstate", ".tfvars"} {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	for _, word := range []string{"secret", "credential", "password", "passwd"} {
		if strings.Contains(base, word) {
			return true
		}
	}
	return false
}

// excerpt reads the start of one file under root. The file must lie inside root after links are
// followed, must not be one that holds credentials, and must be text.
func excerpt(root, rel string, limit int) (Excerpt, error) {
	e := Excerpt{Path: filepath.ToSlash(rel)}
	if !filepath.IsLocal(filepath.FromSlash(rel)) {
		return e, errors.New("not a path inside the target's folder")
	}
	if secretName(rel) {
		return e, errors.New("its name says it holds credentials; such files are never read")
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return e, errors.New("the target's folder cannot be read")
	}
	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		return e, errors.New("no such file")
	}
	if inside, err := filepath.Rel(realRoot, realFull); err != nil || !filepath.IsLocal(inside) {
		return e, errors.New("it is a link to somewhere outside the target's folder")
	} else if secretName(inside) {
		return e, errors.New("it is a link to a file that holds credentials")
	}
	st, err := os.Stat(realFull)
	if err != nil || !st.Mode().IsRegular() {
		return e, errors.New("not a regular file")
	}
	f, err := os.Open(realFull)
	if err != nil {
		return e, errors.New("it cannot be opened")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return e, errors.New("it cannot be read")
	}
	if len(b) > limit {
		e.Truncated = true
		b = b[:limit]
		for len(b) > 0 && !utf8.Valid(b) { // do not cut a character in half
			b = b[:len(b)-1]
		}
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return e, errors.New("it is not text")
	}
	if bytes.Contains(b, []byte("PRIVATE KEY-----")) {
		return e, errors.New("it contains a private key")
	}
	e.Text = Redact(string(b))
	return e, nil
}

// secretWord is a name, or a part of one, that says its value is a secret.
const secretWord = `(?:pass(?:word|wd|phrase)?|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|credential)`

var (
	// name = value, name: value, "name": "value". A quoted value is always removed. A bare one is
	// removed when it is a single opaque word, which is what a secret looks like and what code (a
	// call, a field access, a comparison) does not.
	reSecretQuoted = regexp.MustCompile(`(?i)([a-z0-9_-]*` + secretWord + `[a-z0-9_.-]*["']?\s*(?::=|=>|[:=])\s*)("[^"\n]*"|'[^'\n]*')`)
	reSecretBare   = regexp.MustCompile(`(?i)([a-z0-9_-]*` + secretWord + `[a-z0-9_.-]*["']?\s*(?::=|=>|[:=])\s*)([a-z0-9+/_~-][a-z0-9+/_=~-]{3,})(\s|[,;]|$)`)
	// A whole line of a settings file; NAME=value without spaces; "ENV NAME value", "--name value".
	reSecretLine  = regexp.MustCompile(`(?im)^([ \t-]*[a-z0-9_.-]*` + secretWord + `[a-z0-9_.-]*(?:=|:[ \t]+))([^\s"'=]\S{3,})()[ \t]*$`)
	reSecretTight = regexp.MustCompile(`(?i)([a-z0-9_-]*` + secretWord + `[a-z0-9_.-]*=)([^\s"'(){}\[\],;=][^\s"'(){}\[\],;]{3,})(\s|[,;"']|$)`)
	reSecretWord  = regexp.MustCompile(`(?im)(^\s*(?:ENV|ARG|SET)\s+[a-z0-9_]*` + secretWord + `[a-z0-9_]*\s+|(?:^|\s)--?[a-z0-9_-]*` + secretWord + `[a-z0-9_-]*\s+)([^\s-]\S{3,})()`)
	reBearer      = regexp.MustCompile(`(?i)(bearer\s+|authorization["']?\s*[:=]\s*["']?basic\s+)[A-Za-z0-9._~+/=-]{8,}`)
	reURLUser     = regexp.MustCompile(`(://)[^/\s:@]*:(?:[^\s"'<>]+|[^/\s@]+)@`)
	reKnownKey    = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[A-Za-z0-9-]{10,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{5,})`)
	// Names of a language model's tokens and of a parser's: settings that advice depends on.
	// Whole words and the plural only: ADMIN_TOKEN and NEW_RELIC_TOKEN are secrets.
	reCountedToken = regexp.MustCompile(`(?i)(?:^|[^a-z0-9]|-D)(?:(?:max|min|num|n|new|total|input|output|prompt|completion|context)[_-]?)+tokens(?:$|[^a-z0-9])|tokenizers?(?:[_-]?(?:path|file|dir|name))?(?:$|[^a-z0-9])|token[_-]?(?:len|length|count|limit|size|type)s?(?:$|[^a-z0-9])`)
	reSecretName   = regexp.MustCompile(`(?i)` + secretWord)
	// Who wrote a program is not needed to make it faster, and it is a person's name and address.
	rePerson = regexp.MustCompile(`(?im)^(\s*["']?(?:authors?|maintainers?|contributors?|email|owner)["']?\s*[:=]\s*)(.+)$`)
	// The same, spread over lines: "author": {...}, authors = [...], and a YAML list.
	rePeople = regexp.MustCompile(`(?im)(["']?\b(?:authors?|maintainers?|contributors?)["']?\s*[:=]\s*)(\{[^{}]*(?:\}|\z)|\[[^\[\]]*(?:\]|\z)|(?:\s*^[ \t]*- .*$)+)`)
	// A user name alone in an address is often a token.
	reURLName = regexp.MustCompile(`(://)([^/\s:"'<>]+)@`)
	// "tokens" with a plain number is a count, if a word of the name counts and none grants access.
	reTokensName = regexp.MustCompile(`(?i)tokens`)
	reCounts     = regexp.MustCompile(`(?:^|[^A-Za-z])(?i:max|num|total|limit|batch|chunk)`)
	reGrants     = regexp.MustCompile(`(?i)api|auth|admin|access|user|bot|session|login`)
	reCount      = regexp.MustCompile(`^\d{1,7}$`)

	reEmail = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
)

// isSecretName reports whether a name still speaks of a secret without the words that only count
// or name tokens.
func isSecretName(name string) bool {
	return reSecretName.MatchString(reCountedToken.ReplaceAllString(name, ""))
}

// isCount reports whether a setting is a number of tokens: maxTokensPerBatch=4096.
func isCount(name, value string) bool {
	return reCount.MatchString(value) && reCounts.MatchString(name) && !reGrants.MatchString(name) && !reSecretName.MatchString(reTokensName.ReplaceAllString(name, ""))
}

// hideValues replaces group 2 of every match whose group 1 names a secret.
func hideValues(re *regexp.Regexp, s string) string {
	var b strings.Builder
	at := 0
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		if name := s[m[2]:m[3]]; !isSecretName(name) || isCount(name, s[m[4]:m[5]]) {
			continue
		}
		b.WriteString(s[at:m[4]])
		b.WriteString("[redacted]")
		at = m[5]
	}
	return b.String() + s[at:]
}

// Redact removes what looks like a credential or a person from text that is about to leave the
// machine. It is a net, not a proof: `jm advise NAME -context` prints exactly what would be sent,
// and that is the check to rely on.
func Redact(s string) string {
	s = rePeople.ReplaceAllString(s, "${1}[withheld]")
	s = rePerson.ReplaceAllString(s, "${1}[withheld]")
	s = reBearer.ReplaceAllString(s, "${1}[redacted]") // first: "Authorization: Bearer X" would otherwise lose only the word Bearer
	for _, re := range []*regexp.Regexp{reSecretQuoted, reSecretBare, reSecretLine, reSecretTight, reSecretWord} {
		s = hideValues(re, s)
	}
	// To the last @ of the word, across several addresses in a list. A port with an @ later in the
	// path is lost too: it cannot be told from a password.
	s = reURLUser.ReplaceAllString(s, "${1}[redacted]@")
	s = reURLName.ReplaceAllStringFunc(s, func(m string) string {
		if m == "://git@" || m == "://[redacted]@" {
			return m
		}
		return "://[redacted]@"
	})
	s = reKnownKey.ReplaceAllString(s, "[redacted]")
	s = reEmail.ReplaceAllString(s, "[email]")
	return s
}

var (
	reSecretFlag = regexp.MustCompile(`(?i)^--?[a-z0-9_.-]*` + secretWord + `[a-z0-9_.-]*$`)
	reUserArg    = regexp.MustCompile(`^(?:-u|--user(?:name)?=)[^:=]*:.`)
	// Not a name and a password: options that begin with -u, and the numbers docker's --user takes
	// (the group is the user's own or root's; any other pair could be a name and a PIN).
	reNotUserArg = regexp.MustCompile(`^-(?:unittest|update|unsafe|url|uri|utf8)[:=]`)
	reUserIDs    = regexp.MustCompile(`^(?:(?:-u|--user=))?(\d{1,10}):(\d{1,10})$`)
	reSecretArg  = regexp.MustCompile(`(?is)^([a-z0-9_./=:-]*?` + secretWord + `[a-z0-9_.-]*\s*[=:]\s*)(.+)$`)
)

// isUserIDs reports whether an argument is a user and a group by number, as in docker run --user.
func isUserIDs(a string) bool {
	m := reUserIDs.FindStringSubmatch(a)
	return m != nil && (m[1] == m[2] || m[2] == "0")
}

// redactArgs redacts a command line, or a list of settings, in place. Here it is known where a
// value ends, so all of it goes: --password=X, NAME=X, "Header: X", and X after --password.
func redactArgs(args []string) {
	was := ""
	for i, a := range args {
		m := reSecretArg.FindStringSubmatch(a)
		switch {
		case reSecretFlag.MatchString(was) && isSecretName(was) && !strings.HasPrefix(a, "--"),
			(was == "-u" || was == "--user" || was == "--username") && strings.Contains(a, ":") && !isUserIDs(a):
			args[i] = "[redacted]"
		case reUserArg.MatchString(a) && !isUserIDs(a) && !reNotUserArg.MatchString(a):
			args[i] = "[redacted]"
		case m != nil && isSecretName(m[1]) && !isCount(m[1], m[2]):
			args[i] = m[1] + "[redacted]"
		default:
			args[i] = Redact(a)
		}
		was = a
	}
}
