package once

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func gitErr(dir string, args ...string) error {
	c := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "protocol.file.allow=always"}, args...)...)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %w\n%s", args, err, out)
	}
	return nil
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if err := gitErr(dir, args...); err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, dir, name, text string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// template is one repository that every test copies: starting git takes a second on a busy PC.
var template = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "jm-once-")
	if err != nil {
		return "", err
	}
	for name, text := range map[string]string{"a.go": "package a\n", "sub/b.go": "package b\n",
		".gitignore": ".env\n/out/\n/node_modules/\n/target/\n__pycache__/\n/.venv/\n"} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(text), 0o644)); err != nil {
			return dir, err
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.autocrlf", "false"}, {"add", "."}, {"commit", "-q", "-m", "one"}} {
		if err := gitErr(dir, args...); err != nil {
			return dir, err
		}
	}
	return dir, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if dir, _ := template(); dir != "" {
		os.RemoveAll(dir)
	}
	os.Exit(code)
}

// project is a small repository with ignored files, and the look that a check in it would take.
func project(t *testing.T) (string, Look) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	from, err := template()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "p")
	err = filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		if to := filepath.Join(dir, rel); d.IsDir() {
			return os.MkdirAll(to, 0o755)
		} else if raw, err := os.ReadFile(p); err != nil {
			return err
		} else {
			return os.WriteFile(to, raw, 0o644)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir, Look{Dir: dir, Argv: []string{"git", "version"}, Env: []string{"A=1", "PWD=x"}}
}

func take(t *testing.T, l Look) Print {
	t.Helper()
	p, err := Take(l)
	if err != nil {
		t.Fatalf("no fingerprint: %v", err)
	}
	return p
}

func TestWhatMattersChangesTheKey(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string, l *Look){
		"an edit":             func(t *testing.T, d string, _ *Look) { put(t, d, "a.go", "package a // x\n") },
		"an edit in a folder": func(t *testing.T, d string, _ *Look) { put(t, d, "sub/b.go", "package c\n") },
		"a staged edit": func(t *testing.T, d string, _ *Look) {
			put(t, d, "a.go", "package a // x\n")
			git(t, d, "add", ".")
		},
		"a new file":     func(t *testing.T, d string, _ *Look) { put(t, d, "new.go", "package a\n") },
		"a deleted file": func(t *testing.T, d string, _ *Look) { os.Remove(filepath.Join(d, "a.go")) },
		"a file that Git was told not to look at": func(t *testing.T, d string, _ *Look) {
			git(t, d, "update-index", "--assume-unchanged", "a.go")
			put(t, d, "a.go", "package a // x\n")
		},
		"a skipped file that is there": func(t *testing.T, d string, _ *Look) {
			git(t, d, "update-index", "--skip-worktree", "a.go")
			put(t, d, "a.go", "package a // x\n")
		},
		"an ignored .env":             func(t *testing.T, d string, _ *Look) { put(t, d, ".env", "K=1\n") },
		"a file in an ignored folder": func(t *testing.T, d string, _ *Look) { put(t, d, "out/data.json", "{}\n") },
		"a cache's file asked for": func(t *testing.T, d string, l *Look) {
			put(t, d, "__pycache__/x", "1")
			l.With = []string{"__pycache__/x"}
		},
		"installed packages": func(t *testing.T, d string, _ *Look) { put(t, d, "node_modules/.package-lock.json", "{}") },
		"an argument":        func(_ *testing.T, _ string, l *Look) { l.Argv = append(l.Argv, "--build-options") },
		"the folder":         func(_ *testing.T, d string, l *Look) { l.Dir = filepath.Join(d, "sub") },
		"a variable":         func(_ *testing.T, _ string, l *Look) { l.Env = []string{"A=2"} },
		"a new variable":     func(_ *testing.T, _ string, l *Look) { l.Env = append(l.Env, "B=") },
		"the command itself": func(_ *testing.T, _ string, l *Look) { l.Argv = []string{"go", "version"} },
	} {
		t.Run(name, func(t *testing.T) {
			dir, l := project(t)
			before := take(t, l)
			change(t, dir, &l)
			if after := take(t, l); after.Key == before.Key {
				t.Errorf("the key stayed the same after %s", name)
			}
		})
	}
}

