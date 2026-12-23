// Package work manages experiment areas and task scratch space. Deletion is closed off by design:
//   - only directories this package created (with meta.json) are candidates, and nothing else is listed;
//   - an area is protected unless its owner marked it disposable, so a new or reused machine never
//     loses work by default;
//   - anything overlapping a protected location in policy.json is never removed;
//   - removal needs the token of the exact plan that was reviewed. If anything changed since, it refuses;
//   - links, and anything outside the root, are refused.
package work

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/store"
)

type Meta struct {
	Name       string    `json:"name"`
	Owner      string    `json:"owner,omitempty"`
	Purpose    string    `json:"purpose,omitempty"`
	Created    time.Time `json:"created"`
	LastUsed   time.Time `json:"last_used"`
	Disposable bool      `json:"disposable"`
}

type Entry struct {
	Meta
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`

	unread bool // part of it could not be read, so Bytes and LastUsed may be too low
}

// Root is where experiment areas live: JM_WORK if set, otherwise JM_HOME/work.
func Root(home string) string {
	if v := os.Getenv("JM_WORK"); v != "" {
		return v
	}
	return filepath.Join(home, "work")
}

// New creates an experiment area with its meta file. It refuses to reuse an existing name.
func New(root, name, owner, purpose string, disposable bool, now time.Time) (string, error) {
	if !store.ValidName(name) {
		return "", fmt.Errorf("area name %q must be letters, digits, '-' or '_'", name)
	}
	dir := filepath.Join(root, name)
	if _, err := os.Lstat(dir); err == nil {
		return "", fmt.Errorf("area %s already exists; clean it first", name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	m := Meta{Name: name, Owner: owner, Purpose: purpose, Created: now.UTC(), LastUsed: now.UTC(), Disposable: disposable}
	return dir, writeMeta(dir, m)
}

// List returns the areas this package created, least recently used first. Anything without a valid meta file is ignored.
func List(root string) ([]Entry, error) {
	dirents, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, d := range dirents {
		if !d.IsDir() || !store.ValidName(d.Name()) {
			continue
		}
		p := filepath.Join(root, d.Name())
		m, err := readMeta(p)
		if err != nil || m.Name != d.Name() {
			continue
		}
		// "Last used" is the newest change anywhere in the area, not just its creation time, so
		// -older-than never selects an area that is in active use.
		size, newest, err := measure(p, filepath.Join(p, "meta.json"))
		if newest.After(m.LastUsed) {
			m.LastUsed = newest.UTC()
		}
		out = append(out, Entry{Meta: m, Path: p, Bytes: size, unread: err != nil})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastUsed.Before(out[j].LastUsed) })
	return out, nil
}

// Mark sets whether an area may be cleaned. Areas start protected.
func Mark(root, name string, disposable bool) error {
	if !store.ValidName(name) {
		return fmt.Errorf("invalid area name %q", name)
	}
	dir := filepath.Join(root, name)
	m, err := readMeta(dir)
	if err != nil {
		return fmt.Errorf("%s is not a JunkMaxxer area: %w", name, err)
	}
	m.Disposable = disposable
	return writeMeta(dir, m)
}

// Options select what a cleaning plan covers.
type Options struct {
	Root      string        // experiment areas root
	Tasks     string        // task state root, where finished tasks keep scratch space
	Scratch   bool          // also include scratch space of finished tasks
	OlderThan time.Duration // only disposable areas untouched for at least this long (0 = any age)
	Now       time.Time
	Protect   []string // protected locations from policy.json
	Home      string   // JunkMaxxer home; areas overlapping it are never removed unless inside Home/work
}

// Item is one directory a plan would remove.
type Item struct {
	Kind  string    `json:"kind"` // area or scratch
	Name  string    `json:"name"`
	Path  string    `json:"path"`
	Bytes int64     `json:"bytes"`
	Last  time.Time `json:"last_used"`
}

// Plan lists what would be removed. Token identifies this exact list, with each item's size and
// newest change, so work done in an area after the review makes it stale; Apply requires it.
type Plan struct {
	Items     []Item   `json:"items"`
	Protected []string `json:"protected_skipped,omitempty"`
	// Unread are folders that could not be looked through to the end. What is in them, and whether
	// it changed since a review, is unknown, so they are never removed.
	Unread  []string `json:"unreadable_skipped,omitempty"`
	Bytes   int64    `json:"bytes"`
	Token   string   `json:"token"`
	Applied bool     `json:"applied"`
}

// Build lists what a cleaning would remove. It deletes nothing.
func Build(o Options) (Plan, error) {
	var p Plan
	entries, err := List(o.Root)
	if err != nil {
		return p, err
	}
	for _, e := range entries {
		if !e.Disposable {
			continue
		}
		if o.OlderThan > 0 && o.Now.Sub(e.LastUsed) < o.OlderThan {
			continue
		}
		if policy.Overlapping(o.Protect, e.Path) || overlapsHome(o.Home, e.Path) {
			p.Protected = append(p.Protected, e.Path)
			continue
		}
		if e.unread {
			p.Unread = append(p.Unread, e.Path)
			continue
		}
		p.Items = append(p.Items, Item{Kind: "area", Name: e.Name, Path: e.Path, Bytes: e.Bytes, Last: e.LastUsed})
	}
	if o.Scratch && o.Tasks != "" {
		if err := p.addScratch(o); err != nil {
			return p, err
		}
	}
	sort.Slice(p.Items, func(i, j int) bool { return p.Items[i].Path < p.Items[j].Path })
	for _, it := range p.Items {
		p.Bytes += it.Bytes
	}
	p.Token = tokenOf(p.Items)
	return p, nil
}

// Apply removes exactly the plan that token identifies. If the plan has changed since review, it
// removes nothing and says so.
func Apply(o Options, token string) (Plan, error) {
	if token == "" {
		return Plan{}, errors.New("a confirm token from the dry run is required; nothing was removed")
	}
	p, err := Build(o)
	if err != nil {
		return p, err
	}
	if p.Token != token {
		return p, fmt.Errorf("the set of removable items changed since the dry run (token now %s); review it again; nothing was removed", p.Token)
	}
	p.Applied = true
	p.Bytes = 0
	for _, it := range p.Items {
		if policy.Overlapping(o.Protect, it.Path) || (it.Kind == "area" && overlapsHome(o.Home, it.Path)) {
			return p, fmt.Errorf("%s is protected; nothing further was removed", it.Path)
		}
		base := o.Root
		if it.Kind == "scratch" {
			base = o.Tasks
			if _, err := os.Lstat(filepath.Join(filepath.Dir(it.Path), "run.lock")); err == nil {
				return p, fmt.Errorf("task %s started running; nothing further was removed", it.Name)
			}
		} else if _, err := readMeta(it.Path); err != nil {
			return p, fmt.Errorf("%s no longer has JunkMaxxer metadata; nothing further was removed", it.Path)
		}
		if err := removeInside(base, it.Path); err != nil {
			return p, err
		}
		p.Bytes += it.Bytes
	}
	return p, nil
}

// addScratch adds the scratch folders of finished tasks.
func (p *Plan) addScratch(o Options) error {
	dirs, err := os.ReadDir(o.Tasks)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if !d.IsDir() || !store.ValidName(d.Name()) {
			continue
		}
		taskDir := filepath.Join(o.Tasks, d.Name())
		if _, err := os.Lstat(filepath.Join(taskDir, "run.lock")); err == nil {
			continue
		}
		scratch := filepath.Join(taskDir, "scratch")
		fi, err := os.Lstat(scratch)
		if err != nil || !fi.IsDir() {
			continue
		}
		if policy.Overlapping(o.Protect, scratch) {
			p.Protected = append(p.Protected, scratch)
			continue
		}
		size, newest, err := measure(scratch, "")
		if err != nil {
			p.Unread = append(p.Unread, scratch)
			continue
		}
		if fi.ModTime().After(newest) { // empty, or something in it was removed since
			newest = fi.ModTime()
		}
		p.Items = append(p.Items, Item{Kind: "scratch", Name: d.Name(), Path: scratch, Bytes: size, Last: newest})
	}
	return nil
}

func tokenOf(items []Item) string {
	h := sha256.New()
	for _, it := range items {
		fmt.Fprintf(h, "%s|%s|%d|%d\n", it.Kind, it.Path, it.Bytes, it.Last.UnixNano())
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// removeInside deletes a directory only if it is strictly inside root and is a real directory, not a link.
func removeInside(root, p string) error {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("refusing to remove %s: it is not inside %s", p, root)
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("refusing to remove %s: not a plain directory", p)
	}
	return os.RemoveAll(p)
}

func readMeta(dir string) (Meta, error) {
	var m Meta
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	return m, nil
}

func writeMeta(dir string, m Meta) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteFileAtomic(filepath.Join(dir, "meta.json"), b, 0o600)
}

// overlapsHome reports whether an area path touches the JunkMaxxer home anywhere other than the
// home's own work folder. With JM_WORK pointed at a parent of the home, a folder holding the home
// (exams, keys, receipts) must never become removable.
func overlapsHome(home, path string) bool {
	if home == "" || !store.Overlaps(home, path) {
		return false
	}
	return !store.Inside(filepath.Join(home, "work"), path)
}

// CheckRoot refuses a work root where areas must not be created: a protected location, or the
// JunkMaxxer home outside its own work folder.
func CheckRoot(home, root string, protect []string) error {
	if policy.Overlapping(protect, root) {
		return fmt.Errorf("work root %s overlaps a protected location in policy.json", root)
	}
	if overlapsHome(home, root) {
		return fmt.Errorf("work root %s overlaps the JunkMaxxer home; use %s or a folder outside the home", root, filepath.Join(home, "work"))
	}
	return nil
}

// measure returns a folder's size and the newest modification time inside it. The folder itself
// and the file named by skip are left out: writing an area's meta.json, as marking it does,
// doesn't count as using the area. With an error, part of the folder could not be read and
// both are only what was seen.
func measure(dir, skip string) (int64, time.Time, error) {
	var total int64
	var newest time.Time
	var unread error
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		var info fs.FileInfo
		if err == nil {
			info, err = d.Info()
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed since its folder was listed
		}
		if err != nil {
			unread = err
			return nil // the rest still counts
		}
		if p == dir || p == skip {
			return nil
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if d.Type().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, newest, errors.Join(unread, err)
}
