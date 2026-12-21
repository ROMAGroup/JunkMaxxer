package hwtest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/probe"
)

// The test binary doubles as the worker process, as jm does for itself in production.
func TestMain(m *testing.M) {
	if os.Getenv("JM_HWTEST_WORKER") == "1" {
		os.Exit(Worker(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// tiny is a policy small enough that every phase finishes in well under a second.
func tiny(t *testing.T) Config {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		Home:       t.TempDir(),
		Policy:     policy.Policy{RAMBudgetMB: 8, ScratchBudgetGB: 1},
		Scale:      "smoke",
		Dir:        t.TempDir(),
		WorkerArgv: []string{exe},
		WorkerEnv:  []string{"JM_HWTEST_WORKER=1"},
	}
}

func status(rep Report, name string) PhaseResult {
	for _, p := range rep.Phases {
		if p.Name == name {
			return p
		}
	}
	return PhaseResult{}
}

func TestPlanKeepsPressureOffByDefaultAndValidates(t *testing.T) {
	cfg := tiny(t)
	phases, err := Plan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(phases) != len(PhaseNames) {
		t.Fatalf("%d phases, want %d", len(phases), len(PhaseNames))
	}
	for _, p := range phases {
		if p.Pressure && p.Skip == "" {
			t.Errorf("%s would push memory without -allow-pressure", p.Name)
		}
		if !p.Pressure && p.Skip != "" {
			t.Errorf("%s skipped: %s", p.Name, p.Skip)
		}
		if p.Name == "memory" && p.RAMMB > cfg.Policy.RAMBudgetMB/2 {
			t.Errorf("memory probe plans %d MB, over half the %d MB budget", p.RAMMB, cfg.Policy.RAMBudgetMB)
		}
	}
	cfg.Scale = "huge"
	if _, err := Plan(cfg); err == nil {
		t.Error("unknown scale accepted")
	}
	cfg.Scale, cfg.Only = "smoke", []string{"nope"}
	if _, err := Plan(cfg); err == nil {
		t.Error("unknown phase accepted")
	}
}

func TestSmokeRunWithoutPressure(t *testing.T) {
	cfg := tiny(t)
	var log bytes.Buffer
	cfg.Log = &log
	rep, err := Run(cfg)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	for _, name := range []string{"cpu", "thermal", "memory", "disk", "logflood", "chunk"} {
		if p := status(rep, name); p.Status != "ok" {
			t.Errorf("%s: %s %s %v", name, p.Status, p.Error, p.Notes)
		}
	}
	for _, name := range []string{"ramknee", "oversub"} {
		if p := status(rep, name); p.Status != "skipped" {
			t.Errorf("%s ran without -allow-pressure", name)
		}
	}
	for _, f := range []string{"report.json", "report.md", "phases.jsonl"} {
		if _, err := os.Stat(filepath.Join(rep.ReportDir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	if left, _ := os.ReadDir(cfg.Dir); len(left) != 0 {
		t.Errorf("work folder not cleaned up: %d entries left", len(left))
	}
	if left, _ := os.ReadDir(filepath.Join(cfg.Home, "tasks")); len(left) != 0 {
		t.Errorf("the test's task folder was left behind")
	}
	if len(rep.Findings) == 0 || len(rep.Recommend.Basis) == 0 {
		t.Errorf("no findings or recommendation basis: %+v", rep)
	}
	var back Report
	b, _ := os.ReadFile(filepath.Join(rep.ReportDir, "report.json"))
	if err := json.Unmarshal(b, &back); err != nil || back.ID != rep.ID {
		t.Errorf("report.json does not round-trip: %v", err)
	}
}

func TestSmokeRunWithTinyPressure(t *testing.T) {
	cfg := tiny(t)
	cfg.AllowPressure = true
	cfg.PressureMaxMB = 32
	cfg.Only = []string{"ramknee", "oversub"}
	var log bytes.Buffer
	cfg.Log = &log
	rep, err := Run(cfg)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	ramp := status(rep, "ramknee")
	r, ok := ramp.Data.(RampResult)
	if ramp.Status != "ok" || !ok || !r.ReachedMax || r.LastGoodMB != 32 || r.KneeMB != 0 {
		t.Fatalf("a 32 MB ramp must reach its limit with no knee: %+v %v", ramp, r)
	}
	over := status(rep, "oversub")
	if runtime.NumCPU() < 2 {
		if over.Status != "skipped" {
			t.Fatalf("with one CPU there is nothing to compare: %+v", over)
		}
		return
	}
	o, ok := over.Data.(OversubResult)
	if over.Status != "ok" || !ok || !o.RawFinished || o.Raw.Jobs <= o.Governed.Jobs || o.Governed.WallSec <= 0 {
		t.Fatalf("oversub: %+v %+v", over, o)
	}
	if status(rep, "cpu").Status != "skipped" {
		t.Error("-only did not skip unselected phases")
	}
}

func TestRunRefusesWorkFolderInsideHomeOrProtected(t *testing.T) {
	cfg := tiny(t)
	cfg.Dir = filepath.Join(cfg.Home, "x")
	if _, err := Run(cfg); err == nil {
		t.Error("work folder inside the home accepted")
	}
	cfg = tiny(t)
	cfg.Policy.Protect = []string{cfg.Dir}
	if _, err := Run(cfg); err == nil {
		t.Error("work folder in a protected location accepted")
	}
}

func TestTouchGivesUpWhenItsBudgetIsSpent(t *testing.T) {
	// Many references to one small buffer: a long pass over little real memory. Some clocks tick
	// only every few milliseconds, so the pass has to be long enough for the clock to move.
	one := make([]byte, 4*mb)
	held := make([][]byte, 50000)
	for i := range held {
		held[i] = one
	}
	start := time.Now()
	if _, aborted := touch(held, time.Millisecond); !aborted {
		t.Fatal("touch did not give up when its budget was spent")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("touch overran its budget by far")
	}
	if _, aborted := touch(held[:4], 0); aborted {
		t.Fatal("touch with no budget must finish")
	}
}

func TestWorkers(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "ramp.jsonl")
	if code := Worker([]string{"ramp", "-step-mb", "1", "-max-mb", "6", "-out", out}, os.Stdout, os.Stderr); code != 0 {
		t.Fatalf("ramp exit %d", code)
	}
	b, _ := os.ReadFile(out)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 7 || !strings.Contains(lines[6], `"done":true`) {
		t.Fatalf("ramp wrote %d lines: %s", len(lines), b)
	}
	bout := filepath.Join(dir, "build.json")
	if code := Worker([]string{"build", "-units", "4", "-unit-mb", "1", "-jobs", "2", "-passes", "1", "-out", bout}, os.Stdout, os.Stderr); code != 0 {
		t.Fatalf("build exit %d", code)
	}
	var br BuildResult
	b, _ = os.ReadFile(bout)
	if json.Unmarshal(bytes.TrimSpace(b), &br) != nil || br.PeakMB != 2 || br.Units != 4 {
		t.Fatalf("build result %s", b)
	}
	var flood bytes.Buffer
	if code := Worker([]string{"flood", "-mb", "1"}, &flood, os.Stderr); code != 0 || flood.Len() < mb || !strings.HasSuffix(flood.String(), "flood: done\n") {
		t.Fatalf("flood exit %d, %d bytes", code, flood.Len())
	}
	in, gz := filepath.Join(dir, "in"), filepath.Join(dir, "gz")
	os.MkdirAll(filepath.Join(in, "sub"), 0o700)
	os.WriteFile(filepath.Join(in, "sub", "a.txt"), bytes.Repeat([]byte("a"), 5000), 0o600)
	if code := Worker([]string{"gzip", in, gz}, os.Stdout, os.Stderr); code != 0 {
		t.Fatalf("gzip exit %d", code)
	}
	if st, err := os.Stat(filepath.Join(gz, "sub", "a.txt.gz")); err != nil || st.Size() == 0 || st.Size() >= 5000 {
		t.Fatalf("gzip output: %v %v", st, err)
	}
	var errOut bytes.Buffer
	for _, bad := range [][]string{{}, {"nope"}, {"ramp"}, {"build", "-units", "0"}, {"flood"}, {"gzip", "x"}} {
		if code := Worker(bad, os.Stdout, &errOut); code == 0 {
			t.Errorf("worker %v exited 0", bad)
		}
	}
}

func TestAnalyzeRecommendsBudgetFromKnee(t *testing.T) {
	rep := Report{Policy: policy.Policy{RAMBudgetMB: 2048}, Phases: []PhaseResult{
		{Name: "cpu", Status: "ok", Data: probe.CPUResult{Threads: 8, SingleMBs: 100, AllMBs: 300, Scaling: 3, Efficiency: 0.375}},
		{Name: "thermal", Status: "ok", Data: probe.SustainResult{Seconds: 120, FirstMBs: 300, LastMBs: 210, DecayPct: 30}},
		{Name: "ramknee", Status: "ok", Data: RampResult{KneeMB: 5376, LastGoodMB: 5120}, Notes: []string{"swapping began"}},
		{Name: "disk", Status: "failed", Error: "disk full"},
	}}
	analyze(&rep)
	if rep.Recommend.RAMBudgetMB != 4096 { // 80% of 5120, rounded down to 256
		t.Errorf("ram budget %d, want 4096", rep.Recommend.RAMBudgetMB)
	}
	if rep.Recommend.MaxUseful != 3 {
		t.Errorf("max useful jobs %d, want 3", rep.Recommend.MaxUseful)
	}
	all := strings.Join(rep.Findings, "\n")
	for _, want := range []string{"throttled", "FAILED: disk full", "beyond about 3"} {
		if !strings.Contains(all, want) {
			t.Errorf("findings lack %q:\n%s", want, all)
		}
	}
	md := Markdown(rep)
	if !strings.Contains(md, "jm policy set -ram-mb 4096") || !strings.Contains(md, "rollback: `jm policy set -ram-mb 2048`") {
		t.Errorf("markdown lacks the apply/rollback commands:\n%s", md)
	}
}