func TestWhatDoesNotMatterKeepsTheKey(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string, l *Look){
		"nothing": func(*testing.T, string, *Look) {},
		"the same text written again": func(t *testing.T, d string, _ *Look) {
			put(t, d, "a.go", "package a\n")
			later := time.Now().Add(time.Hour)
			os.Chtimes(filepath.Join(d, "a.go"), later, later)
		},
		"a commit without changes": func(t *testing.T, d string, _ *Look) {
			git(t, d, "commit", "-q", "--allow-empty", "-m", "two")
		},
		"a new terminal": func(_ *testing.T, _ string, l *Look) { l.Env = []string{"A=1", "PWD=y", "CLAUDE_CODE_SESSION_ID=7"} },
		"a tool's cache": func(t *testing.T, d string, _ *Look) { put(t, d, "sub/__pycache__/b.pyc", "1") },
		"a tagged cache": func(t *testing.T, d string, _ *Look) {
			put(t, d, "target/CACHEDIR.TAG", "x")
			put(t, d, "target/o", "1")
		},
		"an empty ignored folder": func(t *testing.T, d string, _ *Look) { os.MkdirAll(filepath.Join(d, "out"), 0o755) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, l := project(t)
			before := take(t, l)
			change(t, dir, &l)
			if after := take(t, l); after.Key != before.Key {
				t.Errorf("the key changed after %s: %s", name, before.Diff(after))
			}
		})
	}
}

// Agents run the tests, commit, and run them again; or work in several worktrees of one project.
func TestACommitAndAnotherWorktreeKeepTheKey(t *testing.T) {
	dir, l := project(t)
	put(t, dir, "a.go", "package a // new\n")
	put(t, dir, "c/new.go", "package c\n")
	put(t, dir, ".env", "K=1\n")
	l.Env = append(l.Env, "HERE="+dir)
	before := take(t, l)
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "two")
	if after := take(t, l); after.Key != before.Key {
		t.Errorf("committing changed the key: %s", before.Diff(after))
	}
	other := filepath.Join(t.TempDir(), "other")
	git(t, dir, "worktree", "add", "-q", other)
	l.Dir, l.Env = other, []string{"A=1", "HERE=" + take(t, Look{Dir: other, Argv: l.Argv}).Root}
	if there := take(t, l); there.Key == before.Key {
		t.Error("the other worktree has no .env, and yet the same key")
	}
	put(t, other, ".env", "K=1\n")
	first := take(t, Look{Dir: dir, Argv: l.Argv})
	if there := take(t, Look{Dir: other, Argv: l.Argv}); there.Key != first.Key {
		t.Errorf("a worktree with the same files has another key: %s", first.Diff(there))
	}
}

func TestIgnoreAndInstalledPackages(t *testing.T) {
	dir, l := project(t)
	l.Ignore = []string{"./out/"}
	put(t, dir, "node_modules/.package-lock.json", "{}")
	put(t, dir, ".venv/pyvenv.cfg", "version = 3")
	put(t, dir, ".venv/lib/python3.12/site-packages/x-1.0.dist-info/METADATA", "x")
	before := take(t, l)
	put(t, dir, "out/report.xml", "<x/>")
	put(t, dir, "node_modules/dep/index.js", "1") // the installer's own list says what is there
	if after := take(t, l); after.Key != before.Key {
		t.Errorf("an ignored folder counted: %s", before.Diff(after))
	}
	put(t, dir, ".venv/lib/python3.12/site-packages/y-2.0.dist-info/METADATA", "y")
	if after := take(t, l); after.Key == before.Key {
		t.Error("a newly installed Python package did not count")
	}
}

func TestWithoutGit(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a.txt", "1")
	put(t, dir, "deep/b.txt", "1")
	l := Look{Dir: dir, Argv: []string{"go", "version"}}
	before := take(t, l)
	if again := take(t, l); again.Key != before.Key {
		t.Error("two looks at the same files differ")
	}
	put(t, dir, "deep/b.txt", "2")
	if after := take(t, l); after.Key == before.Key {
		t.Error("an edit did not count")
	}
	defer func(n int64) { mostBytes = n }(mostBytes)
	mostBytes = 1
	if _, err := Take(l); !isUnsure(err) {
		t.Errorf("too much to read: %v", err)
	}
}

func isUnsure(err error) bool {
	var u Unsure
	return errors.As(err, &u)
}

