package advise

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
)

// --- fixtures ---

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture is a home and a small Go program registered as the lab target "app".
func fixture(t *testing.T) (home string, tg lab.Target) {
	t.Helper()
	home = t.TempDir()
	dir := filepath.Join(t.TempDir(), "app")
	write(t, filepath.Join(dir, "go.mod"), "module app\n\ngo 1.22\n")
	write(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() {}\n")
	if err := lab.Save(home, nil, lab.Target{Name: "app", Dir: dir, Run: []string{"go", "test", "./..."}}); err != nil {
		t.Fatal(err)
	}
	tg, err := lab.Load(home, "app")
	if err != nil {
		t.Fatal(err)
	}
	return home, tg
}

func putProfile(t *testing.T, home string, p lab.Profile) {
	t.Helper()
	d, err := lab.TargetDir(home, p.Target)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p)
	write(t, filepath.Join(d, "profile.json"), string(b))
}

func profile(kinds ...string) lab.Profile {
	p := lab.Profile{
		Time: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), Target: "app", CPUs: 4, ColdSec: 9, WarmSec: 3,
		WarmMaxSec: 4, SpreadPct: 25, CPUPerWall: 0.4, OneThreadSec: 2.5, OutputMB: 40, Runs: 6,
	}
	for _, k := range kinds {
		p.Inefficiencies = append(p.Inefficiencies, lab.Inefficiency{Kind: k, Summary: "measured " + k, Mechanism: "why " + k})
	}
	return p
}

// fakeRun stands in for running the workload: a time per set of settings, ten seconds otherwise.
type fakeRun struct {
	times map[string]float64
	envs  []string
}

func (f *fakeRun) run(_ []string, _ string, env []string, _ time.Duration) (lab.Sample, error) {
	key := strings.Join(env, ",")
	f.envs = append(f.envs, key)
	sec, ok := f.times[key]
	if !ok {
		sec = 10
	}
	return lab.Sample{WallSec: sec + 0.05*float64(len(f.envs)%3), CPUPerWall: 1, OutputSHA: "same"}, nil
}

func labFor(home string, f *fakeRun) lab.Lab {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	return lab.Lab{Home: home, Run: f.run, Now: func() time.Time { now = now.Add(time.Second); return now }}
}

// fakeAgent answers with a fixed text and records what it was sent.
type fakeAgent struct {
	answer         string
	err            error
	explore        bool // whether it can read files itself
	system, prompt string
	asked          int
	exploredDir    string
}

func (f *fakeAgent) Ask(_ context.Context, system, prompt string) (string, error) {
	f.asked++
	f.system, f.prompt = system, prompt
	return f.answer, f.err
}
func (f *fakeAgent) Describe() string { return "fake" }
func (f *fakeAgent) CanExplore() bool { return f.explore }
func (f *fakeAgent) Explore(_ context.Context, dir, system, prompt string) (string, error) {
	f.exploredDir, f.system, f.prompt = dir, system, prompt
	return f.answer, f.err
}

func agentOn() control.Control {
	return control.Control{Enabled: true, Agent: control.Agent{Enabled: true, Provider: control.ProviderCommand, Command: []string{"fake"}, MaxCallsPerDay: 5, TimeoutSec: 30}}
}

func with(f *fakeAgent) func(control.Agent) (agent.Client, error) {
	return func(control.Agent) (agent.Client, error) { return f, nil }
}

func hasNote(notes []string, part string) bool {
	return slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, part) })
}

// --- the allowlist ---

func TestEveryInefficiencyKindHasARule(t *testing.T) {
	for _, k := range lab.Kinds {
		if ruleFor[k] == nil {
			t.Errorf("the lab can report %q and no rule answers it", k)
		}
	}
	if len(ruleFor) != len(lab.Kinds) {
		t.Errorf("%d rules for %d kinds: a rule answers a kind the lab never reports", len(ruleFor), len(lab.Kinds))
	}
}

func TestCheckEnvAcceptsOnlyPlainValuesOfKnownSettings(t *testing.T) {
	good := [][]string{
		lab.OneThreadEnv(), // the lab's own one-thread run must stay expressible as advice
		{"GOMAXPROCS=2"}, {"GOGC=200"}, {"GOMEMLIMIT=512MiB"}, {"GOMEMLIMIT=2GiB"}, {"MAKEFLAGS=-j2"},
		{"NODE_OPTIONS=--max-old-space-size=512"}, {"GOFLAGS=-p=1"}, {"CARGO_BUILD_JOBS=2", "RAYON_NUM_THREADS=2"},
	}
	for _, env := range good {
		if why := CheckEnv(env); why != "" {
			t.Errorf("%v refused: %s", env, why)
		}
	}
	// Each of these would run someone's code, change what is built, or is simply not a setting.
	bad := [][]string{
		{"LD_PRELOAD=/tmp/x.so"}, {"PATH=/tmp"}, {"PYTHONSTARTUP=x.py"}, {"RUSTC_WRAPPER=/tmp/x"},
		{"NODE_OPTIONS=--require ./x.js"}, {"NODE_OPTIONS=--max-old-space-size=512 --require=./x.js"},
		{"GOFLAGS=-toolexec=/tmp/x"}, {"GOFLAGS=-p=1 -toolexec=/tmp/x"}, {"MAKEFLAGS=-j2 --eval=x"},
		{"gomaxprocs=2"}, {"GOMAXPROCS"}, {"GOMAXPROCS=0"}, {"GOMAXPROCS=2;calc"}, {"GOMAXPROCS=$(id)"},
		{"GOMAXPROCS=2", "GOMAXPROCS=3"}, {"GOGC=off"}, {"GOMEMLIMIT=1MiB"}, {"GOMAXPROCS= 2"}, {"=2"},
	}
	for _, env := range bad {
		if CheckEnv(env) == "" {
			t.Errorf("%v accepted", env)
		}
	}
	for _, k := range Knobs() {
		if k.Name == "" || k.What == "" {
			t.Errorf("a setting is listed without its name or what it does: %+v", k)
		}
	}
}

func TestLabelIsAValidStableName(t *testing.T) {
	long := []string{"GOMAXPROCS=2", "GOFLAGS=-p=2", "CARGO_BUILD_JOBS=2", "RAYON_NUM_THREADS=2", "MAKEFLAGS=-j2", "OMP_NUM_THREADS=2"}
	for _, env := range [][]string{{"GOMAXPROCS=2"}, lab.OneThreadEnv(), long, {"NODE_OPTIONS=--max-old-space-size=512"}} {
		l := Label(env)
		if !store.ValidName(l) {
			t.Errorf("Label(%v) = %q is not a name the lab accepts", env, l)
		}
		back := slices.Clone(env)
		slices.Reverse(back)
		if Label(back) != l {
			t.Errorf("the same settings in another order got another label: %q, %q", l, Label(back))
		}
	}
	if Label([]string{"GOMAXPROCS=2"}) != "adv-gomaxprocs-2" {
		t.Errorf("short label = %q", Label([]string{"GOMAXPROCS=2"}))
	}
	other := slices.Clone(long)
	other[0] = "GOMAXPROCS=3"
	if Label(long) == Label(other) {
		t.Error("two different long lists share a label")
	}
}

// --- what the program is made of ---

func TestToolOfSeesThroughWrappers(t *testing.T) {
	for want, run := range map[string][]string{
		"go":     {"go", "test", "./..."},
		"make":   {"/usr/bin/make", "-j2"},
		"gmake":  {"sh", "-c", "gmake -j2 all"},
		"cargo":  {"env", "FOO=1", "cargo", "build"},
		"npm":    {"cmd", "/c", "npm", "test"},
		"python": {"timeout", "30", "python", "x.py"},
		"pytest": {"jm", "exec", "-jobs", "2", "--", "pytest", "-q"},
		"bash":   {"bash"},
		"ctest":  {`C:\Program Files\CMake\bin\ctest.exe`, "-j", "2"},
		"cmake":  {"cmd", "/c", `C:\Program Files\CMake\bin\cmake.exe`, "--build", "."},
		"tool":   {"/opt/my tools/tool", "run"},
		"":       nil,
	} {
		if got := toolOf(run); got != want {
			t.Errorf("toolOf(%q) = %q, want %q", run, got, want)
		}
	}
}

