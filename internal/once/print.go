package once

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Look says what to take the fingerprint of.
type Look struct {
	Dir    string   // where the command runs
	Argv   []string // the command
	Env    []string // its environment, before JunkMaxxer adds its job limits
	Ignore []string // folders and files, relative to the top of the project, that do not matter
	With   []string // files and folders outside the project, or that Git hides, that do matter
	Secret []byte   // keys the hashes of environment values, which can be secrets
}

// Print is the fingerprint: equal keys mean that everything looked at is equal.
type Print struct {
	Key     string            `json:"key"`
	What    string            `json:"what"` // the same command in the same project, whatever its files
	Files   string            `json:"files"`
	Tools   string            `json:"tools"`
	Env     map[string]string `json:"env"` // name to a short keyed hash of the value
	Count   int               `json:"count"`
	Root    string            `json:"root"`
	Seconds float64           `json:"seconds"`
}

// Unsure is why no fingerprint can be trusted. The command then simply runs.
type Unsure struct{ Why string }

func (u Unsure) Error() string { return u.Why }

func unsure(format string, a ...any) error { return Unsure{fmt.Sprintf(format, a...)} }

// Limits on what is read to look at files that Git does not track. Variables only for the tests.
var (
	contentBytes int64 = 64 << 20 // up to here their content counts, above it size and time
	contentFiles       = 5000
	mostFiles          = 50000 // above this, looking costs more than it can save
)

// caches are folders that tools fill for their own speed. A folder that holds a CACHEDIR.TAG
// (cachedir.tag's convention: Cargo, pytest, mypy and others write one) needs no name here.
var caches = set("__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".hypothesis", ".gradle", ".turbo",
	".parcel-cache", ".cache", ".nyc_output", ".eslintcache", ".coverage", ".DS_Store", "Thumbs.db", ".git", ".hg", ".svn")

// sessionVars differ between terminals and agent sessions and say nothing about a check.
var sessionVars = set("_", "PWD", "OLDPWD", "SHLVL", "TERM", "COLORTERM", "COLUMNS", "LINES", "WINDOWID", "WT_SESSION",
	"WT_PROFILE_ID", "SESSIONNAME", "SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY", "SSH_AUTH_SOCK", "SSH_AGENT_PID",
	"XDG_SESSION_ID", "TMUX", "TMUX_PANE", "STY", "PROMPT", "PS1", "TMP", "TEMP", "TMPDIR", "CLAUDECODE", "CLAUDE_PID",
	"CLAUDE_EFFORT", "AI_AGENT", "CURSOR_TRACE_ID", "GIT_EDITOR", "EDITOR", "VISUAL", "PAGER", "GIT_PAGER",
	"INVOCATION_ID", "JOURNAL_STREAM", "JM_SHARE")

var sessionPrefixes = []string{"CLAUDE_CODE_", "CLAUDE_AGENT_SDK_", "VSCODE_", "TERM_", "ITERM_", "KITTY_"}

// tools are the programs whose version decides most checks. A script or a wrapper such as npm does
// not show which of them it uses, so all that are on PATH count.
var tools = []string{"go", "node", "npm", "pnpm", "yarn", "bun", "deno", "python", "python3", "uv", "ruby", "php", "java",
	"javac", "mvn", "gradle", "dotnet", "rustc", "cargo", "gcc", "clang", "cc", "make", "cmake", "ninja", "lake", "lean",
	"elixir", "erl", "ghc", "swift", "dart", "flutter", "bash", "sh"}

// toolFiles choose the version behind a launcher whose own file stays the same.
var toolFiles = []string{".rustup/settings.toml", ".rustup/update-hashes", ".pyenv/version", ".tool-versions", ".nvmrc",
	".config/mise/config.toml", ".asdfrc", ".sdkman/candidates/java/current/release", ".npmrc", ".cargo/config.toml",
	".elan/settings.toml", ".elan/update-hashes"}

// stateful arguments make a run depend on what the last run left behind, or never end.
var stateful = set("--lf", "--last-failed", "--ff", "--failed-first", "--nf", "--new-first", "--sw", "--stepwise",
	"--watch", "--watchAll", "--onlyChanged", "--onlyFailures")