func TestWhenItCannotTellItSaysSo(t *testing.T) {
	dir, l := project(t)
	for _, argv := range [][]string{{"pytest", "--lf"}, {"sh", "-c", "cd x && pytest --stepwise"}, {"vitest", "--watch=true"},
		{"jm", "check"}, {filepath.Join("bin", "jm.exe"), "bench"}, {"sh", "-c", "cd x; ./bin/jm check -strict"},
		{"go", "run", "./cmd/jm", "check"}, {"go", "run", "./cmd/jm/", "check"}, {"sh", "-c", "bin/jm.EXE check"}, {"no-such-program-here"}} {
		if _, err := Take(Look{Dir: dir, Argv: argv}); !isUnsure(err) {
			t.Errorf("%v: %v", argv, err)
		}
	}
	// Far more files than it wants to look at.
	defer func(n int) { mostFiles = n }(mostFiles)
	mostFiles = 1
	put(t, dir, "out/1", "")
	put(t, dir, "out/2", "")
	if _, err := Take(l); !isUnsure(err) {
		t.Errorf("too many ignored files: %v", err)
	}
	mostFiles = 1000
	l.With = []string{"no-such-file"}
	if _, err := Take(l); !isUnsure(err) || !strings.Contains(err.Error(), "no-such-file") {
		t.Errorf("-with a name that is not there: %v", err)
	}
	if _, err := Take(Look{Dir: dir, Argv: []string{"go", "test", "./cmd/jm"}}); err != nil {
		t.Errorf("testing a package that is called jm: %v", err)
	}
}

// A submodule's files are files of the project like any others, those that it ignores too.
func TestSubmodules(t *testing.T) {
	lib, _ := project(t)
	dir, l := project(t)
	git(t, dir, "submodule", "add", "-q", lib, "lib")
	git(t, dir, "commit", "-q", "-m", "lib")
	before := take(t, l)
	put(t, dir, "lib/a.go", "package a // changed\n")
	edited := take(t, l)
	mustDiffer(t, "an edit in a submodule", l, before)
	git(t, filepath.Join(dir, "lib"), "commit", "-q", "-am", "moved")
	if after := take(t, l); after.Key != edited.Key {
		t.Error("a commit in the submodule changed the key")
	}
	put(t, dir, "lib/__pycache__/x", "1")
	if after := take(t, l); after.Key != edited.Key {
		t.Error("a cache in the submodule counted")
	}
	put(t, dir, "lib/.env", "K=1\n")
	mustDiffer(t, "an ignored file in a submodule", l, edited)
}

func mustDiffer(t *testing.T, what string, l Look, before Print) {
	t.Helper()
	if after := take(t, l); after.Key == before.Key {
		t.Errorf("the key stayed the same after %s", what)
	}
}

// What Git does not call a change, but a check can see.
func TestWhatGitHides(t *testing.T) {
	t.Run("line endings", func(t *testing.T) {
		dir, l := project(t)
		put(t, dir, ".gitattributes", "* text=auto\n")
		git(t, dir, "add", ".")
		git(t, dir, "commit", "-q", "-m", "attr")
		before := take(t, l)
		put(t, dir, "a.go", "package a\r\n")
		mustDiffer(t, "LF became CRLF", l, before)
	})
	t.Run("a filter such as LFS", func(t *testing.T) {
		dir, l := project(t)
		put(t, dir, ".gitattributes", "*.bin filter=strip\n")
		put(t, dir, "x.bin", "pointer\n")
		git(t, dir, "config", "filter.strip.clean", "sed s/real/pointer/")
		git(t, dir, "add", ".")
		git(t, dir, "commit", "-q", "-m", "attr")
		before := take(t, l)
		put(t, dir, "x.bin", "real\n")
		mustDiffer(t, "the pointer became the content", l, before)
	})
	t.Run("the other spelling of a name", func(t *testing.T) {
		dir, l := project(t)
		git(t, dir, "config", "core.ignorecase", "true")
		before := take(t, l)
		if err := os.Rename(filepath.Join(dir, "a.go"), filepath.Join(dir, "A.go")); err != nil {
			t.Fatal(err)
		}
		mustDiffer(t, "a.go became A.go", l, before)
	})
	t.Run("a file in a conflict", func(t *testing.T) {
		dir, l := project(t)
		git(t, dir, "checkout", "-q", "-b", "other")
		git(t, dir, "rm", "-q", "a.go")
		git(t, dir, "commit", "-q", "-m", "del")
		git(t, dir, "checkout", "-q", "-")
		put(t, dir, "a.go", "package a // ours\n")
		git(t, dir, "commit", "-q", "-am", "ours")
		if gitErr(dir, "merge", "other") == nil {
			t.Fatal("no conflict")
		}
		before := take(t, l)
		put(t, dir, "a.go", "package a // edited\n")
		mustDiffer(t, "an edit of a file that they deleted", l, before)
	})
}

