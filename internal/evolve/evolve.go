// Package evolve is the correcting half of the background service: it turns findings from
// internal/watch into changes to this machine's JunkMaxxer settings, applies the ones it is
// allowed to, checks them by measurement, and undoes the ones that did not help.
//
// What keeps it honest, whoever proposes the change (the built-in rules or a model):
//
//   - A closed list of actions. A proposal is data naming one of them with numbers; anything else
//     is refused. There is no action that deletes files, stops a process or runs a command.
//   - Bounds on every number, checked here, not by the proposer.
//   - The proposer never reports the result. A change that affects running work is kept only if
//     the operator's canary command, timed by this process before and after, got faster
//     (rules.Keep); otherwise the previous setting is put back.
//   - Every proposal and outcome is written to a journal whose lines are chained by hash and
//     signed with the key in JM_HOME, so history cannot be edited without it showing
//     (jm evolve verify). An agent running as the same OS user can read that key; see
//     ARCHITECTURE.md for that limit.
package evolve

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/directive"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/stats"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/watch"
)

// Action kinds: the whole list.
const (
	SetInterval     = "set-interval"      // seconds between watch cycles
	ThrottleJobs    = "throttle-jobs"     // cap governed job counts for a while
	SetRAMBudget    = "set-ram-budget"    // policy ram_budget_mb
	SetCacheReserve = "set-cache-reserve" // policy cache_reserve_mb
	Advise          = "advise"            // tell the operator; changes nothing
)

// Classes say what evidence an action needs before it may be applied without the operator.
const (
	ClassSelf     = "self"     // affects only the service or expires by itself
	ClassMeasured = "measured" // moves a setting to a value a hardware test already measured
	ClassCanary   = "canary"   // affects running work: kept only if the canary gets faster
	ClassOperator = "operator" // never applied automatically
)

// MinGainPct is how much faster the canary must be for a change to be kept.
const MinGainPct = 5

// Alpha is the chance accepted of keeping a change that did nothing because the canary's runs
// happened to fall well.
const Alpha = 0.05

// Cooldown is how long a finding is left alone after something was proposed for it.
const Cooldown = 6 * time.Hour

type Action struct {
	Kind   string           `json:"kind"`
	Params map[string]int64 `json:"params,omitempty"`
}

// Proposal is an action someone wants taken for a finding.
type Proposal struct {
	Finding string `json:"finding"` // watch.Finding.Key()
	Action  Action `json:"action"`
	Source  string `json:"source"` // rule | agent | operator
	Reason  string `json:"reason"`
}

// State is what validation and planning look at.
type State struct {
	Policy      *policy.Policy
	Control     control.Control
	MeasuredRAM int64 // RAM budget the last pressure hardware test supports; 0 = none
	Now         time.Time
}

// Validate checks an action against the list and its bounds, and returns its class.
func Validate(a Action, st State) (string, error) {
	need := func(names ...string) error {
		if len(a.Params) != len(names) {
			return fmt.Errorf("%s takes exactly %v", a.Kind, names)
		}
		for _, n := range names {
			if _, ok := a.Params[n]; !ok {
				return fmt.Errorf("%s needs %q", a.Kind, n)
			}
		}
		return nil
	}
	switch a.Kind {
	case SetInterval:
		if err := need("seconds"); err != nil {
			return "", err
		}
		if s := a.Params["seconds"]; s < control.MinIntervalSec || s > control.MaxIntervalSec {
			return "", fmt.Errorf("seconds must be %d..%d", control.MinIntervalSec, control.MaxIntervalSec)
		}
		return ClassSelf, nil
	case ThrottleJobs:
		if err := need("pct", "minutes"); err != nil {
			return "", err
		}
		if p, m := a.Params["pct"], a.Params["minutes"]; p < 25 || p > 100 || m < 5 || m > 120 {
			return "", errors.New("pct must be 25..100 and minutes 5..120")
		}
		return ClassSelf, nil
	case SetRAMBudget:
		if err := need("mb"); err != nil {
			return "", err
		}
		if st.Policy == nil {
			return "", errors.New("there is no policy to change; the operator declares the first one (jm policy init)")
		}
		mb := a.Params["mb"]
		if mb < 256 || mb <= st.Policy.CacheReserveMB {
			return "", errors.New("mb must be at least 256 and above cache_reserve_mb")
		}
		if t := st.Policy.Device.RAMTotalMB; t > 0 && mb > t {
			return "", fmt.Errorf("mb is above the machine's declared RAM (%d MB)", t)
		}
		if mb > st.Policy.RAMBudgetMB && (st.MeasuredRAM == 0 || mb > st.MeasuredRAM) {
			return "", errors.New("the budget is only raised up to a value a pressure hardware test measured")
		}
		if st.MeasuredRAM > 0 && mb == st.MeasuredRAM {
			return ClassMeasured, nil
		}
		return ClassCanary, nil
	case SetCacheReserve:
		if err := need("mb"); err != nil {
			return "", err
		}
		if st.Policy == nil {
			return "", errors.New("there is no policy to change")
		}
		if mb := a.Params["mb"]; mb < 0 || mb >= st.Policy.RAMBudgetMB {
			return "", errors.New("mb must be 0 or more and below ram_budget_mb")
		}
		return ClassCanary, nil
	case Advise:
		if len(a.Params) != 0 {
			return "", errors.New("advise takes no parameters")
		}
		return ClassOperator, nil
	}
	return "", fmt.Errorf("unknown action %q", a.Kind)
}

