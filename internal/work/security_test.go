package work

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A token is a yes to what was reviewed. Anything done in the area since makes it stale, also when
// the area is as large as before.
func TestTokenIsStaleOnceTheAreaChanged(t *testing.T) {
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	for name, change := range map[string]func(data string){
		"grew": func(data string) {
			os.WriteFile(data, make([]byte, 200), 0o600)
			os.Chtimes(data, old, old) // only the size tells
		},
		"same size, new content": func(data string) {
			os.WriteFile(data, []byte("0123456789"), 0o600)
			os.Chtimes(data, now, now)
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			mkArea(t, root, "exp", old, 10, true)
			o := Options{Root: root, Now: now}
			p, err := Build(o)
			if err != nil || len(p.Items) != 1 {
				t.Fatalf("%+v, %v", p, err)
			}
			data := filepath.Join(root, "exp", "data.bin")
			change(data)
			if _, err := Apply(o, p.Token); err == nil {
				t.Error("the token of the earlier review was accepted")
			}
			if !exists(data) {
				t.Error("work done after the review was removed")
			}
		})
	}
}

// The same for a finished task's scratch folder, whose own time doesn't change when a file in it is
// rewritten.
func TestScratchTokenIsStaleOnceAFileChanged(t *testing.T) {
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	for _, name := range []string{"data.bin", "meta.json"} { // no name is special in a scratch folder
		tasks := t.TempDir()
		scratch := filepath.Join(tasks, "task", "scratch")
		data := filepath.Join(scratch, name)
		if err := os.MkdirAll(scratch, 0o700); err != nil {
			t.Fatal(err)
		}
		write := func(text string, at time.Time) {
			t.Helper()
			if err := os.WriteFile(data, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{data, scratch} { // the folder keeps its old time throughout
				when := at
				if p == scratch {
					when = old
				}
				if err := os.Chtimes(p, when, when); err != nil {
					t.Fatal(err)
				}
			}
		}
		write("reviewed", old)
		o := Options{Root: t.TempDir(), Tasks: tasks, Scratch: true, Now: now}
		p, err := Build(o)
		if err != nil || len(p.Items) != 1 {
			t.Fatalf("%+v, %v", p, err)
		}
		write("replaced", now)
		if _, err := Apply(o, p.Token); err == nil || !exists(data) {
			t.Errorf("%s: work done after the review was removed: %v", name, err)
		}
		if p, err = Build(o); err != nil {
			t.Fatal(err)
		}
		if _, err := Apply(o, p.Token); err != nil || exists(data) {
			t.Errorf("%s: a new review is enough: %v", name, err)
		}
	}
}

// Removing an empty file changes neither the size nor the newest file, only the folder.
func TestScratchTokenIsStaleOnceAFileIsGone(t *testing.T) {
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	tasks := t.TempDir()
	scratch := filepath.Join(tasks, "task", "scratch")
	marker := filepath.Join(scratch, "marker")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	rest := filepath.Join(scratch, "rest")
	for _, p := range []string{marker, rest} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{marker, rest, scratch} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	o := Options{Root: t.TempDir(), Tasks: tasks, Scratch: true, Now: now}
	p, err := Build(o)
	if err != nil || len(p.Items) != 1 {
		t.Fatalf("%+v, %v", p, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(o, p.Token); err == nil || !exists(scratch) {
		t.Fatalf("the token of the earlier review was accepted: %v", err)
	}
}

// What can't be looked into can't be reviewed, so it is named and left alone, and the rest of the
// plan goes ahead.
func TestAFolderThatCannotBeReadToItsEndIsNotRemoved(t *testing.T) {
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	root, tasks := t.TempDir(), t.TempDir()
	mkArea(t, root, "closed", old, 10, true)
	mkArea(t, root, "open", old, 10, true)
	area, scratch := filepath.Join(root, "closed"), filepath.Join(tasks, "task", "scratch")
	for _, dir := range []string{area, scratch} {
		inner := filepath.Join(dir, "a-private")
		if err := os.MkdirAll(inner, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(inner, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(inner, 0o700) })
		if _, err := os.ReadDir(inner); err == nil {
			t.Skip("this user can read every folder")
		}
	}
	o := Options{Root: root, Tasks: tasks, Scratch: true, Now: now}
	p, err := Build(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || p.Items[0].Name != "open" || !slices.Equal(p.Unread, []string{area, scratch}) {
		t.Fatalf("items %+v, unreadable %v", p.Items, p.Unread)
	}
	if _, err := Apply(o, p.Token); err != nil || !exists(filepath.Join(area, "data.bin")) || !exists(scratch) || exists(filepath.Join(root, "open")) {
		t.Fatalf("%v", err)
	}
}

func TestTokenBelongsToOneFolder(t *testing.T) {
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	reviewed, other := t.TempDir(), t.TempDir()
	mkArea(t, reviewed, "exp", old, 10, true)
	mkArea(t, other, "exp", old, 10, true)
	p, err := Build(Options{Root: reviewed, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(Options{Root: other, Now: now}, p.Token); err == nil || !exists(filepath.Join(other, "exp")) {
		t.Fatalf("a token for one folder removed the area of the same name in another: %v", err)
	}
	if _, err := Apply(Options{Root: reviewed, Now: now}, p.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(Options{Root: reviewed, Now: now}, p.Token); err == nil {
		t.Fatal("a used token must not be accepted again")
	}
}

// A folder with another area's metadata (copied or renamed by hand) is not an area.
func TestAFolderWithSomeoneElsesMetadataIsNotListed(t *testing.T) {
	root := t.TempDir()
	mkArea(t, root, "exp", time.Now().Add(-time.Hour), 10, true)
	if err := os.Rename(filepath.Join(root, "exp"), filepath.Join(root, "kept-results")); err != nil {
		t.Fatal(err)
	}
	if p, err := Build(Options{Root: root, Now: time.Now()}); err != nil || len(p.Items) != 0 {
		t.Fatalf("%+v, %v", p.Items, err)
	}
}

func TestScratchCleaningKeepsProtectedAndLinkedFolders(t *testing.T) {
	tasks, outside := t.TempDir(), t.TempDir()
	keep := filepath.Join(tasks, "protected", "scratch")
	if err := os.MkdirAll(keep, 0o700); err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(outside, "precious.txt")
	os.WriteFile(precious, []byte("x"), 0o600)
	if err := os.MkdirAll(filepath.Join(tasks, "linked"), 0o700); err != nil {
		t.Fatal(err)
	}
	linkErr := os.Symlink(outside, filepath.Join(tasks, "linked", "scratch"))
	o := Options{Root: t.TempDir(), Tasks: tasks, Scratch: true, Now: time.Now(), Protect: []string{keep}}
	p, err := Build(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 0 || len(p.Protected) != 1 {
		t.Fatalf("items %+v, protected %v", p.Items, p.Protected)
	}
	if linkErr != nil {
		t.Skip("symlinks not available here:", linkErr)
	}
	link := filepath.Join(tasks, "linked", "scratch")
	if err := removeInside(tasks, link); err == nil || !exists(link) || !exists(precious) {
		t.Fatalf("a link must never be removed as if it were the folder: %v", err)
	}
}

func TestMarkOnlyReachesAreas(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	mkArea(t, parent, "outside", time.Now(), 10, false)
	if err := Mark(root, "../outside", true); err == nil {
		t.Error("a name that climbs out of the root was accepted")
	}
	if m, err := readMeta(filepath.Join(parent, "outside")); err != nil || m.Disposable {
		t.Fatalf("a folder outside the root was marked removable: %+v, %v", m, err)
	}
}

func TestProtectedWorkRootIsRefused(t *testing.T) {
	home, keep := t.TempDir(), t.TempDir()
	for _, root := range []string{keep, filepath.Join(keep, "work"), filepath.Dir(keep)} {
		if err := CheckRoot(home, root, []string{keep}); err == nil {
			t.Errorf("areas may be created in %s, which overlaps a protected location", root)
		}
	}
}