func TestTheCommitCountsWhenAskedFor(t *testing.T) {
	dir, l := project(t)
	l.Commit = true
	before := take(t, l)
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "two")
	mustDiffer(t, "a commit", l, before)
	before = take(t, l)
	git(t, dir, "tag", "v1")
	mustDiffer(t, "a tag", l, before)
}

func TestRawIsAnotherRun(t *testing.T) {
	_, l := project(t)
	before := take(t, l)
	l.Raw = true
	mustDiffer(t, "leaving out the job limits", l, before)
}

func TestVirtualEnvironments(t *testing.T) {
	dir, l := project(t)
	odd := filepath.Join(filepath.Dir(dir), "p[1]") // means something in a file pattern
	if err := os.Rename(dir, odd); err != nil {
		t.Fatal(err)
	}
	l.Dir = odd
	const site = ".venv/lib/python3.12/site-packages/"
	put(t, odd, ".venv/pyvenv.cfg", "version = 3")
	put(t, odd, ".venv/CACHEDIR.TAG", "uv writes one, and yet it is not a cache")
	put(t, odd, site+"x-1.0.dist-info/METADATA", "x")
	before := take(t, l)
	put(t, odd, site+"y-2.0.dist-info/METADATA", "y")
	mustDiffer(t, "a new package", l, before)
	put(t, odd, site+"e.pth", "/one")
	before = take(t, l)
	put(t, odd, site+"e.pth", "/two")
	mustDiffer(t, "an editable install that points elsewhere", l, before)
}

func TestTheVersionAFileChooses(t *testing.T) {
	_, l := project(t)
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("USERPROFILE", h)
	put(t, h, ".rustup/settings.toml", "default = stable")
	before := take(t, l)
	put(t, h, ".rustup/settings.toml", "default = nightly")
	mustDiffer(t, "another default toolchain", l, before)
}