// Plan is the built-in rule set: one proposal per finding it knows how to treat.
func Plan(findings []watch.Finding, st State) []Proposal {
	var out []Proposal
	add := func(f watch.Finding, kind string, params map[string]int64, reason string) {
		out = append(out, Proposal{Finding: f.Key(), Action: Action{Kind: kind, Params: params}, Source: "rule", Reason: reason})
	}
	for _, f := range findings {
		switch f.Kind {
		case "cpu-slowdown":
			add(f, ThrottleJobs, map[string]int64{"pct": 50, "minutes": 30},
				"the cores are delivering less than usual; halving parallel jobs for 30 minutes lowers heat and contention, then the cap expires and the next samples show whether it recovered")
		case "disk-latency":
			add(f, ThrottleJobs, map[string]int64{"pct": 50, "minutes": 30},
				"the disk is answering slowly; fewer parallel jobs means fewer processes waiting on it at once")
		case "watch-cost":
			add(f, SetInterval, map[string]int64{"seconds": rules.Clamp(st.Control.IntervalSec*2, control.MinIntervalSec, control.MaxIntervalSec)},
				"the watcher's own sample is slow here, so it should run less often")
		case "ram-budget-high":
			if st.MeasuredRAM > 0 {
				add(f, SetRAMBudget, map[string]int64{"mb": st.MeasuredRAM},
					"the hardware test measured where this machine starts swapping; the budget should not be above it")
			}
		case "policy-missing":
			add(f, Advise, nil, "declare this machine's budgets: jm policy init -ram-mb N -scratch-gb N (jm hwtest recommends the RAM number)")
		case "policy-unmeasured":
			add(f, Advise, nil, "run the hardware test once so the RAM budget is a measured number: see HARDWARE_TEST.md")
		case "bench-regression":
			add(f, Advise, nil, fmt.Sprintf("measure the job count this workload wants: jm tune -name %s -- <its command>, then run it with -profile %s", f.Subject, f.Subject))
		case "profile-stale":
			add(f, Advise, nil, fmt.Sprintf("re-measure the profile on this hardware: jm tune -name %s -- <its command>", f.Subject))
		case "cache-unreserved":
			add(f, Advise, nil, "if one of those tools is kept running, set cache_reserve_mb to what it holds (jm cache explains each; jm policy set -cache-reserve-mb N)")
		case "logs-large":
			add(f, Advise, nil, "old run logs can be removed by hand from "+watch.LogDir()+"; JunkMaxxer does not delete files on its own")
		}
	}
	return out
}

// --- the agent as proposer ---

const agentSystem = `You are the tuning advisor inside JunkMaxxer, a tool with one purpose:

  ` + directive.Text + `

You are given measurements and findings from one machine, as JSON. Choose, for each finding you
think deserves it, one action from the allowed list, with parameters inside the stated bounds.
You have no tools and cannot run anything. Your answer is checked by the program: unknown actions,
out-of-range numbers and findings that are not in the input are discarded, and any change that
affects running work is kept only if the program's own timing shows it helped. So propose what the
evidence supports; a proposal you cannot justify from the numbers given is worse than none.
"earlier_corrections" is what was already proposed for these findings and what became of it: do not
propose again what was rolled back or refused unless the numbers have changed.

Answer with one JSON object and nothing else:
{"proposals":[{"finding":"<the finding's \"key\" exactly as given>","action":"<kind>","params":{"<name>":<integer>},"reason":"<one or two sentences: the mechanism and why this hits it>"}]}
Use "advise" with empty params when the right fix is something only the operator can do; put the
exact step in "reason". A finding you leave out gets the program's built-in default treatment.`

