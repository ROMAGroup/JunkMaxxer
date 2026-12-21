package cache

import (
	"errors"
	"strings"
	"testing"
)

func TestCatalogComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range Catalog() {
		if seen[e.Name] {
			t.Errorf("duplicate entry %s", e.Name)
		}
		seen[e.Name] = true
		if e.Holds == "" || e.Mechanism == "" || e.Maintain == "" || e.Measure == "" || e.Rollback == "" {
			t.Errorf("%s: every entry must explain what it holds, why it costs RAM, how to maintain, measure and roll back", e.Name)
		}
		if len(e.Stop) > 0 && e.StopCost == "" {
			t.Errorf("%s: an automated stop must state its cost (the next run starts cold)", e.Name)
		}
	}
}

// Rule 4 in code: automated maintenance uses a tool's own graceful stop, never kills processes,
// never purges the reclaimable OS cache, and never shuts down a VM with the user's work in it.
func TestStopCommandsAreSafe(t *testing.T) {
	banned := []string{"kill", "taskkill", "pkill", "killall", "drop_caches", "--shutdown", "rm", "del", "purge", "emptystandbylist"}
	for _, e := range Catalog() {
		if (e.Kind == OSFileCache || e.Kind == VMFileCache || e.Kind == Editor) && len(e.Stop) > 0 {
			t.Errorf("%s (%s) must not have an automated stop", e.Name, e.Kind)
		}
		for _, arg := range e.Stop {
			for _, b := range banned {
				if strings.EqualFold(arg, b) || strings.Contains(strings.ToLower(arg), b+" ") {
					t.Errorf("%s stop command %v contains banned %q", e.Name, e.Stop, b)
				}
			}
		}
		if len(e.Stop) > 0 && e.Stop[0] != e.Tool {
			t.Errorf("%s: stop must run the cache's own tool (%s), got %v", e.Name, e.Tool, e.Stop)
		}
	}
}

func TestOSCacheIsNeverPurged(t *testing.T) {
	e, ok := Find("os-file-cache")
	if !ok || len(e.Stop) != 0 || !strings.Contains(e.Maintain, "Do NOT purge") {
		t.Fatalf("os-file-cache must be documented as leave-alone: %+v", e)
	}
}

func TestDetect(t *testing.T) {
	fake := func(name string) (string, error) {
		if name == "gradle" {
			return "/bin/gradle", nil
		}
		return "", errors.New("not found")
	}
	for _, e := range Detect(Catalog(), fake) {
		want := e.Tool == "" || e.Tool == "gradle"
		if e.Installed != want {
			t.Errorf("%s installed=%v want %v", e.Name, e.Installed, want)
		}
	}
}

func TestStopToken(t *testing.T) {
	g, _ := Find("gradle-daemon")
	b, _ := Find("bazel-server")
	if StopToken(g, "/a") != StopToken(g, "/a") {
		t.Fatal("token not stable")
	}
	if StopToken(g, "/a") == StopToken(g, "/b") || StopToken(g, "/a") == StopToken(b, "/a") {
		t.Fatal("token must bind entry and directory")
	}
}