func TestTheRightToRunAFile(t *testing.T) {
	dir, l := project(t)
	before := take(t, l)
	if err := os.Chmod(filepath.Join(dir, "a.go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "a.go")); err != nil || st.Mode()&0o100 == 0 {
		t.Skip("this file system has no such right")
	}
	mustDiffer(t, "chmod +x", l, before)
}

// The notes of what was read make the next look quick. They must not make it blind.
func TestRememberedFiles(t *testing.T) {
	dir, l := project(t)
	l.Notes = t.TempDir()
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, n := range []string{"a.go", "sub/b.go", ".gitignore"} {
		if err := os.Chtimes(filepath.Join(dir, n), old, old); err != nil {
			t.Fatal(err)
		}
	}
	plainKey := take(t, Look{Dir: l.Dir, Argv: l.Argv, Env: l.Env})
	before := take(t, l)
	notes, _ := filepath.Glob(filepath.Join(l.Notes, "seen-*.json"))
	if len(notes) != 1 {
		t.Fatalf("notes: %v", notes)
	}
	var m map[string]seen
	if err := readJSON(notes[0], &m); err != nil || len(m) != 3 {
		t.Fatalf("remembered %v, %v", m, err)
	}
	if again := take(t, l); again.Key != before.Key || plainKey.Key != before.Key {
		t.Error("remembering changed the key")
	}
	put(t, dir, "a.go", "package b\n") // as long as before, but written now
	mustDiffer(t, "an edit of the same length", l, before)
	if err := readJSON(notes[0], &m); err != nil {
		t.Fatal(err)
	}
	m = map[string]seen{}
	_ = readJSON(notes[0], &m)
	if _, ok := m[filepath.Join(take(t, l).Root, "a.go")]; ok {
		t.Error("a file that was written a moment ago is remembered; a second write could go unseen")
	}
	if err := os.WriteFile(notes[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustDiffer(t, "damaged notes", l, before) // a.go still is another one
}

// link makes a link to a folder: a symbolic one, or where that needs rights that this user has not, a
// junction, which is what Windows tools such as pnpm use.
func link(t *testing.T, to, at string) {
	t.Helper()
	if os.Symlink(to, at) == nil {
		return
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
		t.Skipf("no links here: %v %s", err, out)
	}
}

func TestLinkedFolders(t *testing.T) {
	t.Run("another checkout's packages", func(t *testing.T) {
		dir, l := project(t)
		outside := t.TempDir()
		put(t, outside, "mods/.package-lock.json", "1")
		link(t, filepath.Join(outside, "mods"), filepath.Join(dir, "node_modules"))
		before := take(t, l)
		put(t, outside, "mods/x/index.js", "1") // the installer's list says what is there
		if after := take(t, l); after.Key != before.Key {
			t.Error("a file of an installed package counted")
		}
		put(t, outside, "mods/.package-lock.json", "2")
		mustDiffer(t, "other packages behind the link", l, before)
	})
	t.Run("a folder outside", func(t *testing.T) {
		dir, l := project(t)
		outside := t.TempDir()
		put(t, outside, "data/x.txt", "1")
		link(t, filepath.Join(outside, "data"), filepath.Join(dir, "data"))
		before := take(t, l)
		put(t, outside, "data/x.txt", "2")
		mustDiffer(t, "an edit behind the link", l, before)
	})
	t.Run("a folder inside a cache of the project", func(t *testing.T) {
		dir, l := project(t)
		put(t, dir, "target/CACHEDIR.TAG", "x")
		put(t, dir, "target/fix/data.txt", "1")
		link(t, filepath.Join(dir, "target", "fix"), filepath.Join(dir, "fixtures"))
		before := take(t, l)
		put(t, dir, "target/fix/data.txt", "2")
		mustDiffer(t, "an edit behind the link", l, before)
	})
	t.Run("another folder of the project", func(t *testing.T) {
		dir, l := project(t)
		put(t, dir, "one/x", "same")
		put(t, dir, "two/x", "same")
		link(t, filepath.Join(dir, "one"), filepath.Join(dir, "current"))
		before := take(t, l)
		if err := os.Remove(filepath.Join(dir, "current")); err != nil {
			t.Fatal(err)
		}
		link(t, filepath.Join(dir, "two"), filepath.Join(dir, "current"))
		mustDiffer(t, "a link that leads elsewhere", l, before)
	})
	t.Run("the project itself", func(t *testing.T) {
		dir, l := project(t)
		link(t, dir, filepath.Join(dir, "sub", "self"))
		before := take(t, l) // ends
		put(t, dir, "a.go", "package a // x\n")
		mustDiffer(t, "an edit", l, before)
	})
	t.Run("asked for with -with", func(t *testing.T) {
		dir, l := project(t)
		outside := t.TempDir()
		put(t, outside, "mods/.package-lock.json", "1")
		put(t, outside, "mods/dep/index.js", "1")
		put(t, outside, "extra/y", "1")
		link(t, filepath.Join(outside, "mods"), filepath.Join(dir, "mods"))
		link(t, filepath.Join(outside, "mods"), filepath.Join(outside, "extra", "mods"))
		l.With = []string{filepath.Join(outside, "extra")}
		before := take(t, l)
		put(t, outside, "mods/dep/index.js", "2")
		mustDiffer(t, "an edit in a folder that was asked for", l, before)
	})
}

func TestAnIgnoreBelowOneOfTwoLinks(t *testing.T) {
	dir, l := project(t)
	outside := t.TempDir()
	put(t, outside, "gen/x.txt", "1")
	link(t, outside, filepath.Join(dir, "aaa"))
	link(t, outside, filepath.Join(dir, "bbb"))
	l.Ignore = []string{"aaa/gen"}
	before := take(t, l)
	put(t, outside, "gen/x.txt", "2")
	mustDiffer(t, "an edit behind the other link", l, before)
}

func TestLinkedFiles(t *testing.T) {
	dir, l := project(t)
	outside := t.TempDir()
	put(t, outside, "data", "1")
	if err := os.Symlink(filepath.Join(outside, "data"), filepath.Join(dir, "link")); err != nil {
		t.Skipf("no links here: %v", err)
	}
	before := take(t, l)
	put(t, outside, "data", "2")
	mustDiffer(t, "an edit behind the link", l, before)
	os.Remove(filepath.Join(outside, "data"))
	mustDiffer(t, "a link that leads nowhere", l, before)
}

// The other name of a file: Windows keeps an old size and time in this folder's own listing.
func TestAnEditThroughAnotherHardLink(t *testing.T) {
	dir, l := project(t)
	l.Notes = t.TempDir()
	up := filepath.Dir(dir)
	put(t, up, "elsewhere.txt", "one\n")
	in := filepath.Join(dir, "hard.txt")
	if err := os.Link(filepath.Join(up, "elsewhere.txt"), in); err != nil {
		t.Skip(err)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(in, old, old)
	take(t, l)
	before := take(t, l)
	put(t, up, "elsewhere.txt", "two, and longer\n")
	mustDiffer(t, "an edit through another hard link", l, before)
}

// Git sets GIT_DIR for the hooks it runs, and then calls the current folder the top of the project.
func TestInsideAHook(t *testing.T) {
	dir, l := project(t)
	t.Setenv("GIT_DIR", filepath.Join(dir, ".git"))
	l.Dir = filepath.Join(dir, "sub")
	before := take(t, l)
	put(t, dir, "a.go", "package a // edited\n")
	mustDiffer(t, "an edit above the folder", l, before)
	l.Dir = t.TempDir()
	if _, err := Take(l); !isUnsure(err) {
		t.Errorf("GIT_DIR, and no project here: %v", err)
	}
}

// A hook can also name another index. By that one, no file here is tracked, and a tracked file in a
// folder with a cache's name would be taken for a part of the cache.
func TestAnotherIndex(t *testing.T) {
	dir, l := project(t)
	put(t, dir, "__pycache__/kept.txt", "1")
	git(t, dir, "add", "-f", "__pycache__/kept.txt")
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "none"))
	before := take(t, l)
	put(t, dir, "__pycache__/kept.txt", "2")
	mustDiffer(t, "an edit of a tracked file", l, before)
}

func TestMemorable(t *testing.T) {
	now := time.Now()
	hour := now.Add(-time.Hour)
	was := seen{Size: 5, At: hour.UnixNano()}
	for _, c := range []struct {
		what string
		was  seen
		size int64
		at   time.Time
		want bool
	}{
		{"nothing happened", was, 5, hour, true},
		{"it grew while it was read", was, 6, hour, false},
		{"it was written while it was read", was, 5, hour.Add(time.Nanosecond), false},
		{"it was written just before", seen{Size: 5, At: now.Add(-time.Second).UnixNano()}, 5, now.Add(-time.Second), false},
		{"its time lies ahead", seen{Size: 5, At: now.Add(time.Hour).UnixNano()}, 5, now.Add(time.Hour), false},
	} {
		if got := memorable(c.was, c.size, c.at, now); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}

func TestItSaysWhenItReadsMuch(t *testing.T) {
	dir := t.TempDir()
	for i := range 2001 {
		put(t, dir, fmt.Sprintf("%d/%d", i%20, i), "")
	}
	told := 0
	l := Look{Dir: dir, Argv: []string{"go", "version"}, Slow: func(files int, _ int64) { told = files }}
	if take(t, l); told != 2001 {
		t.Errorf("told %d", told)
	}
}

func TestToolsArePartOfTheKey(t *testing.T) {
	bin, ext := t.TempDir(), ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	put(t, bin, "node"+ext, "v1")
	put(t, bin, "other"+ext, "v1")
	list := func(path string) string { return strings.Join(onPath(path, os.Getenv("PATHEXT")), "\n") }
	one := list(bin)
	if !strings.HasPrefix(one, "node ") || strings.Contains(one, "\n") {
		t.Fatalf("found: %q", one)
	}
	second := t.TempDir()
	put(t, second, "node"+ext, "hidden behind the first")
	if both := list(bin + string(os.PathListSeparator) + second); both != one {
		t.Errorf("the second node on PATH is not the one that runs: %q", both)
	}
	put(t, bin, "node"+ext, "v2 longer")
	if list(bin) == one {
		t.Error("another version of a tool did not count")
	}
}

// The environment can hold secrets, and records lie on disk.
func TestNoValueIsStored(t *testing.T) {
	e := envPrint([]string{"API_KEY=hunter2hunter2"}, "/p", true, []byte("k"))
	if len(e) != 1 || strings.Contains(e["API_KEY"], "hunter2") {
		t.Errorf("stored %v", e)
	}
	if f := envPrint([]string{"API_KEY=hunter2hunter2"}, "/p", true, []byte("another")); f["API_KEY"] == e["API_KEY"] {
		t.Error("the hash does not depend on this machine's key, so it could be looked up")
	}
}
