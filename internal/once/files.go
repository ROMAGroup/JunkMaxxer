package once

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/store"
)

// The project's files are read from disk, not asked of Git: Git calls a file unchanged when only
// its line endings, or what a filter such as LFS takes out, are different, and a check can see
// both. Git only says which files it ignores, because some of those are a tool's own cache.

// seen is what a file held when it was last read.
type seen struct {
	Size int64  `json:"s"`
	At   int64  `json:"t"` // its time of change, in ns
	Sum  string `json:"h"`
}

// settled is how old a file's time of change must be before its content is remembered: a second
// write within the clock's resolution would leave size and time as they are.
const settled = 3 * time.Second

type job struct {
	line, path string
	was        seen
}

type walker struct {
	root    string
	git     bool
	ignored map[string]bool // by Git; paths from the root
	skip    []string        // by the caller
	start   time.Time
	old     map[string]seen
	now     map[string]seen
	linked  map[visit]bool // folders that a link led to
	lines   []string
	jobs    []job
	files   int
	depth   int
	slow    func(files int, bytes int64)
}

// visit is a folder and what counted when it was read: another way of reading sees other files.
type visit struct {
	path string
	h    how
}

type how int

const (
	plain  how = iota // the project's own files: all count
	hidden            // ignored: caches and installed packages are recognised
	all               // asked for with -with: everything but .git counts
)

// projectFiles describes every file that counts, one line each. notes is where the content that was
// read is remembered ("" = nowhere).
func projectFiles(root string, git bool, l Look, notes string) ([]string, error) {
	w := &walker{root: root, git: git, ignored: map[string]bool{}, slow: l.Slow, start: time.Now(), old: map[string]seen{},
		now: map[string]seen{}, linked: map[visit]bool{}}
	if notes != "" {
		_ = readJSON(notes, &w.old) // no notes: everything is read
	}
	for _, i := range l.Ignore {
		w.skip = append(w.skip, strings.Trim(filepath.ToSlash(filepath.Clean(i)), "/"))
	}
	if git {
		if err := w.askGit("", root); err != nil {
			return nil, err
		}
	}
	if err := w.dir("", root, plain); err != nil {
		return nil, err
	}
	for _, name := range l.With {
		p := name
		if !filepath.IsAbs(p) {
			p = filepath.Join(l.Dir, p)
		}
		st, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("-with %s: %w", name, err)
		}
		label := "with " + filepath.ToSlash(name)
		if st.IsDir() {
			err = w.dir(label, p, all)
		} else {
			err = w.file(label, p, st)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := w.read(); err != nil {
		return nil, err
	}
	if notes != "" && !same(w.old, w.now) {
		if raw, err := json.Marshal(w.now); err == nil && os.MkdirAll(filepath.Dir(notes), 0o700) == nil {
			_ = store.WriteFileAtomic(notes, raw, 0o600) // lost notes only cost time
		}
	}
	slices.Sort(w.lines)
	return w.lines, nil
}

func same(a, b map[string]seen) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// askGit notes what Git ignores in one repository: the project, or a submodule in it.
func (w *walker) askGit(rel, path string) error {
	out, err := runGit(path, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return err
	}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			w.ignored[join(rel, strings.TrimSuffix(p, "/"))] = true
		}
	}
	return nil
}

func join(rel, name string) string {
	if rel == "" {
		return name
	}
	return rel + "/" + name
}

func (w *walker) skipped(rel string) bool {
	return slices.ContainsFunc(w.skip, func(i string) bool { return rel == i || strings.HasPrefix(rel, i+"/") })
}

