package report

import (
	"encoding/json"
	"html"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// put writes one state file under home, creating its folder.
func put(t *testing.T, home, rel string, lines ...any) {
	t.Helper()
	path := filepath.Join(home, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var out []byte
	for _, l := range lines {
		if s, ok := l.(string); ok {
			out = append(out, s...)
		} else {
			b, err := json.Marshal(l)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, b...)
		}
		out = append(out, '\n')
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

type obj = map[string]any

// diskHome writes the records a used machine has, in the layout ARCHITECTURE.md documents. They are
// written as plain JSON, not through the owning packages, so this test pins the file formats the
// report reads.
func diskHome(t *testing.T, now time.Time) string {
	t.Helper()
	home := t.TempDir()
	stamp := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }

	put(t, home, "control.json", obj{"enabled": true, "interval_sec": 120, "auto_apply": true,
		"agent": obj{"enabled": true, "provider": "api", "max_calls_per_day": 6}, "canary": obj{"argv": []string{"go", "test"}}})
	put(t, home, "policy.json", obj{"purpose": "build box", "ram_budget_mb": 4096, "cache_reserve_mb": 512, "scratch_budget_gb": 20,
		"device": obj{"name": "old-laptop", "os": "linux", "arch": "amd64", "cpu_cores": 2, "ram_total_mb": 8192, "storage_kind": "hdd"}})
	put(t, home, "daemon/status.json", obj{"pid": 77, "token": "tok", "started": stamp(time.Hour), "heartbeat": stamp(10 * time.Second),
		"state": "watching", "enabled": true, "cycles": 9, "proposer": "rule", "last_error": "canary timed out",
		"findings": []obj{{"kind": "cpu-slow", "severity": "warn", "summary": "slow", "cause": "heat"}}})
	put(t, home, "daemon/samples.jsonl",
		obj{"time": stamp(10 * time.Minute), "cpu_mb_s": 800, "fsync_median_ms": 2.0, "cost_ms": 150},
		obj{"time": stamp(5 * time.Minute), "cpu_mb_s": 700, "fsync_median_ms": 4.0, "cost_ms": 150},
		obj{"time": stamp(time.Minute), "cpu_mb_s": 600, "fsync_median_ms": 9.0, "cost_ms": 150})
	put(t, home, "daemon/service.log", "line one", "line two")
	put(t, home, "daemon/throttle.json", obj{"jobs_pct": 50, "until": now.Add(10 * time.Minute).Format(time.RFC3339), "why": "cpu slow"})
	put(t, home, "agent/calls.jsonl",
		obj{"time": stamp(time.Hour), "provider": "api", "purpose": "plan", "ok": true, "ms": 900},
		obj{"time": stamp(30 * time.Hour), "provider": "api", "purpose": "plan", "ok": true, "ms": 900})
	// An older report and a newer one: the newer must win. Phase data is free-form JSON.
	put(t, home, "hwtest/20261220-090000-aaaa0000/report.json", obj{"id": "20261220-090000-aaaa0000", "scale": "smoke"})
	put(t, home, "hwtest/20261221-090000-bbbb0000/report.json", obj{"id": "20261221-090000-bbbb0000", "scale": "standard",
		"started": stamp(3 * time.Hour), "finished": stamp(2 * time.Hour), "cpus": 2, "pressure_allowed": true,
		"phases": []obj{
			{"name": "cpu", "status": "ok", "seconds": 5.0, "data": obj{"single_mb_s": 800.0, "all_mb_s": 1500.0, "efficiency": 0.94, "threads": 2}},
			{"name": "oversub", "status": "failed", "seconds": 60.0, "error": "worker died", "data": obj{"governed": obj{"wall_sec": 30.0}, "raw_vs_governed_pct": 250.0}},
		},
		"findings":  []string{"governing wins"},
		"recommend": obj{"ram_budget_mb": 3500, "max_useful_jobs": 2, "storage": "hdd", "basis": []string{"knee at 4400 MB"}}})
	// An interrupted run newer than both has no report.json and must be skipped, not shown as empty.
	put(t, home, "hwtest/20261221-100000-cccc0000/phases.jsonl", obj{"name": "cpu"})
	put(t, home, "tune/gotest.json", obj{"name": "gotest", "argv": []string{"go", "test"}, "jobs": 3, "wall_sec": 12.5, "per_job_mb": 512,
		"cpus": 2, "time": stamp(24 * time.Hour), "stopped_on": "past the turn"})
	run := func(label string, wall float64, exit int) obj {
		return obj{"time": stamp(time.Hour), "label": label, "argv": []string{"go", "test"}, "wall_sec": wall, "exit_code": exit}
	}
	put(t, home, "bench/gotest.jsonl", run("before", 10, 0), run("before", 10, 0), run("before", 10, 0),
		run("after", 8, 0), run("after", 8, 0), run("after", 8, 0), run("after", 1, 1), "{not json")
	put(t, home, "lab/parser/target.json", obj{"name": "parser", "dir": t.TempDir(), "run": []string{"go", "test", "./..."}})
	put(t, home, "lab/parser/profile.json", obj{"time": stamp(5 * time.Hour), "target": "parser", "warm_median_sec": 4.5, "cold_sec": 9.0,
		"spread_pct": 6.0, "inefficiencies": []obj{{"kind": "idle-cores", "summary": "one thread", "mechanism": "serial", "try": []string{"x"}}}})
	// Receipts for two repositories: the newest across both is the one shown.
	check := func(id, root, verdict string) obj {
		return obj{"id": id, "time": stamp(time.Hour), "root": root, "verdict": verdict, "sealed": true, "wall_sec": 20.0, "sum_of_checks_sec": 33.0,
			"checks": []obj{{"name": "vet", "status": "pass", "seconds": 3.0, "summary": "clean"}}}
	}
	put(t, home, "gate/aaaa/receipt-20261221-110000-0001.json", check("20261221-110000-0001", `C:\src\older`, "FAIL"))
	put(t, home, "gate/bbbb/receipt-20261221-120000-0002.json", check("20261221-120000-0002", "/src/newer", "PASS"))
	put(t, home, "gate/bbbb/seal.json", obj{})
	return home
}

func TestFreshMachineRendersAndListsWhatIsNotSetUp(t *testing.T) {
	home := t.TempDir()
	s := Collect(home, fixtureNow)
	if ents, _ := os.ReadDir(home); len(ents) != 0 {
		t.Fatalf("collecting a report wrote into the home: %v", ents)
	}
	if len(s.Problems) != 0 || len(s.Attention) != 0 {
		t.Fatalf("a fresh machine has nothing wrong with it: problems %v, attention %v", s.Problems, s.Attention)
	}
	var missing []string
	for _, g := range s.NotSetUp {
		missing = append(missing, g.What)
		if g.How == "" {
			t.Errorf("%s is listed as not set up without saying how to start", g.What)
		}
	}
	if got, want := strings.Join(missing, " "), "policy service hwtest bench tune lab check"; got != want {
		t.Fatalf("not set up = %q, want %q", got, want)
	}
	text := Text(s, TextOptions{})
	page := HTML(s)
	agent, _, err := Agent(home, s, AgentOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range s.NotSetUp {
		if !strings.Contains(text, g.How) || !strings.Contains(page, html.EscapeString(g.How)) {
			t.Errorf("the dashboard or the page does not say how to set up %s", g.What)
		}
		if !strings.Contains(agent, "\n"+g.What+"\n") {
			t.Errorf("the agent format does not list %s as missing:\n%s", g.What, agent)
		}
	}
	if !strings.Contains(text, "jm off") || !strings.Contains(text, "service never started") || !strings.Contains(text, "check none") {
		t.Errorf("the status header of a fresh machine is wrong:\n%s", text)
	}
}

func TestCollectReadsEveryRecordOnDisk(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	s := Collect(diskHome(t, now), now)
	if len(s.Problems) != 0 {
		t.Fatalf("problems: %v", s.Problems)
	}
	if len(s.NotSetUp) != 0 {
		t.Fatalf("not set up: %v", s.NotSetUp)
	}
	sw := s.Switches
	if !sw.Enabled || !sw.Agent || !sw.AgentMayRun || !sw.AutoApply || !sw.Canary || sw.IntervalSec != 120 || sw.Provider != "api" || sw.MaxCallsPerDay != 6 {
		t.Errorf("switches: %+v", sw)
	}
	if sw.Calls24h != 1 {
		t.Errorf("agent calls in 24h = %d, want 1 (the 30h-old call is outside the window)", sw.Calls24h)
	}
	if sw.Throttle == nil || sw.Throttle.JobsPct != 50 {
		t.Errorf("throttle: %+v", sw.Throttle)
	}
	sv := s.Service
	if !sv.Known || !sv.Alive || sv.PID != 77 || sv.State != "watching" || sv.Cycles != 9 || sv.LastError != "canary timed out" || len(sv.Findings) != 1 || len(sv.Log) != 2 {
		t.Errorf("service: %+v", sv)
	}
	if p := s.Policy; p == nil || p.RAMBudgetMB != 4096 || p.JobRAMMB != 3584 || p.Device.CPUCores != 2 {
		t.Errorf("policy: %+v", p)
	}
	if w := s.Watch; w.Samples != 3 || w.CPU.Last != 600 || w.CPU.Median != 700 || w.CPU.Min != 600 || w.CPU.Max != 800 || w.Fsync.Last != 9 || len(w.CPU.Points) != 3 {
		t.Errorf("watch: %+v", w)
	}
	h := s.Hwtest
	if h == nil || h.ID != "20261221-090000-bbbb0000" {
		t.Fatalf("hardware test: want the newest finished report, got %+v", h)
	}
	if len(h.Phases) != 2 || len(h.Phases[0].Key) != 3 || h.Phases[0].Key[0].Value != 800 || h.Recommend.RAMBudgetMB != 3500 {
		t.Errorf("hardware test phases: %+v", h)
	}
	if k := h.Phases[1].Key; len(k) != 2 || k[0].Name != "governed" || k[0].Value != 30 {
		t.Errorf("a number nested in the phase data was not found: %+v", k)
	}
	if len(s.Tune) != 1 || s.Tune[0].Jobs != 3 {
		t.Errorf("tune: %+v", s.Tune)
	}
	if len(s.Bench) != 1 || s.Bench[0].Bad != 1 || len(s.Bench[0].Groups) != 2 {
		t.Fatalf("bench: %+v", s.Bench)
	}
	if g := s.Bench[0].Groups; !g[0].Baseline || g[1].Label != "after" || g[1].Failed != 1 || g[1].VsFirstPct >= 0 {
		t.Errorf("bench groups: %+v", g)
	}
	if len(s.Lab) != 1 || s.Lab[0].Profiled == nil || s.Lab[0].WarmSec != 4.5 || len(s.Lab[0].Inefficiencies) != 1 || s.Lab[0].Run[0] != "go" {
		t.Errorf("lab: %+v", s.Lab)
	}
	if g := s.Gate; g == nil || g.Verdict != "PASS" || g.Repo != "newer" || len(g.Checks) != 1 {
		t.Errorf("check: want the newest receipt across repositories, by name only, got %+v", g)
	}
	// What is wrong on this machine must lead the report.
	attention := strings.Join(s.Attention, "\n")
	for _, want := range []string{"canary timed out", "cpu-slow", "capped to 50%", "4096 but the last hardware test supports 3500", "phase oversub failed"} {
		if !strings.Contains(attention, want) {
			t.Errorf("attention does not mention %q:\n%s", want, attention)
		}
	}
}

func TestDamagedRecordsAreNamedAndTheReportStillRenders(t *testing.T) {
	home := t.TempDir()
	put(t, home, "control.json", "{broken")
	put(t, home, "policy.json", "{broken")
	put(t, home, "hwtest/20261221-090000-bbbb0000/report.json", "{broken")
	put(t, home, "tune/x.json", "{broken")
	put(t, home, "gate/aaaa/receipt-1.json", "{broken")
	s := Collect(home, fixtureNow)
	if s.Switches.Error == "" || s.Switches.Enabled {
		t.Errorf("a damaged control file must read as off, with the reason: %+v", s.Switches)
	}
	problems := strings.Join(s.Problems, "\n")
	for _, want := range []string{"policy", "hardware test", "tune profile x", "check receipt"} {
		if !strings.Contains(problems, want) {
			t.Errorf("problems do not name %q:\n%s", want, problems)
		}
	}
	if s.Policy != nil || s.Hwtest != nil || s.Gate != nil {
		t.Error("a damaged record was shown as if it were data")
	}
	if text := Text(s, TextOptions{}); !strings.Contains(text, "ATTENTION") || !strings.Contains(text, "unreadable") {
		t.Errorf("the dashboard hides the damage:\n%s", text)
	}
	if page := HTML(s); !strings.Contains(page, "Needs attention") {
		t.Error("the page hides the damage")
	}
	agent, _, err := Agent(home, s, AgentOptions{})
	if err != nil || !strings.Contains(agent, "pb:t\n") {
		t.Errorf("the agent format hides the damage (%v):\n%s", err, agent)
	}
}

func TestHistoryThatFailsItsSignatureIsFlagged(t *testing.T) {
	home := t.TempDir()
	put(t, home, "evolve/journal.jsonl", obj{"time": fixtureNow.Format(time.RFC3339), "id": "aa11", "status": "applied", "prev": "", "mac": "forged",
		"proposal": obj{"finding": "cpu-slow", "source": "agent", "action": obj{"kind": "throttle-jobs", "params": obj{"pct": 50}}}})
	put(t, home, "lab/p/target.json", obj{"name": "p", "dir": t.TempDir(), "run": []string{"true"}})
	put(t, home, "lab/p/experiments.jsonl", obj{"time": fixtureNow.Format(time.RFC3339), "target": "p", "variant": obj{"label": "fake-win"},
		"decision": obj{"verdict": "faster", "delta_pct": -90}, "mac": "forged"})
	s := Collect(home, fixtureNow)
	c := s.Corrections
	if c.Entries != 1 || c.ChainError == "" || c.Verified != 0 {
		t.Fatalf("an unsigned journal entry passed as verified: %+v", c)
	}
	if len(c.Recent) != 1 || c.Recent[0].Action != "throttle-jobs" || c.Recent[0].Params["pct"] != 50 || c.Counts["applied"] != 1 {
		t.Errorf("journal entry not read: %+v", c)
	}
	if len(s.Lab) != 1 || s.Lab[0].Forged != 1 || len(s.Lab[0].Recent) != 0 {
		t.Fatalf("a forged experiment must be counted and never shown as a result: %+v", s.Lab)
	}
	attention := strings.Join(s.Attention, "\n")
	if !strings.Contains(attention, "journal fails verification") || !strings.Contains(attention, "fail their signature") {
		t.Errorf("attention is silent about forged history:\n%s", attention)
	}
	if text := Text(s, TextOptions{}); strings.Contains(text, "fake-win") || !strings.Contains(text, "VERIFICATION FAILS") {
		t.Errorf("dashboard:\n%s", text)
	}
}

func TestCorrectionsAreCountedByWhereTheyEnded(t *testing.T) {
	home := t.TempDir()
	entry := func(id, status string) obj {
		return obj{"time": fixtureNow.Format(time.RFC3339), "id": id, "status": status, "proposal": obj{"action": obj{"kind": "advise"}}}
	}
	put(t, home, "evolve/journal.jsonl", entry("a", "proposed"), entry("b", "proposed"), entry("a", "applied"))
	c := Collect(home, fixtureNow).Corrections
	if c.Entries != 3 || c.Counts["proposed"] != 1 || c.Counts["applied"] != 1 {
		t.Fatalf("a correction proposed and then applied must count once, as applied: %+v", c)
	}
	if c.Recent[0].ID != "a" || c.Recent[0].Status != "applied" {
		t.Errorf("recent entries must be newest first: %+v", c.Recent)
	}
}

func TestSnapshotKeepsOnlyTheRecentEndOfHistory(t *testing.T) {
	home := t.TempDir()
	var lines []any
	for i := 0; i < MaxPoints+40; i++ {
		lines = append(lines, obj{"time": fixtureNow.Add(time.Duration(i) * time.Minute).Format(time.RFC3339), "cpu_mb_s": float64(i), "fsync_median_ms": 1.0})
	}
	put(t, home, "daemon/samples.jsonl", lines...)
	w := Collect(home, fixtureNow).Watch
	if w.Samples != MaxPoints+40 || len(w.CPU.Points) != MaxPoints {
		t.Fatalf("samples %d, points %d: want every sample counted and only the newest %d kept", w.Samples, len(w.CPU.Points), MaxPoints)
	}
	if w.CPU.Points[0] != 40 || w.CPU.Last != float64(MaxPoints+39) {
		t.Errorf("the kept points are not the newest ones: first %v last %v", w.CPU.Points[0], w.CPU.Last)
	}
}

func TestRecollectEqualsCollect(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	home := diskHome(t, now)
	first := Collect(home, now)
	later := now.Add(time.Minute)
	if a, b := Collect(home, later), Recollect(home, later, first); !reflect.DeepEqual(a, b) {
		t.Errorf("reusing the benchmark summaries changed the report:\n%+v\n%+v", a, b)
	}
}

func TestStampMovesWithTheRecordsAndTellsLedgersApart(t *testing.T) {
	home := diskHome(t, time.Now().UTC().Truncate(time.Second))
	put(t, home, "evolve/journal.jsonl", map[string]int{"seq": 1})
	rec, led := Stamp(home)
	if r, l := Stamp(home); r != rec || l != led {
		t.Error("the mark moved with nothing changed")
	}
	grow := func(parts ...string) {
		t.Helper()
		m, err := filepath.Glob(filepath.Join(append([]string{home}, parts...)...))
		if err != nil || len(m) == 0 {
			t.Fatalf("no file %v", parts)
		}
		f, err := os.OpenFile(m[0], os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString("\n"); err != nil {
			t.Fatal(err)
		}
	}
	grow("bench", "*.jsonl")
	r, l := Stamp(home)
	if r != rec || l == led {
		t.Error("a benchmark run must move the ledger mark only")
	}
	for _, parts := range [][]string{{"control.json"}, {"policy.json"}, {"daemon", "*"}, {"evolve", "*"}, {"tune", "*.json"},
		{"hwtest", "*", "report.json"}, {"gate", "*", "receipt-*.json"}, {"lab", "*", "*"}, {"agent", "*"}} {
		before, _ := Stamp(home)
		grow(parts...)
		if after, _ := Stamp(home); after == before {
			t.Errorf("a change to %v goes unnoticed", parts)
		}
	}
}
