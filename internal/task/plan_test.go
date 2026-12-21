package task

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func base() Manifest {
	return Manifest{ID: "t", Source: "/data", Split: "files", ChunkMB: 2048, OutputRatio: 0.1,
		MemMB: 1024, ThroughputMBs: 100, Command: []string{"x"}}
}

// A 200 GB SSD where the policy allows 190 GB of working space, plenty of RAM.
func ssd200() Host {
	return Host{RAMBudgetMB: 16384, ScratchBudget: 190 * GB, Jobs: 4}
}

func inv(total, largest int64, chunks int) Inventory {
	return Inventory{Bytes: total, Chunks: chunks, LargestChunk: largest}
}

func hasBlocker(v Verdict, sub string) bool {
	for _, b := range v.Blockers {
		if strings.Contains(b, sub) {
			return true
		}
	}
	return false
}

func TestTerabyteTaskOnSmallDiskIsChunkedAndFeasible(t *testing.T) {
	m := base()
	m.OutputDir = "/elsewhere" // 1 TB in, 100 GB out, outputs on a second drive
	h := ssd200()
	h.OutputBudget = 2000 * GB
	// 1 TB split into 2 GB chunks: 500 chunks.
	v := Plan(m, inv(1000*GB, 2*GB, 500), h)
	if !v.Feasible {
		t.Fatalf("1 TB in 2 GB chunks should be feasible: %v", v.Blockers)
	}
	if v.Concurrency < 1 || v.Concurrency > 4 {
		t.Errorf("concurrency = %d, want 1..4", v.Concurrency)
	}
	if v.PerChunkDisk > 190*GB {
		t.Errorf("per-chunk disk %d exceeds the budget", v.PerChunkDisk)
	}
}

func TestOutputsThatCannotFitAreSaidSo(t *testing.T) {
	m := base()
	m.OutputRatio = 1 // 1 TB out, all on the 190 GB budget
	v := Plan(m, inv(1000*GB, 2*GB, 500), ssd200())
	if v.Feasible || !hasBlocker(v, "outputs total") {
		t.Fatalf("1 TB of outputs on a 200 GB disk must be infeasible, got %+v", v)
	}
	if len(v.Advice) == 0 {
		t.Error("an infeasible verdict should say what would change the answer")
	}
}

func TestOutputVolumeRoutingMakesItFeasible(t *testing.T) {
	m := base()
	m.OutputRatio = 0.1 // 100 GB out
	m.OutputDir = "/external"
	h := ssd200()
	h.OutputBudget = 500 * GB
	if v := Plan(m, inv(1000*GB, 2*GB, 500), h); !v.Feasible {
		t.Fatalf("100 GB out on a 500 GB external drive should be feasible: %v", v.Blockers)
	}
}

func TestOneChunkTooBigForScratchIsBlocked(t *testing.T) {
	m := base()
	m.ChunkMB = 200 * 1024 // 200 GB input copies on a 190 GB budget
	m.OutputRatio = 0.5
	m.OutputDir = "/external"
	h := ssd200()
	h.OutputBudget = 10000 * GB
	v := Plan(m, inv(1000*GB, 200*GB, 5), h)
	if v.Feasible || !hasBlocker(v, "input copy needs") {
		t.Fatalf("a 200 GB input copy cannot fit a 190 GB scratch budget, got %+v", v)
	}
	if len(v.Advice) == 0 || !strings.Contains(strings.Join(v.Advice, " "), "chunk_mb of at most 194560") {
		t.Errorf("advice should name the largest chunk that fits, got %v", v.Advice)
	}
}

// Outputs are budgeted once. A chunk's output must not also be charged as its working space.
func TestOutputsAreNotCountedTwice(t *testing.T) {
	// Outputs on another drive: a 150 GB input copy fits a 190 GB scratch budget.
	m := base()
	m.ChunkMB = 150 * 1024
	m.OutputRatio = 0.5
	m.OutputDir = "/external"
	h := ssd200()
	h.OutputBudget = 10000 * GB
	if v := Plan(m, inv(1000*GB, 150*GB, 7), h); !v.Feasible || v.Concurrency != 1 {
		t.Fatalf("should be feasible with 1 job, got %+v", v)
	}
	// Read in place, outputs in scratch: 6 GB in, 6 GB out, 10 GB budget fits.
	n := base()
	n.Split, n.OutputRatio = "none", 1
	if v := Plan(n, inv(6*GB, 6*GB, 1), Host{RAMBudgetMB: 16384, ScratchBudget: 10 * GB, Jobs: 4}); !v.Feasible {
		t.Fatalf("6 GB of output fits a 10 GB budget when the input is read in place: %v", v.Blockers)
	}
	// Shared budget: 4 GB of input copies cannot sit beside 8 GB of outputs in 10 GB.
	s := base()
	s.OutputRatio = 1
	if v := Plan(s, inv(8*GB, 4*GB, 2), Host{RAMBudgetMB: 16384, ScratchBudget: 10 * GB, Jobs: 4}); v.Feasible {
		t.Fatalf("8 GB outputs + a 4 GB input copy exceed 10 GB, got %+v", v)
	}
}

