package once

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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
	Dir    string                       // where the command runs
	Argv   []string                     // the command
	Env    []string                     // its environment, before JunkMaxxer adds its job limits
	Raw    bool                         // it runs without the job limits
	Commit bool                         // the commit and the tags matter too
	Ignore []string                     // folders and files, relative to the top of the project, that do not matter
	With   []string                     // files and folders, relative to Dir, that matter although they would not count
	Slow   func(files int, bytes int64) // told before many files have to be read
	Notes  string                       // folder to remember in what was read, so that the next look is quick ("" = none)
	Secret []byte                       // keys the hashes of environment values, which can be secrets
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

// Above these, looking costs more than it can save. Variables only for the tests.
var (
	mostFiles       = 100000
	mostBytes int64 = 512 << 20 // to read in one look; what was read before does not count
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

// judges are jm's commands that must never be answered from an earlier result.
var judges = set("check", "grade", "verify", "judge", "lab", "bench", "tune", "hwtest", "probe", "evolve", "once", "exec")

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
	var words []string
	for _, a := range l.Argv { // sh -c "cd x && pytest --lf" is one argument
		words = append(words, strings.FieldsFunc(a, func(r rune) bool { return strings.ContainsRune(" \t\r\n;&|()'\"`", r) })...)
	}
	for i, w := range words {
		if name, _, _ := strings.Cut(w, "="); stateful[name] {
			return Print{}, unsure("%s makes the run depend on earlier runs, or never end", name)
		}
		w = strings.ToLower(strings.TrimRight(w, `/\`))
		base := strings.TrimSuffix(w[strings.LastIndexAny(w, `/\`)+1:], ".exe")
		if base == "jm" && (i == 0 || i+1 < len(words) && judges[words[i+1]]) { // not: go test ./cmd/jm
			return Print{}, unsure("jm's own commands measure or judge, so they always run")
		}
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
	p := Print{Root: root, Env: envPrint(l.Env, root, os.Getenv("PATHEXT") != "", l.Secret)}
	notes := ""
	if l.Notes != "" {
		notes = filepath.Join(l.Notes, "seen-"+digest([]string{root})[:16]+".json")
	}
	l.Dir = dir
	var files []string
	var ferr, terr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); files, ferr = projectFiles(root, git, l, notes) }()
	go func() { defer wg.Done(); p.Tools, terr = toolPrint(l.Argv[0], dir, root) }()
	wg.Wait()
	if err := errors.Join(ferr, terr); err != nil {
		var u Unsure
		if errors.As(err, &u) {
			return p, u
		}
		return p, unsure("the project could not be read: %v", err)
	}
	if l.Commit {
		for _, args := range [][]string{{"rev-parse", "HEAD"}, {"for-each-ref", "refs/tags"}} {
			out, err := runGit(dir, args...)
			if err != nil {
				return p, unsure("the commit is not known: %v", err)
			}
			files = append(files, "commit "+string(out))
		}
	}
	p.Count = len(files)
	p.Files = digest(files)
	sub, err := filepath.Rel(root, dir)
	if err != nil {
		return p, err
	}
	cmd := append([]string{"jm-once/2", fmt.Sprint(l.Raw, l.Commit), runtime.GOOS, runtime.GOARCH, filepath.ToSlash(sub),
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
func envPrint(env []string, root string, fold bool, secret []byte) map[string]string {
	values := map[string][]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if fold { // Windows shells spell PATH in their own ways, and mean the same variable
			k = strings.ToUpper(k)
		}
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

var gitPlace = set("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_COMMON_DIR")

func runGit(dir string, args ...string) ([]byte, error) {
	c := exec.Command("git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.quotepath=false"}, args...)...)
	c.Dir = dir
	// No lock on the index: somebody may be committing right now.
	// Nor what a hook sets: it can name another repository or call a subfolder the project.
	for _, kv := range append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C") {
		if k, _, _ := strings.Cut(kv, "="); !gitPlace[strings.ToUpper(k)] {
			c.Env = append(c.Env, kv)
		}
	}
	var errb bytes.Buffer
	c.Stderr = &errb
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out, nil
}

// top finds the project: the folder around dir that Git manages, or else dir itself.
func top(dir string) (root string, git bool, err error) {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d, true, nil
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" {
		return "", false, unsure("GIT_DIR or GIT_WORK_TREE is set and there is no .git here, so jm cannot tell where the project ends")
	}
	return dir, false, nil
}

func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && filepath.IsLocal(rel)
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

// packages recognises a folder of installed packages and describes it by the lists its installer
// keeps, instead of by its tens of thousands of files.
func packages(dir string) (string, bool) {
	var found []string
	for _, m := range []string{".package-lock.json", ".modules.yaml", ".pnpm/lock.yaml", ".yarn-state.yml", ".yarn-integrity", "composer/installed.json"} {
		if sum, err := hashFile(filepath.Join(dir, filepath.FromSlash(m))); err == nil {
			found = append(found, m+" "+sum)
		}
	}
	if isVenv(dir) {
		cfg, err := hashFile(filepath.Join(dir, "pyvenv.cfg"))
		if err != nil {
			return "", false
		}
		found = append(found, "venv "+cfg)
		sites := []string{filepath.Join(dir, "Lib", "site-packages")}
		lib := filepath.Join(dir, "lib")
		es, _ := os.ReadDir(lib)
		for _, e := range es {
			sites = append(sites, filepath.Join(lib, e.Name(), "site-packages"))
		}
		for _, site := range sites {
			es, _ := os.ReadDir(site)
			for _, e := range es { // name-version.dist-info says what is installed
				n := e.Name()
				if strings.HasSuffix(n, ".pth") || strings.HasSuffix(n, ".egg-link") { // where editable installs point
					sum, _ := hashFile(filepath.Join(site, n))
					n += " " + sum
				}
				found = append(found, n)
			}
		}
	}
	if len(found) == 0 {
		return "", false
	}
	slices.Sort(found)
	return "packages " + digest(slices.Compact(found)), true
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