func set(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

// Take makes the fingerprint. An Unsure error means that the command has to run.
func Take(l Look) (Print, error) {
	start := time.Now()
	if len(l.Argv) == 0 {
		return Print{}, errors.New("no command")
	}
	for _, a := range l.Argv {
		for _, w := range strings.Fields(a) { // sh -c "pytest --lf" is one argument
			if name, _, _ := strings.Cut(w, "="); stateful[name] {
				return Print{}, unsure("%s makes the run depend on earlier runs, or never end", name)
			}
		}
	}
	if base := strings.TrimSuffix(filepath.Base(l.Argv[0]), ".exe"); base == "jm" {
		return Print{}, unsure("jm's own commands measure or judge, so they always run")
	}
	dir, err := filepath.Abs(l.Dir)
	if err != nil {
		return Print{}, err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	root, git, err := top(dir)
	if err != nil {
		return Print{}, err
	}
	p := Print{Root: root, Env: envPrint(l.Env, root, l.Secret)}
	var files, extra []string
	var ferr, xerr, terr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		var ignored []string
		if git {
			if files, ignored, ferr = tracked(root); ferr != nil {
				return
			}
		}
		extra, xerr = hidden(root, git, ignored, l.Ignore, l.With)
	}()
	go func() {
		defer wg.Done()
		p.Tools, terr = toolPrint(l.Argv[0], dir, root)
	}()
	wg.Wait()
	if err := errors.Join(ferr, xerr, terr); err != nil {
		for _, e := range []error{ferr, xerr, terr} {
			var u Unsure
			if errors.As(e, &u) {
				return p, u
			}
		}
		return p, unsure("the project could not be read: %v", err)
	}
	p.Count = len(files) + len(extra)
	p.Files = digest(append(append(files, "--"), extra...))
	sub, err := filepath.Rel(root, dir)
	if err != nil {
		return p, err
	}
	cmd := append([]string{"jm-once/1", runtime.GOOS, runtime.GOARCH, filepath.ToSlash(sub),
		strconv.Itoa(len(l.Argv))}, l.Argv...)
	cmd = append(append(append(cmd, "ignore"), l.Ignore...), "with")
	cmd = append(cmd, l.With...)
	var env []string
	for k, v := range p.Env {
		env = append(env, k+"="+v)
	}
	slices.Sort(env)
	p.What = digest(append(slices.Clone(cmd), root))[:16]
	p.Key = digest([]string{digest(cmd), p.Files, p.Tools, digest(env)})[:32]
	p.Seconds = time.Since(start).Seconds()
	return p, nil
}

// digest hashes a list so that no two different lists look alike.
func digest(parts []string) string {
	h := sha256.New()
	for _, s := range parts {
		fmt.Fprintf(h, "%d:%s,", len(s), s)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// envPrint covers every variable except those of the terminal and the agent's session. The project's
// own path is taken out of the values, so that two worktrees of one project look alike.
func envPrint(env []string, root string, secret []byte) map[string]string {
	values := map[string][]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		k = strings.ToUpper(k) // Windows shells spell PATH in their own ways
		if !ok || k == "" || sessionVars[k] || slices.ContainsFunc(sessionPrefixes, func(p string) bool { return strings.HasPrefix(k, p) }) {
			continue
		}
		for _, r := range []string{root, filepath.ToSlash(root)} {
			if len(r) > 3 { // not a drive or /
				v = strings.ReplaceAll(v, r, "<project>")
			}
		}
		values[k] = append(values[k], v)
	}
	out := map[string]string{}
	for k, vs := range values {
		slices.Sort(vs)
		m := hmac.New(sha256.New, secret)
		m.Write([]byte(digest(vs)))
		out[k] = hex.EncodeToString(m.Sum(nil)[:6])
	}
	return out
}

func runGit(dir string, stdin io.Reader, args ...string) ([]byte, error) {
	c := exec.Command("git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.quotepath=false"}, args...)...)
	c.Dir, c.Stdin = dir, stdin
	// No lock on the index: somebody may be committing right now.
	c.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	var errb bytes.Buffer
	c.Stderr = &errb
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out, nil
}

func fields(out []byte) []string {
	s := strings.TrimSuffix(string(out), "\x00")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x00")
}

// top finds the project: the folder around dir that Git manages, or else dir itself.
func top(dir string) (root string, git bool, err error) {
	if os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" {
		out, err := runGit(dir, nil, "rev-parse", "--show-toplevel")
		if err != nil {
			return "", false, unsure("GIT_DIR or GIT_WORK_TREE is set, and there is no project there: %v", err)
		}
		root, err = filepath.EvalSymlinks(filepath.FromSlash(strings.TrimRight(string(out), "\r\n")))
		return root, true, err
	}
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d, true, nil
		}
		if d == filepath.Dir(d) {
			return dir, false, nil
		}
	}
}