type keyed struct {
	Key string `json:"key"`
	watch.Finding
}

type agentInput struct {
	Findings []keyed           `json:"findings"`
	Machine  machine           `json:"machine"`
	Policy   *budgets          `json:"policy"`
	Throttle *control.Throttle `json:"throttle_in_force,omitempty"`
	Earlier  []earlier         `json:"earlier_corrections,omitempty"`
	Interval int64             `json:"watch_interval_sec"`
	Measured int64             `json:"measured_ram_budget_mb,omitempty"`
	Recent   []watch.Sample    `json:"recent_samples"`
	Canary   bool              `json:"canary_configured"`
	Allowed  []allowed         `json:"allowed_actions"`
}

type machine struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	CPUs int    `json:"logical_cpus"`
}

// budgets is the part of the policy a proposal is judged against. The device's name, the machine's
// purpose and the protected paths stay here: they say whose machine it is, and no action needs them.
type budgets struct {
	RAMBudgetMB     int64  `json:"ram_budget_mb"`
	CacheReserveMB  int64  `json:"cache_reserve_mb"`
	ScratchBudgetGB int64  `json:"scratch_budget_gb"`
	RAMTotalMB      int64  `json:"declared_ram_total_mb,omitempty"`
	StorageKind     string `json:"storage_kind,omitempty"`
}

// earlier is what became of a proposal made before for a finding in the input.
type earlier struct {
	Time     time.Time `json:"time"`
	Finding  string    `json:"finding"`
	Action   Action    `json:"action"`
	Status   string    `json:"status"`
	Detail   string    `json:"detail,omitempty"`
	BeforeMs int64     `json:"canary_before_ms,omitempty"`
	AfterMs  int64     `json:"canary_after_ms,omitempty"`
}

const maxEarlier = 12

// scrubbed takes the private folders out of text: their paths usually hold the user's name.
func scrubbed(s, home string) string {
	s = store.ScrubPath(s, home, "JM_HOME")
	if user, err := os.UserHomeDir(); err == nil {
		s = store.ScrubPath(s, user, "HOME")
	}
	return s
}

// earlierFor picks the newest corrections for these findings, oldest first. A failed one quotes the
// system's error, which names files: scrubbed before it is cut, or half a path would stay.
func earlierFor(home string, journal []Entry, findings []watch.Finding) []earlier {
	var out []earlier
	for i := len(journal) - 1; i >= 0 && len(out) < maxEarlier; i-- {
		e := journal[i]
		if slices.ContainsFunc(findings, func(f watch.Finding) bool { return f.Key() == e.Proposal.Finding }) {
			out = append(out, earlier{e.Time, e.Proposal.Finding, e.Proposal.Action, e.Status, clip(scrubbed(e.Detail, home), 200), e.BeforeMs, e.AfterMs})
		}
	}
	slices.Reverse(out)
	return out
}

type allowed struct {
	Kind   string `json:"kind"`
	Params string `json:"params"`
	Effect string `json:"effect"`
}

var allowedActions = []allowed{
	{SetInterval, "seconds: 60..3600", "how often the watcher samples; applied at once"},
	{ThrottleJobs, "pct: 25..100, minutes: 5..120", "temporarily scales governed job counts; applied at once, expires by itself"},
	{SetRAMBudget, "mb: >=256, never above declared machine RAM, raised only up to the measured value", "policy RAM budget; applied only when it equals the hardware-test value, or when the canary gets faster"},
	{SetCacheReserve, "mb: 0..ram_budget_mb-1", "RAM set aside for resident caches; kept only if the canary gets faster"},
	{Advise, "(none)", "a note for the operator; changes nothing"},
}

