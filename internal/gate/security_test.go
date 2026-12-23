package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/store"
)

// A seal that is there but cannot be read is a failure. "No seal" would read as a machine where
// the operator never made one, and damaging the file must not be a way to get there.
func TestADamagedSealFails(t *testing.T) {
	home, root := fixture(t)
	if _, err := Seal(home, root, time.Now()); err != nil {
		t.Fatal(err)
	}
	key, err := store.Key(home)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir(home, root), "seal.json")
	failed := func(how string) {
		t.Helper()
		if c, _, sealed := checkSeal(home, root, key); c.Status != Fail || sealed {
			t.Errorf("%s: %s %s", how, c.Status, c.Summary)
		}
	}
	for how, body := range map[string]string{"cut short": `{"root":`, "empty": ""} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		failed(how)
	}
	// Unreadable: a folder where the file was. This one through the whole check.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	failed("unreadable")
	if r := check(t, home, root); r.Verdict != "FAIL" || r.Sealed {
		t.Errorf("the verdict with a damaged seal is %s, sealed %v", r.Verdict, r.Sealed)
	}
}

func TestRepositoriesThatOverlapTheHomeAreRefused(t *testing.T) {
	_, root := fixture(t)
	for name, home := range map[string]string{
		"the home inside the repository": filepath.Join(root, "jm-home"),
		"the repository inside the home": filepath.Dir(root),
		"the same folder":                root,
	} {
		if _, err := Seal(home, root, time.Now()); err == nil || !strings.Contains(err.Error(), "overlaps") {
			t.Errorf("seal, %s: %v", name, err)
		}
		if _, _, err := Run(context.Background(), Options{Home: home, Root: root, LookPath: noLean}); err == nil || !strings.Contains(err.Error(), "overlaps") {
			t.Errorf("check, %s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(home, "key")); err == nil {
			t.Errorf("%s: a signing key was created", name)
		}
	}
}