// tracked lists what Git knows about, as "mode blob path", and the paths that it ignores. A file that was changed or is new gets
// the blob it would have after `git add`, so a check that passed before a commit still counts after
// it. Git decides from its index which files to read, so an unchanged project is not read again.
func tracked(root string) (list, ignored []string, err error) {
	var index, status []byte
	var ierr, serr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); index, ierr = runGit(root, nil, "ls-files", "-s", "-v", "-z") }()
	go func() {
		defer wg.Done()
		status, serr = runGit(root, nil, "status", "--porcelain=v2", "-z", "--untracked-files=all", "--ignored=matching", "--no-renames", "--ignore-submodules=none")
	}()
	wg.Wait()
	if err := errors.Join(ierr, serr); err != nil {
		return nil, nil, err
	}
	have := map[string]string{} // path to "mode blob"
	var read []string           // paths whose content has to be hashed
	for _, e := range fields(index) {
		meta, path, ok := strings.Cut(e, "\t")
		f := strings.Fields(meta) // tag mode blob stage
		if !ok || len(f) != 4 {
			return nil, nil, unsure("git's list of files has a line that jm cannot read")
		}
		have[path] = f[1] + " " + f[2]
		if f[0] != "H" && f[0] != "M" { // skip-worktree or assume-unchanged: Git does not look at the file
			delete(have, path)
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path))); err == nil {
				read = append(read, path)
			}
		}
		if f[1] == "160000" {
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path), ".git")); err == nil {
				have[path] += " checked out"
			}
		}
	}
	for _, e := range fields(status) {
		kind, rest, _ := strings.Cut(e, " ")
		switch kind {
		case "?":
			read = append(read, rest)
		case "!":
			ignored = append(ignored, rest)
		case "1", "u":
			n := 7 // fields between the kind and the path
			if kind == "u" {
				n = 9
			}
			f := strings.SplitN(rest, " ", n+1)
			if len(f) != n+1 || len(f[0]) != 2 {
				return nil, nil, unsure("git's status has a line that jm cannot read")
			}
			path := f[n]
			if f[1][0] == 'S' && strings.Trim(f[1][2:], ".") != "" {
				return nil, nil, unsure("the submodule %s has changes of its own", path)
			}
			switch {
			case f[1][0] == 'S' && f[0][1] != '.':
				return nil, nil, unsure("the submodule %s is not at the commit it is recorded at", path)
			case f[0][1] == 'D':
				delete(have, path)
			case f[0][1] != '.':
				read = append(read, path)
			}
		default:
			return nil, nil, unsure("git's status has a line that jm cannot read")
		}
	}
	slices.Sort(read)
	read = slices.Compact(read)
	var names []string
	for _, path := range read {
		if strings.ContainsAny(path, "\n\r") {
			return nil, nil, unsure("a file name holds a line break")
		}
		if strings.HasSuffix(path, "/") {
			return nil, nil, unsure("%s is a repository of its own inside this one", path)
		}
		full := filepath.Join(root, filepath.FromSlash(path))
		st, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			delete(have, path) // a file that git status still saw, or one of an unfinished merge
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			to, err := os.Readlink(full)
			if err != nil {
				return nil, nil, err
			}
			have[path] = "120000 to " + filepath.ToSlash(to)
			continue
		}
		if !st.Mode().IsRegular() {
			return nil, nil, unsure("%s is neither a file nor a link", path)
		}
		have[path] = "100644 "
		if st.Mode()&0o100 != 0 {
			have[path] = "100755 "
		}
		names = append(names, path)
	}
	if len(names) > 0 {
		out, err := runGit(root, strings.NewReader(strings.Join(names, "\n")+"\n"), "hash-object", "--stdin-paths")
		if err != nil {
			return nil, nil, err
		}
		blobs := strings.Fields(string(out))
		if len(blobs) != len(names) {
			return nil, nil, unsure("git hashed %d of %d changed files", len(blobs), len(names))
		}
		for i, path := range names {
			have[path] += blobs[i]
		}
	}
	list = make([]string, 0, len(have))
	for path, what := range have {
		if strings.HasPrefix(what, "120000") {
			// The link is tracked, what it points at outside the project is not.
			if real, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(path))); err == nil && !inside(root, real) {
				return nil, nil, unsure("the link %s leads out of the project", path)
			}
		}
		list = append(list, what+" "+path)
	}
	slices.Sort(list)
	return list, ignored, nil
}