// AgentPlan asks the model for proposals and returns the ones that survive validation, plus what
// was discarded and why. An error means the model could not be used; the caller falls back to Plan.
func AgentPlan(ctx context.Context, home string, c agent.Client, findings []watch.Finding, st State, recent []watch.Sample, journal []Entry) (ok []Proposal, dropped []string, err error) {
	if len(findings) == 0 {
		return nil, nil, nil
	}
	ks := make([]keyed, len(findings))
	for i, f := range findings {
		ks[i] = keyed{Key: f.Key(), Finding: f}
		// The folder for run logs is inside the user's own, so its path holds their name.
		ks[i].Summary = strings.ReplaceAll(f.Summary, watch.LogDir(), "LOGS")
		if _, ok := f.Data["dir"]; ok {
			ks[i].Data = maps.Clone(f.Data)
			delete(ks[i].Data, "dir")
		}
	}
	in := agentInput{Findings: ks, Machine: machine{runtime.GOOS, runtime.GOARCH, runtime.NumCPU()},
		Earlier: earlierFor(home, journal, findings), Interval: st.Control.IntervalSec, Measured: st.MeasuredRAM,
		Recent: recent[max(0, len(recent)-12):], Canary: len(st.Control.Canary.Argv) > 0, Allowed: allowedActions}
	if p := st.Policy; p != nil {
		in.Policy = &budgets{p.RAMBudgetMB, p.CacheReserveMB, p.ScratchBudgetGB, p.Device.RAMTotalMB, p.Device.StorageKind}
	}
	if t, on := control.ActiveThrottle(home, st.Now); on {
		in.Throttle = &t
	}
	payload, err := json.MarshalIndent(in, "", " ")
	if err != nil {
		return nil, nil, err
	}
	// Scrubbed once more as a whole, for whatever else came to hold a path.
	text, err := agent.AskInBackground(ctx, home, st.Control.Agent, c, "evolve", agentSystem, scrubbed(string(payload), home))
	if err != nil {
		return nil, nil, err
	}
	ok, dropped, err = ParseAgent(text, findings, st)
	return ok, dropped, err
}