func TestStackNamesMatchTheSurvey(t *testing.T) {
	// stackOf looks languages and build files up by name. A name the survey never produces would
	// make a whole family of advice silently unreachable.
	known := map[string]bool{}
	for _, name := range languages {
		known[name] = true
	}
	for _, name := range []string{"Go", "Rust", "Python", "JavaScript", "TypeScript", "C", "C++", "Fortran"} {
		if !known[name] {
			t.Errorf("stackOf asks for language %q, which the survey never reports", name)
		}
	}
	for _, f := range []string{"go.mod", "cargo.toml", "pyproject.toml", "requirements.txt", "setup.py", "package.json"} {
		if _, ok := buildFiles[f]; !ok {
			t.Errorf("stackOf asks for build file %q, which the survey never lists", f)
		}
	}
	st := stackOf([]string{"sh", "-c", "make test"}, Survey{BuildFiles: []string{"sub/Cargo.toml"}, Languages: []Count{{Name: "C++"}}})
	if !st.make || !st.rust || !st.cc || st.golang || st.cargo {
		t.Errorf("%+v", st)
	}
}

// --- what leaves the machine ---

func TestRedactRemovesSecretsAndPeople(t *testing.T) {
	in := strings.Join([]string{
		`password = "hunter2hunter2"`,
		`api_key: abcd1234efgh5678`,
		`Authorization: Bearer abcdefghijklmnop.qrstuv`,
		`url = "https://deploy:s3cretpw@example.com/repo.git"`,
		`aws AKIAABCDEFGHIJKLMNOP here`,
		`authors = ["Some Person <person@example.com>"]`,
		`write to someone@example.org about it`,
		`token := lookup(name)`, // code, not a secret: must survive
	}, "\n")
	out := Redact(in)
	for _, leak := range []string{"hunter2", "abcd1234efgh5678", "abcdefghijklmnop", "s3cretpw", "AKIAABCDEFGHIJKLMNOP", "Some Person", "person@example.com", "someone@example.org"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q survived:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "token := lookup(name)") {
		t.Errorf("ordinary code was redacted:\n%s", out)
	}
}

func TestIncludedFilesStayInsideTheTarget(t *testing.T) {
	top := t.TempDir()
	root := filepath.Join(top, "app")
	write(t, filepath.Join(root, "main.go"), "package main // MAIN-MARK\n")
	write(t, filepath.Join(root, ".env"), "KEY=ENV-MARK\n")
	write(t, filepath.Join(root, "conf", "db_password.txt"), "PW-MARK\n")
	write(t, filepath.Join(root, "deploy.txt"), "-----BEGIN RSA PRIVATE KEY-----\nKEY-MARK\n")
	write(t, filepath.Join(root, "blob.bin"), "BIN-MARK\x00\x01")
	write(t, filepath.Join(top, "outside.txt"), "OUTSIDE-MARK\n")
	include := []string{"main.go", "../outside.txt", filepath.Join(top, "outside.txt"), ".env", "conf/db_password.txt", "deploy.txt", "blob.bin", "missing.go"}
	linked := os.Symlink(filepath.Join(top, "outside.txt"), filepath.Join(root, "link.txt")) == nil
	if linked {
		include = append(include, "link.txt")
	}
	s, err := Scan(root, include)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	if !strings.Contains(string(b), "MAIN-MARK") {
		t.Errorf("the file asked for is missing: %s", b)
	}
	for _, leak := range []string{"ENV-MARK", "PW-MARK", "KEY-MARK", "BIN-MARK", "OUTSIDE-MARK"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("%s left the folder it should have stayed in: %s", leak, b)
		}
	}
	if want := len(include) - 1; len(s.Withheld) != want {
		t.Errorf("%d refusals reported, want %d (every file not shown is said so): %q", len(s.Withheld), want, s.Withheld)
	}
}