func (w *walker) dir(rel, path string, h how) error {
	if w.depth++; w.depth > 100 {
		return unsure("%s goes too deep", rel)
	}
	defer func() { w.depth-- }()
	es, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, e := range es {
		name := e.Name() // as it is spelled on disk, which Git need not know
		sub, full, h := join(rel, name), filepath.Join(path, name), h
		if name == ".git" || h != all && w.skipped(sub) {
			continue
		}
		if h == plain && (!w.git || w.ignored[sub]) {
			h = hidden
		}
		if h == hidden && (caches[name] || strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".tsbuildinfo")) {
			continue
		}
		switch {
		case e.IsDir():
			err = w.folder(sub, full, h)
		case e.Type().IsRegular():
			var st fs.FileInfo
			// Not e.Info(): Windows updates the folder's own record of size and time late, for a file
			// that is still open or was changed through another hard link.
			if st, err = os.Lstat(full); err == nil {
				err = w.file(sub, full, st)
			}
		default:
			err = w.link(sub, full, h)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return unsure("%s went away while jm looked", sub)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) folder(rel, path string, h how) error {
	if h == hidden {
		if _, err := os.Stat(filepath.Join(path, "CACHEDIR.TAG")); err == nil && !isVenv(path) {
			return nil
		}
		if line, ok := packages(path); ok {
			w.lines = append(w.lines, rel+" "+line)
			return nil
		}
	}
	if h == plain && w.git {
		if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil { // a submodule, or a repository of its own
			if err := w.askGit(rel, path); err != nil {
				return err
			}
		}
	}
	return w.dir(rel, path, h)
}

func (w *walker) file(rel, path string, st fs.FileInfo) error {
	if w.files++; w.files > mostFiles {
		return unsure("there are more than %d files to compare; name folders that do not matter with -ignore", mostFiles)
	}
	line := rel + " file"
	if st.Mode()&0o111 != 0 {
		line = rel + " program"
	}
	is := seen{Size: st.Size(), At: st.ModTime().UnixNano()}
	if was, ok := w.old[path]; ok && was.Size == is.Size && was.At == is.At && was.Sum != "" {
		w.now[path] = was
		w.lines = append(w.lines, line+" "+was.Sum)
		return nil
	}
	w.jobs = append(w.jobs, job{line, path, is})
	return nil
}

// link describes what is neither a file nor a folder: mostly links, and on Windows junctions.
func (w *walker) link(rel, path string, h how) error {
	to, _ := os.Readlink(path)
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		w.lines = append(w.lines, rel+" leads nowhere: "+filepath.ToSlash(to))
		return nil
	}
	st, err := os.Stat(real)
	if err != nil {
		return err
	}
	name := filepath.ToSlash(real)
	if inside(w.root, real) { // another worktree has it elsewhere
		if to, err = filepath.Rel(w.root, real); err != nil {
			return err
		}
		name = "<project>/" + filepath.ToSlash(to)
	}
	w.lines = append(w.lines, rel+" leads to "+name)
	if st.Mode().IsRegular() {
		return w.file(rel, real, st)
	}
	if !st.IsDir() {
		return unsure("%s is not a file, a folder or a link to one", rel)
	}
	// The folder is read through the link, also when it is in the project: where it is, it can be
	// part of something that does not count.
	v := visit{real, h}
	if w.linked[v] {
		return nil // the line of the other link to it stands for both
	}
	// With an -ignore below this link, not everything behind it is read here, so another link to the
	// same folder has to be read too.
	w.linked[v] = !slices.ContainsFunc(w.skip, func(i string) bool { return strings.HasPrefix(i, rel+"/") })
	if h == plain { // its own .gitignore is not asked, so caches are known by their names
		if line, ok := packages(real); ok { // another checkout's node_modules
			w.lines = append(w.lines, rel+" "+line)
			return nil
		}
		return w.dir(rel, real, hidden)
	}
	return w.folder(rel, real, h)
}

// memorable says whether size and time will show the next change of a file that was was before it
// was read, and has this size and time after: it was not written meanwhile, nor just before.
func memorable(was seen, size int64, at, start time.Time) bool {
	return size == was.Size && at.UnixNano() == was.At && start.Sub(at) > settled
}

// readers is how many files are read at once. Most of the time goes on opening them, where a virus
// scanner looks at each: 16 took 1 ms for a small file where 4 took 2.6 ms. The price is up to 16
// open files and 16 busy threads for that time, and perhaps more seeks on a disk that spins (not
// measured); 4 here is the way back.
const readers = 16

// read hashes what is not known yet.
func (w *walker) read() error {
	var total int64
	for _, j := range w.jobs {
		total += j.was.Size
	}
	if total > mostBytes {
		return unsure("there are %d MB to read; name folders that do not matter with -ignore", total>>20)
	}
	if w.slow != nil && len(w.jobs) > 2000 {
		w.slow(len(w.jobs), total)
	}
	next := make(chan job)
	var mu sync.Mutex
	var failed error
	var wg sync.WaitGroup
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range next {
				sum, err := hashFile(j.path)
				after, serr := os.Stat(j.path)
				mu.Lock()
				if err = errors.Join(err, serr); err != nil {
					failed = errors.Join(failed, err)
				} else {
					w.lines = append(w.lines, j.line+" "+sum)
					j.was.Sum = sum
					if memorable(j.was, after.Size(), after.ModTime(), w.start) {
						w.now[j.path] = j.was
					}
				}
				mu.Unlock()
			}
		}()
	}
	for _, j := range w.jobs {
		next <- j
	}
	close(next)
	wg.Wait()
	return failed
}