func TestNotEnoughRAMIsBlockedAndChunkingDoesNotHelp(t *testing.T) {
	m := base()
	m.MemMB = 32 * 1024
	v := Plan(m, inv(10*GB, 2*GB, 5), ssd200())
	if v.Feasible || !hasBlocker(v, "RAM") {
		t.Fatalf("a job needing 32 GB on a 16 GB machine must be infeasible, got %+v", v)
	}
}

func TestDeadlineIsCheckedAgainstEstimate(t *testing.T) {
	m := base()
	m.OutputRatio = 0.01
	m.ThroughputMBs = 10
	m.DeadlineHours = 1
	// 1 TB at 10 MB/s with 4 jobs is far more than an hour.
	v := Plan(m, inv(1000*GB, 2*GB, 500), ssd200())
	if v.Feasible || !hasBlocker(v, "deadline") {
		t.Fatalf("a 1 TB task with a 1 h deadline at 10 MB/s must be infeasible, got %+v", v)
	}
	if v.EstimatedHours <= 1 {
		t.Errorf("EstimatedHours = %v, want > 1", v.EstimatedHours)
	}
}

func TestWholeTaskThatCannotBeChunkedIsBlocked(t *testing.T) {
	m := base()
	m.Split = "none"
	m.OutputRatio = 0.5 // 500 GB of outputs written by one process
	v := Plan(m, inv(1000*GB, 1000*GB, 1), ssd200())
	if v.Feasible || !hasBlocker(v, "outputs total") {
		t.Fatalf("an unchunkable task whose outputs don't fit must be infeasible, got %+v", v)
	}
}

func TestEmptySourceIsInfeasible(t *testing.T) {
	if v := Plan(base(), inv(0, 0, 0), ssd200()); v.Feasible {
		t.Fatal("an empty source has nothing to run")
	}
}

func TestMissingThroughputIsNoteNotBlocker(t *testing.T) {
	m := base()
	m.ThroughputMBs = 0
	m.OutputRatio = 0.01
	v := Plan(m, inv(10*GB, 2*GB, 5), ssd200())
	if !v.Feasible {
		t.Fatalf("missing throughput should not block: %v", v.Blockers)
	}
	if !strings.Contains(strings.Join(v.Notes, " "), "not estimated") {
		t.Errorf("notes should say time is not estimated: %v", v.Notes)
	}
}

func TestPlanReportsDataMovementCost(t *testing.T) {
	m := base()
	m.OutputRatio = 0.01
	v := Plan(m, inv(10*GB, 2*GB, 5), ssd200())
	if v.JMCopyBytes != 10*GB {
		t.Fatalf("JMCopyBytes = %d, want %d", v.JMCopyBytes, 10*GB)
	}
	notes := strings.Join(v.Notes, " ")
	if !strings.Contains(notes, "data movement") || !strings.Contains(notes, "split=none") {
		t.Fatalf("expected data-movement note with split=none advice, got %v", v.Notes)
	}

	m.Split = "none"
	m.OutputDir = "/external"
	h := ssd200()
	h.OutputBudget = 100 * GB
	v = Plan(m, inv(10*GB, 10*GB, 1), h)
	if v.JMCopyBytes != 0 {
		t.Fatalf("split none should not copy input: %d", v.JMCopyBytes)
	}
	if !strings.Contains(strings.Join(v.Notes, " "), "no jm copy") {
		t.Fatalf("expected no-copy note, got %v", v.Notes)
	}
}

func TestPrepareRejectsBadManifests(t *testing.T) {
	cases := map[string]func(*Manifest){
		"bad id":         func(m *Manifest) { m.ID = "../evil" },
		"no source":      func(m *Manifest) { m.Source = "" },
		"bad split":      func(m *Manifest) { m.Split = "shred" },
		"zero chunk":     func(m *Manifest) { m.ChunkMB = 0 },
		"no command":     func(m *Manifest) { m.Command = nil },
		"negative mem":   func(m *Manifest) { m.MemMB = -1 },
		"negative ratio": func(m *Manifest) { m.OutputRatio = -1 },
	}
	for name, mutate := range cases {
		m := base()
		mutate(&m)
		if err := m.Prepare(); err == nil {
			t.Errorf("%s: Prepare accepted an invalid manifest", name)
		}
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.json")
	body := `{"id":"x","source":"/d","split":"files","chunck_mb":1,"command":["c"]}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("a typo in a field name must be an error, not silently ignored")
	}
}

func TestHashChangesWithManifest(t *testing.T) {
	a, b := base(), base()
	b.ChunkMB = 1
	if a.Hash() == b.Hash() {
		t.Fatal("different manifests must hash differently")
	}
}