// ParseAgent validates a model's answer. It never trusts it: every field is checked.
func ParseAgent(text string, findings []watch.Finding, st State) (ok []Proposal, dropped []string, err error) {
	raw, err := agent.ExtractJSON(text)
	if err != nil {
		return nil, nil, err
	}
	var ans struct {
		Proposals []struct {
			Finding string           `json:"finding"`
			Action  string           `json:"action"`
			Params  map[string]int64 `json:"params"`
			Reason  string           `json:"reason"`
		} `json:"proposals"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		return nil, nil, fmt.Errorf("the answer is not in the agreed shape: %w", err)
	}
	known := map[string]bool{}
	for _, f := range findings {
		known[f.Key()] = true
	}
	seen := map[string]bool{}
	for i, p := range ans.Proposals {
		if i >= 8 {
			dropped = append(dropped, "more than 8 proposals; the rest were ignored")
			break
		}
		a := Action{Kind: p.Action, Params: p.Params}
		if len(a.Params) == 0 {
			a.Params = nil
		}
		switch _, verr := Validate(a, st); {
		case !known[p.Finding]:
			dropped = append(dropped, fmt.Sprintf("%s for %q: that finding is not in the input", p.Action, p.Finding))
		case seen[p.Finding]:
			dropped = append(dropped, fmt.Sprintf("%s for %q: a second proposal for the same finding", p.Action, p.Finding))
		case verr != nil:
			dropped = append(dropped, fmt.Sprintf("%s for %q: %v", p.Action, p.Finding, verr))
		default:
			seen[p.Finding] = true
			ok = append(ok, Proposal{Finding: p.Finding, Action: a, Source: "agent", Reason: clip(p.Reason, 600)})
		}
	}
	return ok, dropped, nil
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(agent.Plain(s)), " ")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") // not half a character
	}
	return s
}

// --- applying ---

// Statuses of a journal entry.
const (
	Proposed   = "proposed"    // recorded; waiting for the operator or for evidence
	Applied    = "applied"     // done; nothing further to check
	Kept       = "kept"        // done, and the canary got faster
	RolledBack = "rolled-back" // done, did not help, undone
	Refused    = "refused"     // not allowed
	Failed     = "failed"      // could not be carried out; nothing was left changed
)

// Entry is one journal line.
type Entry struct {
	Time     time.Time `json:"time"`
	ID       string    `json:"id"`
	Proposal Proposal  `json:"proposal"`
	Class    string    `json:"class,omitempty"`
	Status   string    `json:"status"`
	Detail   string    `json:"detail,omitempty"`
	BeforeMs int64     `json:"before_ms,omitempty"`
	AfterMs  int64     `json:"after_ms,omitempty"`
	P        float64   `json:"p,omitempty"` // chance of a difference this large if the change did nothing
	Prev     string    `json:"prev"`        // SHA-256 of the previous line; "" for the first
	MAC      string    `json:"mac"`         // HMAC-SHA256 of this entry without the mac field
}

// Env is what Apply needs from outside. Measure times the canary and returns every run, in
// milliseconds; nil means no canary is configured.
type Env struct {
	Home    string
	Auto    bool // the service may apply self/measured/canary classes on its own
	Measure func() (ms []float64, ok bool)
}

func journalPath(home string) string { return filepath.Join(home, "evolve", "journal.jsonl") }

// Journal reads every entry, oldest first.
func Journal(home string) ([]Entry, error) {
	es, _, err := readJournal(home)
	return es, err
}

func readJournal(home string) ([]Entry, []string, error) {
	f, err := os.Open(journalPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var es []Entry
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return es, lines, fmt.Errorf("journal line %d is damaged: %w", len(lines)+1, err)
		}
		es = append(es, e)
		lines = append(lines, sc.Text())
	}
	return es, lines, sc.Err()
}

func sign(key []byte, e Entry) (string, error) {
	e.MAC = ""
	b, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil)), nil
}

func lineHash(line string) string {
	h := sha256.Sum256([]byte(line))
	return hex.EncodeToString(h[:])
}

// Verify checks the journal's chain and signatures. It returns the number of good entries.
func Verify(home string) (int, error) {
	es, lines, err := readJournal(home)
	if err != nil {
		return 0, err
	}
	if len(es) == 0 {
		return 0, nil
	}
	key, err := store.Key(home)
	if err != nil {
		return 0, err
	}
	prev := ""
	for i, e := range es {
		if e.Prev != prev {
			return i, fmt.Errorf("entry %d (%s) does not follow the entry before it: a line was removed, added or reordered", i+1, e.ID)
		}
		want, err := sign(key, e)
		if err != nil {
			return i, err
		}
		if !hmac.Equal([]byte(want), []byte(e.MAC)) {
			return i, fmt.Errorf("entry %d (%s) was changed after it was written", i+1, e.ID)
		}
		prev = lineHash(lines[i])
	}
	return len(es), nil
}

func record(home string, e Entry) (Entry, error) {
	key, err := store.Key(home)
	if err != nil {
		return e, err
	}
	_, lines, err := readJournal(home)
	if err != nil {
		return e, err
	}
	if len(lines) > 0 {
		e.Prev = lineHash(lines[len(lines)-1])
	}
	if e.ID == "" {
		if e.ID, err = store.RandHex(4); err != nil {
			return e, err
		}
	}
	if e.MAC, err = sign(key, e); err != nil {
		return e, err
	}
	b, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	if err := os.MkdirAll(filepath.Dir(journalPath(home)), 0o700); err != nil {
		return e, err
	}
	f, err := os.OpenFile(journalPath(home), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return e, err
	}
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return e, werr
}

// Fresh drops proposals whose finding already had an entry within the cooldown, so the same
// problem is not acted on (or nagged about) every cycle.
func Fresh(ps []Proposal, journal []Entry, now time.Time) []Proposal {
	return slices.DeleteFunc(slices.Clone(ps), func(p Proposal) bool {
		for i := len(journal) - 1; i >= 0; i-- {
			if e := journal[i]; e.Proposal.Finding == p.Finding && e.Status != Failed {
				return now.Sub(e.Time) < Cooldown
			}
		}
		return false
	})
}

// Apply carries out one proposal as far as its class and the evidence allow, and journals the
// outcome. force is the operator saying "do it" (jm evolve apply): it lifts the need for Auto, but
// not validation, and a canary-class change is still measured when a canary exists.
func Apply(env Env, p Proposal, st State, force bool) (Entry, error) {
	e := Entry{Time: st.Now.UTC(), Proposal: p}
	class, err := Validate(p.Action, st)
	if err != nil {
		e.Status, e.Detail = Refused, err.Error()
		return record(env.Home, e)
	}
	e.Class = class
	switch {
	case class == ClassOperator:
		e.Status = Proposed
		return record(env.Home, e)
	case !env.Auto && !force:
		e.Status, e.Detail = Proposed, "automatic changes are off (jm evolve auto on); apply by hand with jm evolve apply "
		return record(env.Home, e)
	case class == ClassCanary && env.Measure == nil && !force:
		e.Status, e.Detail = Proposed, "this change affects running work and no canary command is set to judge it (jm evolve canary -- <command>)"
		return record(env.Home, e)
	}

	var before []float64
	if class == ClassCanary && env.Measure != nil {
		var ok bool
		if before, ok = env.Measure(); !ok || len(before) == 0 {
			e.Status, e.Detail = Failed, "the canary command failed before the change, or other work left no room for it, so there is nothing to compare against"
			return record(env.Home, e)
		}
		e.BeforeMs = max(int64(stats.Median(before)), 1)
	}
	undo, err := do(env.Home, p.Action, st)
	if err != nil {
		e.Status, e.Detail = Failed, err.Error()
		return record(env.Home, e)
	}
	if e.BeforeMs == 0 {
		e.Status = Applied
		return record(env.Home, e)
	}
	after, ok := env.Measure()
	// Two conditions, both needed. rules.Keep is the proved one (the typical run must be at least
	// MinGainPct faster). The statistical test is the one that stops a lucky set of runs on a
	// noisy machine from passing it: the difference must be larger than relabelling the same
	// runs at random would produce more than Alpha of the time.
	var o stats.Outcome
	if ok && len(after) > 0 {
		e.AfterMs = max(int64(stats.Median(after)), 1)
		o = stats.Compare(before, after, Alpha, 0)
		e.P = o.P
	}
	if ok && rules.Keep(e.BeforeMs, e.AfterMs, MinGainPct) && o.Verdict == stats.Faster {
		e.Status = Kept
		return record(env.Home, e)
	}
	e.Status = RolledBack
	switch {
	case !ok || len(after) == 0:
		e.Detail = "the canary command failed after the change, or other work left no room for it"
	case !rules.Keep(e.BeforeMs, e.AfterMs, MinGainPct):
		e.Detail = fmt.Sprintf("the canary was not at least %d%% faster", MinGainPct)
	default:
		e.Detail = fmt.Sprintf("the canary's typical run was faster, but with %d run(s) a side that could be chance (p=%.2f, needs %.2f or less)", min(len(before), len(after)), o.P, Alpha)
	}
	if uerr := undo(); uerr != nil {
		e.Status, e.Detail = Failed, "could not put the previous setting back: "+uerr.Error()
	}
	return record(env.Home, e)
}

// do makes the change and returns how to undo it.
func do(home string, a Action, st State) (undo func() error, err error) {
	switch a.Kind {
	case SetInterval:
		c, err := control.Load(home)
		if err != nil {
			return nil, err
		}
		old := c.IntervalSec
		c.IntervalSec = a.Params["seconds"]
		return func() error {
			c, err := control.Load(home)
			if err != nil {
				return err
			}
			c.IntervalSec = old
			return control.Save(home, c)
		}, control.Save(home, c)
	case ThrottleJobs:
		t := control.Throttle{JobsPct: int(a.Params["pct"]), Until: st.Now.Add(time.Duration(a.Params["minutes"]) * time.Minute),
			Why: "the machine measured slower than its usual"}
		return func() error { return control.SetThrottle(home, control.Throttle{}, st.Now) }, control.SetThrottle(home, t, st.Now)
	case SetRAMBudget, SetCacheReserve:
		p, err := policy.Load(home)
		if err != nil {
			return nil, err
		}
		old := p
		if a.Kind == SetRAMBudget {
			p.RAMBudgetMB = a.Params["mb"]
		} else {
			p.CacheReserveMB = a.Params["mb"]
		}
		_, err = policy.Save(home, p)
		return func() error { _, err := policy.Save(home, old); return err }, err
	}
	return nil, fmt.Errorf("action %q makes no change", a.Kind)
}

// Find returns the newest journal entry with this id.
func Find(journal []Entry, id string) (Entry, bool) {
	for i := len(journal) - 1; i >= 0; i-- {
		if journal[i].ID == id {
			return journal[i], true
		}
	}
	return Entry{}, false
}