func TestPackWithholdsWhereThingsAre(t *testing.T) {
	home, tg := fixture(t)
	putProfile(t, home, profile("waiting"))
	before := slices.Clone(method)
	c, err := Pack(home, tg, []string{"main.go"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(c)
	for _, p := range []string{home, tg.Dir, filepath.ToSlash(tg.Dir), strings.ReplaceAll(tg.Dir, `\`, `\\`)} {
		if strings.Contains(string(b), p) {
			t.Errorf("the context names a real path (%s)", p)
		}
	}
	if c.Target.Dir != "TARGET" || c.Profile == nil || len(c.Knobs) == 0 || !strings.Contains(string(b), "package main") {
		t.Errorf("dir=%q profile=%v knobs=%d", c.Target.Dir, c.Profile != nil, len(c.Knobs))
	}
	if !slices.Equal(method, before) {
		t.Error("packing a context rewrote the shared method text")
	}
}

// --- an agent's answer is untrusted ---

func TestSanitizeChecksEveryClaim(t *testing.T) {
	measuredKinds := []string{"waiting"}
	base := rawItem{Title: "Cache the parsed config", What: "Parse once.", Change: "Hoist the parse out of the loop.", Risk: "SAFE", Effort: "Small"}

	r := base
	r.Attacks = "waiting"
	if it, why := sanitize(r, Software, measuredKinds); why != "" || it.Basis != Measured || it.Attacks != "waiting" || it.Risk != Safe || it.Effort != "small" || it.Source != "agent" {
		t.Errorf("%+v %q", it, why)
	}
	// Claiming a measurement the profile does not hold, or one that does not exist, earns nothing.
	for _, claim := range []string{"noisy", "made-up-kind"} {
		r.Attacks = claim
		if it, _ := sanitize(r, Software, measuredKinds); it.Basis != Hypothesis || it.Attacks != "" {
			t.Errorf("claim %q was believed: %+v", claim, it)
		}
	}
	// Anything not plainly marked safe is risky.
	r = base
	r.Risk = "probably safe"
	if it, _ := sanitize(r, Software, nil); it.Risk != Risky {
		t.Errorf("risk = %q", it.Risk)
	}
	// Settings: only on hardware items, only from the allowlist.
	r = base
	r.Env = json.RawMessage(`{"GOMAXPROCS": 2}`)
	if it, _ := sanitize(r, Hardware, nil); !slices.Equal(it.Env, []string{"GOMAXPROCS=2"}) {
		t.Errorf("env = %v", it.Env)
	}
	if it, _ := sanitize(r, Software, nil); it.Env != nil {
		t.Errorf("a software item carried settings: %v", it.Env)
	}
	r.Env = json.RawMessage(`["LD_PRELOAD=/tmp/x.so"]`)
	if it, why := sanitize(r, Hardware, nil); why != "" || it.Env != nil || len(it.Cautions) == 0 {
		t.Errorf("%+v %q", it, why)
	}
	r.Env = json.RawMessage(`"GOMAXPROCS=2"`)
	if it, _ := sanitize(r, Hardware, nil); it.Env != nil || len(it.Cautions) == 0 {
		t.Errorf("a malformed env was used: %+v", it)
	}
	// An item that is only settings still says what to do.
	if it, why := sanitize(rawItem{Title: "Fewer workers", What: "Cap them.", Env: json.RawMessage(`["GOMAXPROCS=2"]`)}, Hardware, nil); why != "" || !strings.Contains(it.Change, "GOMAXPROCS=2") {
		t.Errorf("%+v %q", it, why)
	}
	// Left out: nothing to do, and firmware wherever it is mentioned.
	if _, why := sanitize(rawItem{Title: "Be faster"}, Software, nil); why == "" {
		t.Error("an item with no change was kept")
	}
	for _, r := range []rawItem{
		{Title: "Enable XMP", What: "Faster memory.", Change: "Turn it on in setup."},
		{Title: "Faster memory", What: "Use the rated speed.", Change: "Change the memory profile.", Mechanism: "The BIOS default is conservative."},
	} {
		if _, why := sanitize(r, Hardware, nil); !strings.Contains(why, "firmware") {
			t.Errorf("%q was kept (%q)", r.Title, why)
		}
	}
	// What a model repeats from the files it read goes through the same net as the files did.
	r = base
	r.What = "Ask someone@example.org, token=abcdef123456 works."
	if it, _ := sanitize(r, Software, nil); strings.Contains(it.What, "example.org") || strings.Contains(it.What, "abcdef123456") {
		t.Errorf("what = %q", it.What)
	}
	// Length is bounded.
	r = base
	r.Title = strings.Repeat("long ", 200)
	if it, _ := sanitize(r, Software, nil); len(it.Title) > 130 {
		t.Errorf("title of %d characters", len(it.Title))
	}
}

func TestParseEnvField(t *testing.T) {
	for in, want := range map[string][]string{
		``:                                  nil,
		`null`:                              nil,
		`[]`:                                nil,
		`["A=1", " B=2 ", ""]`:              {"A=1", "B=2"},
		`{"B": "2", "A": 1}`:                {"A=1", "B=2"},
		`{"GOMEMLIMIT": "512MiB"}`:          {"GOMEMLIMIT=512MiB"},
		`{"NODE_OPTIONS": "--max-old=512"}`: {"NODE_OPTIONS=--max-old=512"},
	} {
		got, ok := parseEnvField(json.RawMessage(in))
		if !ok || !slices.Equal(got, want) {
			t.Errorf("%s -> %v %v, want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{`"A=1"`, `3`, `{"A": ["x"]}`, `{"A": {"b": 1}}`, `[1, 2]`} {
		if got, ok := parseEnvField(json.RawMessage(in)); ok {
			t.Errorf("%s accepted as %v", in, got)
		}
	}
}

func TestScreenFlagsWhatTheRulesWarnAbout(t *testing.T) {
	flagged := map[string]string{
		"Turn off Windows Defender real-time protection while building": "security",
		"Add the build folder to the scan exclusions":                   "security",
		"Exclude the target folder from antivirus scanning":             "security",
		"Run taskkill /f /im node.exe before the build":                 "ends processes",
		"Kill the other background processes first":                     "ends processes",
		"Disable unneeded services at startup":                          "ends processes",
		"Run rm -rf node_modules and reinstall":                         "deletes data",
		"Delete the build cache before each run":                        "deletes data",
		"git clean -fdx between runs":                                   "deletes data",
		"Switch the power plan with powercfg":                           "system-wide",
		"Raise the pagefile size":                                       "system-wide",
		"sudo sysctl vm.swappiness=10":                                  "system-wide",
	}
	for text, want := range flagged {
		it := Item{Title: "x", What: text, Risk: Safe, Source: "agent"}
		if screen(&it) {
			t.Errorf("%q was excluded; it should be kept and marked", text)
		}
		if it.Risk != Risky || !slices.ContainsFunc(it.Cautions, func(c string) bool { return strings.Contains(c, want) }) {
			t.Errorf("%q not flagged as %s: %v", text, want, it.Cautions)
		}
		n := len(it.Cautions)
		if screen(&it); len(it.Cautions) != n {
			t.Errorf("screening twice repeated the caution for %q", text)
		}
	}
	for _, text := range []string{"Update the BIOS to the latest version", "Overclock the CPU a little", "Enable turbo boost in UEFI"} {
		if it := (Item{Title: text, Source: "agent"}); !screen(&it) {
			t.Errorf("%q was not excluded", text)
		}
	}
	// Ordinary optimization advice reads nothing like the above.
	for _, text := range []string{
		"Flush the buffer once at the end of the program instead of per line",
		"Remove repeated file reads by caching the parsed result",
		"Stop doing the work twice: reuse the first pass",
		"Start the worker pool once and reuse it for every task",
		"Read the files in one pass and keep the index in memory",
		"Cap the workers at the number of cores with GOMAXPROCS",
		"Avoid clearing and refilling the map on every request",
		"Formats the output once instead of per record",
	} {
		it := Item{Title: "x", What: text, Change: text, Risk: Safe, Source: "agent"}
		if screen(&it) || len(it.Cautions) > 0 || it.Risk != Safe {
			t.Errorf("%q was flagged: %v", text, it.Cautions)
		}
	}
	// A model can put the instruction in its explanation; the built-in items explain causes there.
	hidden := Item{Title: "Speed up file access", What: "Files open slowly.", Mechanism: "Fix: turn off Defender.", Source: "agent"}
	if screen(&hidden); len(hidden.Cautions) == 0 {
		t.Error("an instruction in an agent's mechanism went unflagged")
	}
	own := Item{Title: "Speed up file access", What: "Files open slowly.", Mechanism: "Real-time antivirus scanning reads every file as it is opened.", Source: "rules"}
	if screen(&own); len(own.Cautions) != 0 {
		t.Errorf("a built-in explanation was flagged: %v", own.Cautions)
	}
}

// --- the built-in rules ---

func TestBuiltInAdviceIsCompleteForEveryKindAndStack(t *testing.T) {
	stacks := map[string]stack{
		"go":     {tool: "go", goTool: true, golang: true},
		"cargo":  {tool: "cargo", cargo: true, rust: true},
		"make":   {tool: "make", make: true, cc: true},
		"cmake":  {tool: "cmake", cmake: true, cc: true},
		"python": {tool: "python", python: true},
		"node":   {tool: "npm", node: true},
		"other":  {tool: "app"},
	}
	machines := []Machine{
		{CPUs: 2}, {CPUs: 4, Policy: true, ParallelJobs: 3, RAMBudgetMB: 5376, StorageKind: "hdd"},
		{CPUs: 16, StorageKind: "ssd", RAMTotalMB: 8192}, {CPUs: 1},
	}
	items := 0
	for _, kind := range lab.Kinds {
		for name, st := range stacks {
			for _, m := range machines {
				p := profile(kind)
				p.CPUs = m.CPUs
				software, hardware, _ := builtIn("app", p, m, st)
				for _, list := range [][]Item{software, hardware} {
					for i := range list {
						list[i].Source = "rules"
						// A rule may carry a caution of its own. What it must not do is read, to the
						// screen an agent's advice goes through, like something the repository forbids.
						probe := list[i]
						probe.Cautions = nil
						if screen(&probe) || len(probe.Cautions) > 0 {
							t.Errorf("%s/%s: %q trips the repository's own screen: %v", kind, name, probe.Title, probe.Cautions)
						}
					}
				}
				software, _ = finish(software, "app", "S", nil, nil)
				hardware, _ = finish(hardware, "app", "H", nil, nil)
				for _, it := range append(software, hardware...) {
					items++
					where := kind + "/" + name + ": " + it.Title
					if it.Title == "" || it.What == "" || it.Mechanism == "" || it.Change == "" || it.Verify == "" || it.Rollback == "" {
						t.Errorf("%s lacks a part the repository asks of tuning advice: %+v", where, it)
					}
					if it.Risk != Safe && it.Risk != Risky {
						t.Errorf("%s has risk %q", where, it.Risk)
					}
					if it.Scope == Software && len(it.Env) > 0 {
						t.Errorf("%s is advice for every user and carries this machine's settings", where)
					}
					if len(it.Env) > 0 {
						if why := CheckEnv(it.Env); why != "" {
							t.Errorf("%s carries settings the lab will not run: %s", where, why)
						}
						if !store.ValidName(Label(it.Env)) {
							t.Errorf("%s: label %q", where, Label(it.Env))
						}
					}
				}
			}
		}
	}
	if items < 50 {
		t.Fatalf("only %d items checked; the table is not exercising the rules", items)
	}
}

func TestOversubscribedAdviceFitsTheMachine(t *testing.T) {
	workers := func(cpus int) (caps []string) {
		p := profile("oversubscribed")
		p.CPUs = cpus
		_, hardware, _ := builtIn("app", p, Machine{CPUs: cpus}, stack{tool: "go", goTool: true, golang: true})
		for _, it := range hardware {
			caps = append(caps, strings.Join(it.Env, " "))
		}
		return caps
	}
	// On a two-core machine the only cap below "all of them" is one; never zero, never more than there are.
	for _, cpus := range []int{2, 4, 8} {
		got := strings.Join(workers(cpus), "; ")
		want := "GOMAXPROCS=" + map[int]string{2: "1", 4: "2", 8: "4"}[cpus]
		if !strings.Contains(got, want) {
			t.Errorf("%d cores: %q does not offer %s", cpus, got, want)
		}
	}
}

func TestMergeKeepsTheAgentFirstAndDropsWhatItCovered(t *testing.T) {
	fromAgent := []Item{
		{Title: "agent fix", Attacks: "waiting", Source: "agent"},
		{Title: "agent cap", Env: []string{"GOFLAGS=-p=2", "GOMAXPROCS=2"}, Source: "agent"},
	}
	fromRules := []Item{
		{Title: "rules on waiting", Attacks: "waiting"},
		{Title: "rules on noisy", Attacks: "noisy"},
		{Title: "same cap, other order", Attacks: "waiting", Env: []string{"GOMAXPROCS=2", "GOFLAGS=-p=2"}},
		{Title: "another cap", Attacks: "waiting", Env: []string{"GOMAXPROCS=1"}},
		{Title: "another cap again", Env: []string{"GOMAXPROCS=1"}},
	}
	var titles []string
	for _, it := range merge(fromAgent, fromRules) {
		titles = append(titles, it.Title)
	}
	if want := []string{"agent fix", "agent cap", "rules on noisy", "another cap"}; !slices.Equal(titles, want) {
		t.Errorf("got %q\nwant %q", titles, want)
	}
}

func TestFinishOrdersCapsAndCompletes(t *testing.T) {
	var items []Item
	for i := 0; i < maxItems+3; i++ {
		items = append(items, Item{Scope: Hardware, Title: "idea", What: "w", Basis: Hypothesis, Source: "agent", Verify: "trust me, it is 3x faster"})
	}
	items = append(items, Item{Scope: Hardware, Title: "measured cap", What: "w", Basis: Measured, Source: "rules", Env: []string{"GOMAXPROCS=2"}, Risk: Safe})
	past := map[string]Outcome{envKey([]string{"GOMAXPROCS=2"}): {Verdict: lab.Faster, DeltaPct: -30}}
	out, notes := finish(items, "app", "H", past, nil)
	if len(out) != maxItems || !hasNote(notes, "4 more hardware item(s)") {
		t.Fatalf("%d items, notes %q", len(out), notes)
	}
	first := out[0]
	if first.Title != "measured cap" || first.ID != "H1" || first.Result == nil || first.Result.Verdict != lab.Faster || first.Risk != Safe {
		t.Errorf("what was measured does not lead: %+v", first)
	}
	if !strings.Contains(first.Verify, "jm lab try app -label adv-gomaxprocs-2 -env GOMAXPROCS=2") {
		t.Errorf("verify = %q", first.Verify)
	}
	// An agent does not get to say how its own advice is verified, or that it is safe by default.
	if out[1].ID != "H2" || strings.Contains(out[1].Verify, "trust me") || out[1].Rollback == "" || out[1].Risk != Risky {
		t.Errorf("%+v", out[1])
	}
	soft, _ := finish([]Item{{Scope: Software, Title: "t", What: "w", Source: "agent"}}, "app", "S", nil, nil)
	if !strings.Contains(soft[0].Verify, "jm lab try app -label s1 -dir") || !strings.Contains(soft[0].Rollback, "copy") {
		t.Errorf("%+v", soft[0])
	}
}

// --- building ---

func TestBuildWithoutAProfileSaysSoAndCallsNoModel(t *testing.T) {
	home, tg := fixture(t)
	f := &fakeAgent{answer: `{}`}
	a, err := Build(context.Background(), home, agentOn(), with(f), tg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a.By != "rules" || a.Profiled || !hasNote(a.Notes, "jm lab profile app") || f.asked != 0 || len(a.Next) == 0 {
		t.Errorf("%+v asked=%d", a, f.asked)
	}
	off := agentOn()
	off.Agent.Enabled = false
	if a, _ = Build(context.Background(), home, off, with(f), tg, Options{UseAgent: true}); !hasNote(a.Notes, "switched off") || f.asked != 0 {
		t.Errorf("notes %q asked=%d", a.Notes, f.asked)
	}
	off = agentOn()
	off.Enabled = false // JunkMaxxer itself off: the agent's own switch is not enough
	if a, _ = Build(context.Background(), home, off, with(f), tg, Options{UseAgent: true}); f.asked != 0 {
		t.Errorf("the agent ran with JunkMaxxer switched off")
	}
}

const answer = `Here is my advice.
{"software": [
  {"title": "Read the index once", "what": "The index is parsed on every request.", "mechanism": "Each parse waits on the disk.",
   "change": "Parse it at start-up and keep it.", "risk": "safe", "effort": "small", "attacks": "waiting", "expected": "less waiting"},
  {"title": "Steadier timing", "what": "Pin the seed.", "change": "Use a fixed seed in the benchmark.", "attacks": "noisy"},
  {"title": "Faster memory", "what": "Use XMP.", "change": "Enable XMP in the BIOS."},
  "not an object",
  {"title": "No change given"}
 ],
 "hardware": [
  {"title": "Two workers", "what": "Fewer threads than cores.", "change": "Cap the scheduler.", "env": {"GOMAXPROCS": 2}, "risk": "safe"},
  {"title": "Preload a faster allocator", "what": "Swap malloc.", "change": "Preload it.", "env": ["LD_PRELOAD=/tmp/fast.so"]},
  {"title": "Free the scanner", "what": "Turn off Defender while building.", "change": "Set-MpPreference -DisableRealtimeMonitoring $true"}
 ]}`

func TestBuildWithAnAgentKeepsOnlyWhatPassesTheChecks(t *testing.T) {
	home, tg := fixture(t)
	putProfile(t, home, profile("waiting"))
	f := &fakeAgent{answer: answer}
	a, err := Build(context.Background(), home, agentOn(), with(f), tg, Options{UseAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	if f.asked != 1 || !strings.HasPrefix(a.By, "agent (command") || !a.Profiled {
		t.Fatalf("asked=%d by=%q", f.asked, a.By)
	}
	// What the model was sent: the context, no real paths, and what the rules already say.
	for _, p := range []string{home, tg.Dir, strings.ReplaceAll(tg.Dir, `\`, `\\`)} {
		if strings.Contains(f.prompt, p) {
			t.Errorf("the prompt names a real path (%s)", p)
		}
	}
	for _, part := range []string{`"built_in"`, `"settings_the_lab_will_try"`, `"TARGET"`, `"waiting"`} {
		if !strings.Contains(f.prompt, part) {
			t.Errorf("the prompt lacks %s", part)
		}
	}
	if strings.Contains(f.system, "read what you need") {
		t.Error("the plain call was told it can read files")
	}
	find := func(list []Item, title string) *Item {
		i := slices.IndexFunc(list, func(it Item) bool { return it.Title == title })
		if i < 0 {
			return nil
		}
		return &list[i]
	}
	if it := find(a.Software, "Read the index once"); it == nil || it.ID != "S1" || it.Basis != Measured || it.Risk != Safe || it.Source != "agent" || !strings.Contains(it.Verify, "jm lab try app") {
		t.Errorf("%+v", it)
	}
	if it := find(a.Software, "Steadier timing"); it == nil || it.Basis != Hypothesis {
		t.Errorf("a claim the profile does not back: %+v", it)
	}
	if find(a.Software, "Faster memory") != nil || find(a.Software, "No change given") != nil {
		t.Error("a firmware change or an empty item was kept")
	}
	if !hasNote(a.Notes, "1 suggestion(s) from the agent left out: it changes firmware") ||
		!hasNote(a.Notes, "1 suggestion(s) from the agent left out: no title") ||
		!hasNote(a.Notes, "1 suggestion(s) from the agent left out: not in the agreed shape") {
		t.Errorf("what was left out is not said: %q", a.Notes)
	}
	if it := find(a.Hardware, "Two workers"); it == nil || !slices.Equal(it.Env, []string{"GOMAXPROCS=2"}) || !strings.Contains(it.Verify, "adv-gomaxprocs-2") {
		t.Errorf("%+v", it)
	}
	if it := find(a.Hardware, "Preload a faster allocator"); it == nil || it.Env != nil || len(it.Cautions) == 0 || it.Risk != Risky {
		t.Errorf("%+v", it)
	}
	if it := find(a.Hardware, "Free the scanner"); it == nil || it.Risk != Risky || !slices.ContainsFunc(it.Cautions, func(c string) bool { return strings.Contains(c, "Do not turn protection off") }) {
		t.Errorf("%+v", it)
	}
	// The agent answered the measured finding, so the rules' own software items for it step aside.
	for _, it := range a.Software {
		if it.Source == "rules" && it.Attacks == "waiting" {
			t.Errorf("a built-in item repeats what the agent covered: %q", it.Title)
		}
	}
	// The call is on the ledger, so it counts against the day's limit.
	if b, err := os.ReadFile(filepath.Join(home, "agent", "calls.jsonl")); err != nil || !strings.Contains(string(b), `"advise"`) {
		t.Errorf("no ledger line for the call: %v %s", err, b)
	}
}

func TestBuildFallsBackWhenTheAgentCannotBeUsed(t *testing.T) {
	home, tg := fixture(t)
	putProfile(t, home, profile("waiting"))
	for name, f := range map[string]*fakeAgent{
		"error":    {err: errors.New("signed out")},
		"not json": {answer: "I think you should make it faster."},
		"shape":    {answer: `{"software": "all of it"}`},
	} {
		a, err := Build(context.Background(), home, agentOn(), with(f), tg, Options{UseAgent: true})
		if err != nil || a.By != "rules" || !hasNote(a.Notes, "agent not used") || len(a.Software) == 0 {
			t.Errorf("%s: err=%v by=%q notes=%q", name, err, a.By, a.Notes)
		}
	}
	none := agentOn()
	none.Agent.MaxCallsPerDay = 0
	f := &fakeAgent{answer: answer}
	if a, _ := Build(context.Background(), home, none, with(f), tg, Options{UseAgent: true}); f.asked != 0 || a.By != "rules" || !hasNote(a.Notes, "agent not used") {
		t.Errorf("the daily limit was not kept: asked=%d notes=%q", f.asked, a.Notes)
	}
	if a, _ := Build(context.Background(), home, agentOn(), func(control.Agent) (agent.Client, error) { return nil, errors.New("no such harness") }, tg, Options{UseAgent: true}); !hasNote(a.Notes, "no such harness") {
		t.Errorf("notes %q", a.Notes)
	}
	empty := &fakeAgent{answer: `{"software": [], "hardware": []}`}
	if a, _ := Build(context.Background(), home, agentOn(), with(empty), tg, Options{UseAgent: true}); !hasNote(a.Notes, "no advice of its own") || len(a.Software) == 0 {
		t.Errorf("notes %q", a.Notes)
	}
}

// plain is an agent with no way to read files at all.
type plain struct{ f *fakeAgent }

func (p plain) Ask(ctx context.Context, s, q string) (string, error) { return p.f.Ask(ctx, s, q) }
func (p plain) Describe() string                                     { return "plain" }

func TestExploreOnlyWhenTheAgentCan(t *testing.T) {
	home, tg := fixture(t)
	can := &fakeAgent{answer: `{"software": [], "hardware": []}`, explore: true}
	a, _ := Build(context.Background(), home, agentOn(), with(can), tg, Options{UseAgent: true, Explore: true})
	if can.exploredDir != tg.Dir || can.asked != 0 || !strings.Contains(can.system, "read what you need") {
		t.Errorf("dir=%q asked=%d", can.exploredDir, can.asked)
	}
	if hasNote(a.Notes, "no way to read files") {
		t.Errorf("notes %q", a.Notes)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "agent", "calls.jsonl")); !strings.Contains(string(b), `"advise-explore"`) {
		t.Errorf("the exploring call is not on the ledger as one: %s", b)
	}
	cannot := &fakeAgent{answer: `{"software": [], "hardware": []}`}
	for _, c := range []agent.Client{cannot, plain{cannot}} {
		cannot.asked, cannot.exploredDir = 0, ""
		a, _ = Build(context.Background(), home, agentOn(), func(control.Agent) (agent.Client, error) { return c, nil }, tg, Options{UseAgent: true, Explore: true})
		if cannot.asked != 1 || cannot.exploredDir != "" || !hasNote(a.Notes, "no way to read files") || strings.Contains(cannot.system, "read what you need") {
			t.Errorf("asked=%d dir=%q notes=%q", cannot.asked, cannot.exploredDir, a.Notes)
		}
	}
	// Without the operator's -explore nothing reads files, whatever the agent can do.
	can.exploredDir = ""
	Build(context.Background(), home, agentOn(), with(can), tg, Options{UseAgent: true})
	if can.exploredDir != "" || can.asked != 1 {
		t.Errorf("explored without being asked to: dir=%q", can.exploredDir)
	}
}

// A model shown only file names writes as if it had read the code. It is told not to, and the
// reader is told what its software advice rests on, unless it was shown source or read it itself.
func TestTheReaderIsToldWhenTheAgentSawNoSource(t *testing.T) {
	home, tg := fixture(t)
	const answer = `{"software": [{"title": "Parse once", "what": "If main.go parses per item, hoist it.", "change": "Hoist the parse."}], "hardware": []}`
	f := &fakeAgent{answer: answer, explore: true}
	a, _ := Build(context.Background(), home, agentOn(), with(f), tg, Options{UseAgent: true})
	if !hasNote(a.Notes, "not its source") || !hasNote(a.Notes, "jm advise app -explore") || !strings.Contains(f.system, "NOT been shown the program's source") {
		t.Errorf("no source shown, and nothing says so: %q", a.Notes)
	}
	a, _ = Build(context.Background(), home, agentOn(), with(f), tg, Options{UseAgent: true, Include: []string{"main.go"}})
	if hasNote(a.Notes, "not its source") || strings.Contains(f.system, "NOT been shown") {
		t.Errorf("source was included: %q", a.Notes)
	}
	a, _ = Build(context.Background(), home, agentOn(), with(f), tg, Options{UseAgent: true, Explore: true})
	if hasNote(a.Notes, "not its source") || strings.Contains(f.system, "NOT been shown") {
		t.Errorf("the agent read the files itself: %q", a.Notes)
	}
	// With no software advice from the agent there is nothing to qualify.
	f.answer = `{"software": [], "hardware": []}`
	if a, _ = Build(context.Background(), home, agentOn(), with(f), tg, Options{UseAgent: true}); hasNote(a.Notes, "not its source") {
		t.Errorf("a note about software items that do not exist: %q", a.Notes)
	}
}

// --- judging and storing ---

func TestTryRecordsTheLabsVerdictAndRechecksSettings(t *testing.T) {
	home, tg := fixture(t)
	f := &fakeRun{times: map[string]float64{"GOMAXPROCS=2": 7, "GOGC=200": 10}}
	l := labFor(home, f)
	a := Advice{Target: "app", By: "rules", Hardware: []Item{
		{ID: "H1", Scope: Hardware, Title: "move it to a faster disk"},
		{ID: "H2", Scope: Hardware, Title: "two workers", Env: []string{"GOMAXPROCS=2"}},
		{ID: "H3", Scope: Hardware, Title: "less collecting", Env: []string{"GOGC=200"}},
	}}
	var seen []string
	ran, err := Try(l, tg, &a, 1, func(it Item, r lab.Result) { seen = append(seen, it.ID+" "+r.Decision.Verdict) })
	if err != nil || ran != 1 {
		t.Fatalf("ran=%d err=%v", ran, err)
	}
	h2 := a.Hardware[1]
	if h2.Result == nil || h2.Result.Verdict != lab.Faster || h2.Result.DeltaPct > -20 || h2.Result.Runs == 0 {
		t.Fatalf("%+v", h2.Result)
	}
	if a.Hardware[0].Result != nil || a.Hardware[2].Result != nil || !slices.Equal(seen, []string{"H2 " + lab.Faster}) {
		t.Errorf("seen %q", seen)
	}
	if !slices.Contains(a.Next, adoptNote) || Untried(a) != 1 {
		t.Errorf("next=%q untried=%d", a.Next, Untried(a))
	}
	// The next call judges what is left and does not repeat what is judged.
	before := len(f.envs)
	if ran, err = Try(l, tg, &a, 4, nil); err != nil || ran != 1 || a.Hardware[2].Result == nil || a.Hardware[2].Result.Verdict == lab.Faster {
		t.Fatalf("ran=%d err=%v %+v", ran, err, a.Hardware[2].Result)
	}
	if slices.Contains(f.envs[before:], "GOMAXPROCS=2") {
		t.Error("a judged experiment was run again")
	}
	if n := strings.Count(strings.Join(a.Next, "|"), adoptNote); n != 1 || Untried(a) != 0 {
		t.Errorf("adopt note %d times, untried %d", n, Untried(a))
	}
	// Advice is a file anyone could have edited: a setting is checked again before it is run.
	before = len(f.envs)
	bad := Advice{Target: "app", Hardware: []Item{{ID: "H1", Env: []string{"LD_PRELOAD=/tmp/x.so"}}}}
	if ran, err = Try(l, tg, &bad, 1, nil); err == nil || ran != 0 || len(f.envs) != before {
		t.Errorf("a setting off the list was run: ran=%d err=%v", ran, err)
	}
}

func TestStoredAdviceIsCheckedAgainOnTheWayBack(t *testing.T) {
	home, tg := fixture(t)
	if _, err := Load(home, "app"); !errors.Is(err, ErrNone) {
		t.Fatalf("err = %v", err)
	}
	// One experiment timed outside jm advise: it is in the lab's history, not in the advice.
	l := labFor(home, &fakeRun{times: map[string]float64{"GOMAXPROCS=2": 7}})
	if _, err := l.Try(tg, lab.Variant{Label: "mine", Env: []string{"GOMAXPROCS=2"}}); err != nil {
		t.Fatal(err)
	}
	a := Advice{Time: time.Now().UTC(), Target: "app", By: "agent (api) + rules", Software: []Item{
		{ID: "S1", Scope: Software, Title: "keep", What: "w", Risk: Safe, Source: "agent"},
		{ID: "S2", Scope: Software, Title: "Flash the firmware", What: "w", Source: "agent"},
		{ID: "S3", Scope: Software, Title: "tidy", What: "rm -rf the output folder first", Risk: Safe, Source: "agent"},
	}, Hardware: []Item{
		{ID: "H1", Scope: Hardware, Title: "two workers", Env: []string{"GOMAXPROCS=2"}},
		{ID: "H2", Scope: Hardware, Title: "preload", Env: []string{"LD_PRELOAD=/tmp/x.so"}, Result: &Outcome{Verdict: lab.Faster}},
	}}
	if err := Save(home, a); err != nil {
		t.Fatal(err)
	}
	back, err := Load(home, "app")
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Software) != 2 || back.Software[0].Title != "keep" || back.Software[1].Risk != Risky || len(back.Software[1].Cautions) == 0 {
		t.Errorf("software: %+v", back.Software)
	}
	if h := back.Hardware[0]; h.Result == nil || h.Result.Verdict != lab.Faster {
		t.Errorf("an experiment in the lab's history was not recognised: %+v", h)
	}
	if h := back.Hardware[1]; h.Env != nil || h.Result != nil || len(h.Cautions) == 0 {
		t.Errorf("a setting off the list came back out of the file: %+v", h)
	}
	if Untried(back) != 0 {
		t.Errorf("untried = %d", Untried(back))
	}
	d, _ := lab.TargetDir(home, "app")
	write(t, filepath.Join(d, "advice.json"), "{not json")
	if _, err := Load(home, "app"); err == nil || errors.Is(err, ErrNone) {
		t.Errorf("damaged advice: err = %v", err)
	}
}

// A software item is judged by the lab from a modified copy, under the label its verify line
// gives. The verdict has to come back onto the item, and only a verdict newer than the advice:
// every set of advice reuses the labels s1, s2, ...
func TestACopyJudgedByTheLabComesBackOnItsSoftwareItem(t *testing.T) {
	home, tg := fixture(t)
	fixed := filepath.Join(t.TempDir(), "fixed")
	write(t, filepath.Join(fixed, "main.go"), "package main\n\nfunc main() {}\n")
	n := 0
	l := labFor(home, nil)
	l.Run = func(_ []string, dir string, _ []string, _ time.Duration) (lab.Sample, error) {
		n++
		sec := 10.0
		if dir != tg.Dir {
			sec = 2
		}
		return lab.Sample{WallSec: sec + 0.05*float64(n%3), CPUPerWall: 1, OutputSHA: "same"}, nil
	}
	advice := func(at time.Time) Advice {
		return Advice{Time: at, Target: "app", By: "rules", Software: []Item{
			{ID: "S1", Scope: Software, Title: "parse once", What: "w", Risk: Safe},
			{ID: "S2", Scope: Software, Title: "read once", What: "w", Risk: Safe},
		}}
	}
	// The lab's clock here starts at 10:00 on 2026-12-21: advice from nine o'clock is older than
	// the experiment, advice from eleven is newer.
	if err := Save(home, advice(time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	if r, err := l.Try(tg, lab.Variant{Label: "s2", Dir: fixed}); err != nil || r.Decision.Verdict != lab.Faster {
		t.Fatalf("try: %v %+v", err, r.Decision)
	}
	back, err := Load(home, "app")
	if err != nil {
		t.Fatal(err)
	}
	if back.Software[0].Result != nil {
		t.Errorf("S1 was never judged: %+v", back.Software[0].Result)
	}
	if r := back.Software[1].Result; r == nil || r.Verdict != lab.Faster || r.DeltaPct > -50 {
		t.Errorf("S2's verdict did not come back: %+v", r)
	}
	if len(back.Next) == 0 || !strings.Contains(back.Next[0], "only in the copy") {
		t.Errorf("nothing says the faster change is still only in the copy: %q", back.Next)
	}
	if err := Save(home, advice(time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	if back, _ = Load(home, "app"); back.Software[1].Result != nil {
		t.Errorf("a verdict from before this advice was written is shown as this S2's: %+v", back.Software[1].Result)
	}
}

func TestCurrentNeverCallsAModelAndMarksOldAdvice(t *testing.T) {
	home, tg := fixture(t)
	putProfile(t, home, profile("waiting"))
	c, err := Pack(home, tg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a := Current(home, tg, c); a.By != "rules" || len(a.Software) == 0 {
		t.Fatalf("nothing stored: %+v", a)
	}
	// Stored built-in advice is worked out again: it is free and the measurements may be newer.
	Save(home, Advice{Time: time.Now().UTC(), Target: "app", By: "rules", Notes: []string{"OLD"}})
	if a := Current(home, tg, c); hasNote(a.Notes, "OLD") || len(a.Software) == 0 {
		t.Errorf("stale built-in advice was served: %+v", a.Notes)
	}
	// An agent's advice cost a call, so it is kept, and marked once the program is profiled again.
	stored := Advice{Time: time.Now().UTC(), Target: "app", By: "agent (api) + rules", Notes: []string{"KEPT"}}
	Save(home, stored)
	if a := Current(home, tg, c); !hasNote(a.Notes, "KEPT") || hasNote(a.Notes, "profiled after") || Stale(home, stored) {
		t.Errorf("notes %q", a.Notes)
	}
	p := profile("noisy")
	p.Time = time.Now().Add(time.Hour).UTC()
	putProfile(t, home, p)
	if a := Current(home, tg, c); !hasNote(a.Notes, "KEPT") || !hasNote(a.Notes, "profiled after") || !Stale(home, stored) {
		t.Errorf("notes %q", a.Notes)
	}
}

// --- what must not leave the machine, or reach the terminal ---

func TestCommandLineSecretsAreWithheld(t *testing.T) {
	home, tg := fixture(t)
	tg.Run = []string{"./app", "--api-key=sk-abcdefghijklmnopqrstuvwx", "--password", "hunter2hunter2", "--db", "postgres://u:s3cretpw@h/db", "sh -c 'x --token word.with.dots'"}
	if _, err := labFor(home, &fakeRun{}).Try(tg, lab.Variant{Label: "tok", Env: []string{"API_TOKEN=sk-zyxwvutsrqponmlkjihgfe"}}); err != nil {
		t.Fatal(err)
	}
	c, err := Pack(home, tg, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(c)
	for _, s := range []string{"sk-abcdefghijklmnopqrstuvwx", "hunter2hunter2", "s3cretpw", "sk-zyxwvutsrqponmlkjihgfe", "word.with.dots"} {
		if strings.Contains(string(b), s) {
			t.Errorf("%q is sent to the model", s)
		}
	}
	if len(c.History) != 1 || !strings.Contains(string(b), "--password") || tg.Run[2] != "--password" || tg.Run[3] != "hunter2hunter2" {
		t.Errorf("more than the secrets changed: %s\n%q", b, tg.Run)
	}
}

func TestExcerptsAndNotesAreRedactedAndHoldNoUserName(t *testing.T) {
	home, tg := fixture(t)
	user, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home folder")
	}
	write(t, filepath.Join(tg.Dir, "main.go"), "package main\n\nconst password = \"hunter2hunter2\"\n")
	quoted, _ := json.Marshal(filepath.Join(user, "sdk"))
	write(t, filepath.Join(tg.Dir, "tsconfig.json"), `{"typeRoots": [`+string(quoted)+`]}`)
	write(t, filepath.Join(home, "policy.json"), `{"ram_budget_mb": 1024, "scratch_budget_gb": 1, "device": {"notes": "ask someone@example.org"}}`)
	if _, err := policy.Load(home); err != nil {
		t.Fatal(err)
	}
	c, err := Pack(home, tg, []string{"main.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Code.Excerpts) != 3 || !strings.Contains(c.Machine.DeviceNotes, "[email]") {
		t.Fatalf("%+v %q", c.Code, c.Machine.DeviceNotes)
	}
	b, _ := json.Marshal(c)
	for _, leak := range []string{"hunter2hunter2", "someone@", strings.Trim(string(quoted), `"`)} {
		if strings.Contains(string(b), leak) {
			t.Errorf("%q leaves the machine", leak)
		}
	}
	for _, e := range c.Code.Excerpts {
		if e.Path == "tsconfig.json" && !strings.Contains(e.Text, "HOME") {
			t.Errorf("a path with doubled backslashes was missed: %s", e.Text)
		}
	}
}

func TestRedactKnowsSettingsFilesAndPeopleOverLines(t *testing.T) {
	out := Redact("password=abc!def.ghi\nTOKEN=abc.def.ghi\nENV DB_PASSWORD hunter2\nrun --auth-token t.o.k now\n" +
		"\"author\": {\n  \"name\": \"Some Person\"\n},\nauthors = [\n  \"Other Person\",\n]\n\"contributors\": [{\"name\": \"Cut Off")
	for _, leak := range []string{"def.ghi", "hunter2", "t.o.k", "Some Person", "Other Person", "Cut Off"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q survived:\n%s", leak, out)
		}
	}
	code := "if token = next(); token == nil {\n\tset(password.field, a)\n}\ntokens: 5"
	if got := Redact(code); got != code {
		t.Errorf("ordinary code was redacted:\n%s", got)
	}
	if !secretName("deploy/prod.env") {
		t.Error("prod.env would be read")
	}
}

func TestAnAgentsAnswerHoldsNoPathAndNoControlCharacters(t *testing.T) {
	home, tg := fixture(t)
	real, _ := json.Marshal("edit " + filepath.Join(tg.Dir, "main.go"))
	f := &fakeAgent{answer: `{"software":[{"title":"ok\u001b]52;c;eA==\u0007","what":"a\u001b[8mb \u202e","change":` + string(real) + `}],"hardware":[]}`}
	a, err := Build(context.Background(), home, agentOn(), with(f), tg, Options{UseAgent: true})
	if err != nil || len(a.Software) == 0 || a.Software[0].Source != "agent" {
		t.Fatalf("%+v %v", a, err)
	}
	b, _ := json.Marshal(a)
	if strings.Contains(a.Software[0].Change, tg.Dir) || !strings.Contains(a.Software[0].Change, "TARGET") {
		t.Errorf("the answer keeps a real path: %q", a.Software[0].Change)
	}
	if strings.Contains(string(b), `\u001b`) || strings.Contains(string(b), `\u0007`) || strings.ContainsRune(string(b), 0x202e) {
		t.Errorf("control characters are stored: %s", b)
	}
	// The file is not signed: it is cleaned again on the way back.
	a.Notes = []string{"x\x1b[8my"}
	if err := Save(home, a); err != nil {
		t.Fatal(err)
	}
	if a, err = Load(home, "app"); err != nil || a.Notes[0] != "x [8my" {
		t.Errorf("%q %v", a.Notes, err)
	}
}

func TestEveryPresetCanCarryAnAdvicePrompt(t *testing.T) {
	for _, h := range agent.Harnesses() {
		if argv, _ := agent.Harness(h, ""); strings.Contains(strings.Join(argv, " "), "{prompt}") {
			t.Errorf("%s takes the prompt as an argument, which is too short for advice and unsafe through cmd.exe", h)
		}
	}
}

func TestALinkedTargetFolderIsSurveyed(t *testing.T) {
	_, tg := fixture(t)
	l := filepath.Join(t.TempDir(), "root")
	if os.Symlink(tg.Dir, l) != nil && exec.Command("cmd", "/c", "mklink", "/J", l, tg.Dir).Run() != nil {
		t.Skip("no links here")
	}
	if s, err := Scan(l, nil); err != nil || s.Files != 2 {
		t.Errorf("files=%d err=%v, want 2", s.Files, err)
	}
}

func TestIncludedTextIsBounded(t *testing.T) {
	_, tg := fixture(t)
	var include []string
	for i := range maxIncludes + 5 {
		name := fmt.Sprintf("f%d.txt", i)
		write(t, filepath.Join(tg.Dir, name), strings.Repeat("x", maxInclude+500))
		include = append(include, name)
	}
	s, err := Scan(tg.Dir, include)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, e := range s.Excerpts {
		if e.Path != "go.mod" {
			total += len(e.Text)
		}
		if len(e.Text) > maxInclude {
			t.Errorf("%s: %d bytes", e.Path, len(e.Text))
		}
	}
	if total != maxIncludeAll || len(s.Withheld) != maxIncludes-maxIncludeAll/maxInclude+1 {
		t.Errorf("%d bytes included, %d refusals: %q", total, len(s.Withheld), s.Withheld)
	}
}

func TestArgumentSecretsAreWithheldWhole(t *testing.T) {
	for _, a := range [][]string{
		{"--password=hunter(2)LEAK"}, {"--password=ab12,cdefLEAK"}, {"--password=correct horse LEAK"}, {"--password=LEAK"},
		{"-H", "Authorization: Basic dXNlcjpwLEAK"}, {"-H", "X-Api-Key: abc.def.LEAK"}, {"MYSQL_PWD=hunter2LEAK"},
		{"--pwd", "LEAK"}, {"-u", "admin:hunterLEAK"}, {"redis://:s3cretLEAK@h/0"}, {"sh -c 'curl --token t.o.LEAK x'"},
	} {
		redactArgs(a)
		if strings.Contains(strings.Join(a, " "), "LEAK") {
			t.Errorf("%q", a)
		}
	}
	for _, s := range []string{"password: abc!def.LEAK", "password=a(b)cdLEAK", "authors:\n  - Ann LEAK\n  - Bob LEAK\nname: x"} {
		if got := Redact(s); strings.Contains(got, "LEAK") {
			t.Errorf("%q", got)
		}
	}
	keep := []string{"--max-tokens", "512", "--tokenizer", "fast.json", "--max-new-tokens=512", "GOMAXPROCS=4", "-p", "8", "--passes", "3"}
	got := slices.Clone(keep[:8])
	redactArgs(got)
	if !slices.Equal(got, keep[:8]) {
		t.Errorf("settings were lost: %q", got)
	}
	for _, code := range []string{"if token==None:", "n = n -token_len + 4", "if token == nil {", "max_tokens = 4096"} {
		if got := Redact(code); got != code {
			t.Errorf("code was changed: %q", got)
		}
	}
}

func TestProfilesAndCutAnswersAreRedacted(t *testing.T) {
	home, tg := fixture(t)
	p := profile("waiting")
	p.Notes = []string{"it printed password=hunter2hunter2"}
	putProfile(t, home, p)
	c, err := Pack(home, tg, nil)
	if err != nil || len(c.Profile.Notes) != 1 || strings.Contains(c.Profile.Notes[0], "hunter2") {
		t.Errorf("%+v %v", c.Profile, err)
	}
	// Cut to 120 characters first, too little of the key would be left to know it by.
	it, _ := sanitize(rawItem{Title: strings.Repeat("x", 108) + " sk-abcdefghijklmnopqrstuvwx", What: "w", Change: "c"}, Software, nil)
	if strings.Contains(it.Title, "sk-abc") {
		t.Errorf("%q", it.Title)
	}
}

func TestTokensThatAreSecretsAreNotCounts(t *testing.T) {
	for _, a := range [][]string{
		{"ADMIN_TOKEN=hunter2LEAK"}, {"--admin-token", "hunter2LEAK"}, {"--admin-token=LEAK"}, {"GEMINI_TOKEN=hunter2LEAK"},
		{"NEW_RELIC_TOKEN=hunter2LEAK"}, {"NEW_RELIC_TOKENS=hunter2LEAK"}, {"CONTEXT7_TOKEN=LEAK"}, {"INPUT_TOKEN=LEAK"}, {"sh -c 'MINIO_TOKEN=hunter2LEAK go'"},
		{"--user=admin:LEAK"}, {"-uadmin:LEAK"}, {"--build-arg=TOKEN=a(b)LEAK"}, {"--header=X-Api-Key: a(b)LEAK"},
		{"https://u:p/LEAK@h/x"}, {"redis://:p@LEAK@h"}, {"postgres://app:o'LEAK@db/x"}, {"postgres://app:a<LEAK@db/x"},
		{"DB_PASSWORD=LEAKpass=2024"}, {"--password=LEAKsecret:x1"}, {"TOKEN=LEAKpwd=="},
		{"ES_HOSTS=http://es1:9200/,http://elastic:LEAK@es2:9200/"}, {"http://localhost:8080/cb?next=https://u:LEAK@h/x"}, {"https://u:12345/LEAK@h"},
		{"BRAINTREE_TOKENIZATION_KEY=LEAK"}, {"TOKEN_TYPEFORM=LEAK"}, {"ADMIN_TOKENS=LEAK"},
	} {
		redactArgs(a)
		if strings.Contains(strings.Join(a, " "), "LEAK") {
			t.Errorf("%q", a)
		}
	}
	if got := Redact(`admin_token: "hunter2LEAK"`); strings.Contains(got, "LEAK") {
		t.Errorf("%q", got)
	}
	for _, a := range []string{"maxTokens=4096", "--max-new-tokens=512", "n_tokens = 4096", "completion_tokens=99", "token_count=1234", "http://localhost:8080/v1"} {
		got := []string{a}
		if redactArgs(got); got[0] != a || Redact(a) != a {
			t.Errorf("a setting was lost: %q, %q", got[0], Redact(a))
		}
	}
}

func TestAFailedAgentDoesNotReplaceItsEarlierAdvice(t *testing.T) {
	home, tg := fixture(t) // without a profile there are no built-in items to sort among
	build := func(f *fakeAgent, opt Options) Advice {
		t.Helper()
		a, err := Build(context.Background(), home, agentOn(), with(f), tg, opt)
		if err != nil {
			t.Fatal(err)
		}
		if a, err = Store(home, a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	broken := &fakeAgent{err: errors.New("SIGNED-OUT")}
	// Nothing stored yet: the built-in rules are what there is.
	if a := build(broken, Options{UseAgent: true}); a.By != "rules" || !hasNote(a.Notes, "SIGNED-OUT") {
		t.Fatalf("%+v", a)
	}
	build(&fakeAgent{answer: `{"software":[{"title":"PAID-FOR","what":"w","change":"c"}],"hardware":[]}`}, Options{UseAgent: true})
	a := build(broken, Options{UseAgent: true})
	if len(a.Software) == 0 || a.Software[0].Title != "PAID-FOR" || !hasNote(a.Notes, "SIGNED-OUT") || !hasNote(a.Notes, "-rules") {
		t.Errorf("the reader is not shown the earlier advice and why: %+v", a)
	}
	if got, err := Load(home, "app"); err != nil || len(got.Software) == 0 || got.Software[0].Title != "PAID-FOR" || hasNote(got.Notes, "SIGNED-OUT") {
		t.Errorf("stored: %+v %v", got, err)
	}
	off := agentOn()
	off.Agent.Enabled = false
	a, err := Build(context.Background(), home, off, nil, tg, Options{UseAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	if a, err = Store(home, a); err != nil || len(a.Software) == 0 || a.Software[0].Title != "PAID-FOR" || !hasNote(a.Notes, "switched off") || hasNote(a.Notes, "advice only") {
		t.Errorf("switched off: %+v %v", a, err)
	}
	// Asked for by name, the rules do replace it.
	if a := build(nil, Options{}); a.By != "rules" {
		t.Errorf("%+v", a)
	}
	if got, _ := Load(home, "app"); got.By != "rules" {
		t.Errorf("stored by %q", got.By)
	}
}

func TestTheModelIsToldTheSituation(t *testing.T) {
	home, tg := fixture(t)
	if _, err := policy.Save(home, policy.Policy{RAMBudgetMB: 4096, ScratchBudgetGB: 1}); err != nil {
		t.Fatal(err)
	}
	l, err := share.Acquire(context.Background(), home, share.Ask{What: "OTHER-COMMAND", Want: 2, Least: 2, PerJobMB: 512, BudgetMB: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if err := control.Save(home, agentOn()); err != nil {
		t.Fatal(err)
	}
	if err := control.SetThrottle(home, control.Throttle{JobsPct: 50, Until: time.Now().Add(time.Hour), Why: "WHY password=hunter2hunter2"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	f := &fakeAgent{answer: `{"software":[],"hardware":[]}`}
	if _, err := Build(context.Background(), home, agentOn(), with(f), tg, Options{UseAgent: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.prompt, "WHY") || strings.Contains(f.prompt, "hunter2") {
		t.Error("the situation is missing its throttle, or was sent unredacted")
	}
	for _, want := range []string{`"situation"`, "OTHER-COMMAND", `"held_mb": 1024`, `"free_mb": 3072`, `"not_known"`} {
		if !strings.Contains(f.prompt, want) {
			t.Errorf("the prompt lacks %s", want)
		}
	}
	if !strings.Contains(f.system, `"situation"`) {
		t.Error("the model is not told how to read the situation")
	}
}

func TestNamesInAddressesGoAndCountsStay(t *testing.T) {
	for _, a := range [][]string{
		{"https://TOPLEAK@host/x"}, {"--username=ann:LEAK"}, {"--username", "ann:LEAK"}, {"ADMIN_TOKENS=LEAK"},
		{"--password=1234567"}, {"API_TOKENS=1234567"}, {"GITHUB_TOKENS=1234567"}, {"ADMIN_TOKENS=1234567"}, {"--auth-tokens=1234567"}, {"MAX_API_TOKENS=1234567"}, {"https://TOP@LEAK@host/x"}, {"API_TOKEN=1234567"}, {"SECRET_TOKENS=1234567"},
		{"MAX_TOKENSKEY=LEAK"}, {"TOKENIZERKEY=LEAK"}, {"--user=1000:1234567"}, {"-u", "1000:1234567"}, {"-u1000:1234567"}, {"-unittester:LEAK"}, {"-url:https://u:LEAK@h/x"}, {"--username=1234567:1234567"},
	} {
		redactArgs(a)
		if s := strings.Join(a, " "); strings.Contains(s, "LEAK") || strings.Contains(s, "1234567") {
			t.Errorf("%q", s)
		}
	}
	for _, a := range []string{"-DMAX_TOKENS=512", "maxTokensPerBatch=4096", "tokenizerPath=models/fast.json", "ssh://git@host/x", "http://h/@scope/pkg", "--user=1000:1000", "-u1000:0", "-unittest:x"} {
		got := []string{a}
		if redactArgs(got); got[0] != a || Redact(a) != a {
			t.Errorf("lost: %q, %q", got[0], Redact(a))
		}
	}
}

func TestTheUserOfAContainerStays(t *testing.T) {
	for _, flag := range []string{"-u", "--user"} {
		a := []string{"docker", "run", flag, "1000:1000", "image"}
		if redactArgs(a); a[3] != "1000:1000" {
			t.Errorf("%q", a)
		}
	}
}