func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && filepath.IsLocal(rel)
}

// hidden lists what matters although Git does not track it: ignored files such as .env, ignored
// folders that are neither a tool's cache nor installed packages, and what the caller named.
func hidden(root string, git bool, ignored, ignore, with []string) ([]string, error) {
	h := &hider{root: root, git: git}
	for _, i := range ignore {
		h.ignore = append(h.ignore, strings.Trim(filepath.ToSlash(filepath.Clean(i)), "/"))
	}
	if git {
		for _, rel := range ignored {
			if err := h.add(strings.TrimSuffix(rel, "/"), filepath.Join(root, filepath.FromSlash(rel)), false); err != nil {
				return nil, err
			}
		}
	} else if err := h.walk(".", root); err != nil {
		return nil, err
	}
	for _, w := range with {
		p := w
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
			h.lines = append(h.lines, "with "+w+" is not there")
			continue
		}
		if err := h.add("with "+filepath.ToSlash(w), p, true); err != nil {
			return nil, err
		}
	}
	return h.finish()
}

type hidingFile struct {
	rel, path string
	size      int64
	at        time.Time
}

type hider struct {
	root   string
	git    bool
	ignore []string
	files  []hidingFile
	lines  []string
	depth  int
}

func (h *hider) ignored(rel string) bool {
	return slices.ContainsFunc(h.ignore, func(i string) bool { return rel == i || strings.HasPrefix(rel, i+"/") })
}

// add takes in one file or folder. named: the caller asked for it, so it is read whatever its name.
func (h *hider) add(rel, path string, named bool) error {
	base := filepath.Base(path)
	if !named && (h.ignored(rel) || caches[base] || strings.HasSuffix(base, ".pyc") || strings.HasSuffix(base, ".tsbuildinfo")) {
		return nil
	}
	st, err := os.Stat(path) // follows links: node_modules is often one to the main checkout
	if err != nil {
		if to, lerr := os.Readlink(path); lerr == nil {
			h.lines = append(h.lines, rel+" is a dead link to "+to)
			return nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil // gone since it was listed
		}
		return err
	}
	if st.IsDir() {
		if !named {
			if _, err := os.Stat(filepath.Join(path, "CACHEDIR.TAG")); err == nil && !isVenv(path) {
				return nil
			}
			if line, ok := packages(path); ok {
				h.lines = append(h.lines, rel+" "+line)
				return nil
			}
		}
		return h.walk(rel, path)
	}
	if !st.Mode().IsRegular() {
		h.lines = append(h.lines, rel+" "+st.Mode().String())
		return nil
	}
	if h.files = append(h.files, hidingFile{rel, path, st.Size(), st.ModTime()}); len(h.files) > mostFiles {
		return unsure("there are more than %d files that Git does not track; name folders that do not matter with -ignore", mostFiles)
	}
	return nil
}

func (h *hider) walk(rel, path string) error {
	if h.depth++; h.depth > 60 {
		return unsure("%s goes too deep, or holds a link to itself", rel)
	}
	defer func() { h.depth-- }()
	es, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, e := range es {
		sub := e.Name()
		if rel != "." {
			sub = rel + "/" + sub
		}
		if err := h.add(sub, filepath.Join(path, e.Name()), false); err != nil {
			return err
		}
	}
	return nil
}

func (h *hider) finish() ([]string, error) {
	var total int64
	for _, f := range h.files {
		total += f.size
	}
	read := total <= contentBytes && len(h.files) <= contentFiles
	if !h.git && !read {
		return nil, unsure("without Git, a project of %d files and %d MB takes too long to compare", len(h.files), total>>20)
	}
	for _, f := range h.files {
		if !read {
			h.lines = append(h.lines, fmt.Sprintf("%s %d %d", f.rel, f.size, f.at.UnixNano()))
			continue
		}
		sum, err := hashFile(f.path)
		if err != nil {
			return nil, err
		}
		h.lines = append(h.lines, f.rel+" "+sum)
	}
	slices.Sort(h.lines)
	return h.lines, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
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

func isVenv(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "pyvenv.cfg"))
	return err == nil
}

