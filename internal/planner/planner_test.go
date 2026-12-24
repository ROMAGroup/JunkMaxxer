package planner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"junkmaxxer/internal/chunk"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/task"
)

// The test binary doubles as a task's command: it writes down what a governed command inside the
// task would take one job to need.
func TestMain(m *testing.M) {
	if len(os.Args) == 5 && os.Args[1] == "say-share" {
		said := []byte(fmt.Sprint(share.PerJobMB(os.Args[2])))
		if os.WriteFile(os.Args[3], said, 0o600) != nil || os.WriteFile(filepath.Join(os.Args[4], "out"), said, 0o600) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func manifest(t *testing.T, source, out string) task.Manifest {
	t.Helper()
	m := task.Manifest{ID: "job", Source: source, OutputDir: out, Split: "files", ChunkMB: 1, Command: []string{"jm-test-no-such-command"}}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	return m
}

// A task may not read from the home, write into it or a protected place, or write into its own
// input. Planning says so and running refuses, before any command is started.
func TestTasksStayOutOfTheHomeAndProtectedPlaces(t *testing.T) {
	home, keep, src := filepath.Join(t.TempDir(), "home"), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "in.dat"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(home, policy.Policy{RAMBudgetMB: 4096, ScratchBudgetGB: 10, OutputBudgetGB: 10, Protect: []string{keep}}); err != nil {
		t.Fatal(err)
	}
	if v, err := Assess(home, manifest(t, src, t.TempDir())); err != nil || !v.Feasible {
		t.Fatalf("control: an ordinary task must be feasible: %+v, %v", v, err)
	}
	for name, c := range map[string]struct{ source, out, want string }{
		"input is the home":       {home, "", "source overlaps"},
		"input holds the home":    {filepath.Dir(home), "", "source overlaps"},
		"output in the home":      {src, filepath.Join(home, "gate"), "grading home"},
		"output in a protected":   {src, filepath.Join(keep, "out"), "protected location"},
		"output inside the input": {src, filepath.Join(src, "out"), "overlaps the source"},
	} {
		t.Run(name, func(t *testing.T) {
			m := manifest(t, c.source, c.out)
			v, err := Assess(home, m)
			said := strings.Join(v.Blockers, "\n")
			if err != nil {
				said += err.Error()
			}
			if v.Feasible || !strings.Contains(said, c.want) {
				t.Errorf("plan: feasible %v, %q; want a refusal with %q", v.Feasible, said, c.want)
			}
			if _, err := Run(home, m, chunk.Options{}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("run: %v; want a refusal with %q", err, c.want)
			}
			if _, err := os.Stat(store.TasksDir(home)); err == nil {
				t.Error("a refused task left task state behind")
			}
		})
	}
}

func TestTheCommandsOfATaskGetItsShare(t *testing.T) {
	t.Setenv(share.EnvVar, "")
	home, src, said := filepath.Join(t.TempDir(), "home"), t.TempDir(), filepath.Join(t.TempDir(), "said")
	if err := os.WriteFile(filepath.Join(src, "in.dat"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(home, policy.Policy{RAMBudgetMB: 4096, ScratchBudgetGB: 10, OutputBudgetGB: 10}); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := manifest(t, src, "")
	m.MemMB, m.Command = 384, []string{exe, "say-share", home, said, "{out}"}
	if _, err := Run(home, m, chunk.Options{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(said); string(b) != "384" {
		t.Errorf("inside the task one job is said to need %q MB, want 384", b)
	}
}