// packages recognises a folder of installed packages and describes it by the list its installer
// keeps, instead of by its tens of thousands of files.
func packages(dir string) (string, bool) {
	for _, m := range []string{".package-lock.json", ".modules.yaml", ".yarn-state.yml", ".yarn-integrity", "composer/installed.json"} {
		if sum, err := hashFile(filepath.Join(dir, filepath.FromSlash(m))); err == nil {
			return "packages " + m + " " + sum, true
		}
	}
	if !isVenv(dir) {
		return "", false
	}
	cfg, err := hashFile(filepath.Join(dir, "pyvenv.cfg"))
	if err != nil {
		return "", false
	}
	var names []string // name-version.dist-info says what is installed
	for _, pat := range []string{"Lib/site-packages/*", "lib/python*/site-packages/*"} {
		got, _ := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pat)))
		for _, g := range got {
			n := filepath.Base(g)
			if strings.HasSuffix(n, ".pth") { // where editable installs point
				sum, _ := hashFile(g)
				n += " " + sum
			}
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return "packages venv " + cfg + " " + digest(slices.Compact(names)), true
}

// toolPrint covers the command itself and the usual toolchains on PATH, by place, size and time.
func toolPrint(name, dir, root string) (string, error) {
	var out []string
	at := name
	if strings.ContainsAny(name, `/\`) {
		if !filepath.IsAbs(at) {
			at = filepath.Join(dir, at)
		}
	}
	path, err := exec.LookPath(at)
	if err != nil {
		return "", unsure("%s was not found", name)
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return "", unsure("%s: %v", name, err)
	}
	if inside(root, path) { // built here, so another worktree has its own copy
		sum, err := hashFile(path)
		if err != nil {
			return "", err
		}
		out = append(out, "command "+sum)
	} else {
		out = append(out, "command "+stamp(path))
	}
	out = append(out, onPath(os.Getenv("PATH"), os.Getenv("PATHEXT"))...)
	home, _ := os.UserHomeDir()
	conf, _ := os.UserConfigDir()
	places := []string{filepath.Join(conf, "go", "env")}
	for _, f := range toolFiles {
		places = append(places, filepath.Join(home, filepath.FromSlash(f)))
	}
	for i, p := range places {
		if es, err := os.ReadDir(p); err == nil {
			for _, e := range es {
				out = append(out, fmt.Sprintf("file %d %s", i, stamp(filepath.Join(p, e.Name()))))
			}
		} else if sum, err := hashFile(p); err == nil {
			out = append(out, fmt.Sprintf("file %d %s", i, sum))
		}
	}
	return digest(out), nil
}

// onPath finds the tools the way a shell does, but lists each folder once. Asking for each name in
// each folder is tens of thousands of file lookups on Windows, which took seconds on a busy PC.
func onPath(path, ext string) []string {
	want := map[string]bool{}
	for _, t := range tools {
		want[t] = true
	}
	exts := map[string]bool{}
	for _, e := range strings.Split(strings.ToLower(ext), ";") {
		exts[e] = e != ""
	}
	var out []string
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" || seen[dir] || !filepath.IsAbs(dir) {
			continue
		}
		seen[dir] = true
		es, _ := os.ReadDir(dir)
		var here []string
		for _, e := range es {
			name := e.Name()
			if len(ext) > 0 {
				name = strings.ToLower(name)
				if x := filepath.Ext(name); exts[x] {
					name = strings.TrimSuffix(name, x)
				}
			}
			if !want[name] || e.IsDir() {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if real, err := filepath.EvalSymlinks(p); err == nil {
				p = real
			}
			out = append(out, name+" "+stamp(p))
			here = append(here, name)
		}
		for _, name := range here { // the first folder that has it wins
			delete(want, name)
		}
	}
	return out
}

func stamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return path + " ?"
	}
	return fmt.Sprintf("%s %d %d", path, st.Size(), st.ModTime().UnixNano())
}

// Diff names what is not the same in another fingerprint of the same command.
func (p Print) Diff(q Print) string {
	var d []string
	if p.Files != q.Files {
		d = append(d, "the project's files")
	}
	if p.Tools != q.Tools {
		d = append(d, "a tool")
	}
	if len(d) == 0 {
		d = append(d, "something")
	}
	return strings.Join(d, " and ")
}
