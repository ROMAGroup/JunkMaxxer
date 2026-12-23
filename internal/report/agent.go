package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"junkmaxxer/internal/store"
)

// The agent format. A model re-reads a status report many times in a session and pays for every
// token each time, so the format is built to say each thing once:
//
//   - Columnar. A section is `tag:col|col|...` then one row per line. Keys are written once per
//     section, not once per record as in JSON.
//   - Defaults are silence. A cell holding the default is empty, a column that is empty in every row
//     is dropped, trailing empty cells are cut, and a section with nothing in it is absent.
//   - The legend is not in the payload. It is the MCP tool's description (read once per session)
//     and `jm report -agent -legend`.
//   - Deltas. Each payload ends with a cursor naming what its reader has now seen. A call that
//     passes it back gets only the sections whose content changed, so polling an idle machine
//     costs the cursor line alone.
//
// Closed vocabularies (statuses, verdicts) stay as the words the rest of jm prints. A word is one
// token to a model either way, and it can be matched against `jm evolve list` or `jm lab history`
// without the legend.

// Legend explains the agent format. It is deliberately not part of any payload.
const Legend = `jm report, agent format. A section is a line "tag:col|col" then one row per line, cells split by "|". ` +
	`Empty cell = the default (0, off, none); all-default columns, trailing empty cells and empty sections are left out. ` +
	`In be, li, lx an empty first cell repeats the row above. Measurements have 3 significant figures (k, M suffix; s = seconds); settings and counts are exact. ` +
	`Times are ages (45s, 12m, 3h, 2d ago; +12m = ahead). t = a line of text; a row indented by one space is still a row. ` +
	`The last line is @CURSOR. Pass it as since to get only the sections that changed: "-tag" means that section is now empty, and @CURSOR alone means nothing changed. Lines starting "!" are notes.
st switches and service: on = master switch; ag = agent switch (the agent runs only if on is set too); svc = idle|watching, down = stopped or stale, empty = never ran; auto = applies reversible changes itself; ivl = watch interval s (default 300); by = proposer of the last cycle; prov = agent provider (default subscription); calls = agent calls in 24h; cap = daily call limit (default 4); canary = a canary benchmark is configured; thr = governed jobs capped to this %; thru = until; why; err = control file damaged, all treated as off; lerr = the service's last error; dir = directive sha256 prefix.
po policy, declared by the operator, not probed: ram = ram_budget_mb; rsv = cache_reserve_mb; scr, out = scratch and output budget GB; prot = protected paths; dev, os, cores, tot (RAM MB), stor, gb, net = the device.
fd findings of the service: sev w = costing time now, empty = info; kind; subj; sum.
w watch samples: m = cpu (one-core MB/s; lower = machine slower) or fs (fsync ms; higher = disk slower); now, med, min, max; pts = recent values, oldest first; n = samples kept; age = newest sample; cyc = service cycles.
ev corrections journal: n = entries; bad = why verification fails (empty = chain and signatures intact); proposed, applied, kept, rolled-back, refused, failed = how many corrections ended in each status.
ej newest journal entries: age, id, act, par, src = rule|agent|operator, cls = self|measured|canary|operator, st, fnd = finding, ms0 and ms1 = canary ms before and after, det.
hw newest hardware test: id, scale, age, press = pressure phases allowed, cpus, dur s, ram = recommended ram_budget_mb, jobs = max useful jobs, stor.
hp its phases: ph, st (empty = ok), s, key = headline numbers (MB/s, GB/s, ns, ms, MB, s, %), err. hf its findings. hb the basis of its recommendation.
tu tune profiles: name, jobs = measured best job count, s = wall, mb = per-job MB, cpus, age, stop = why the sweep stopped.
be benchmarks: name, label, n = passing runs, fail, med = median wall s, vs = % against the base label (negative = faster; "base" marks it), noisy = too few runs or over 20% spread: not evidence.
lb lab targets: name, dir, run, warm and cold s, spread %, page = profile age, nexp = experiments, forged = records failing their signature.
li profile inefficiencies: tgt, kind, sum. lx newest experiments: tgt, label, v = faster|slower|no-difference|broken, d = median % against baseline (negative = faster), runs, s = spent, age.
ck newest jm check: v = PASS|FAIL|INCOMPLETE (INCOMPLETE is not a pass), age, unsealed, wall s, sum = sum of the checks s, repo. cc its checks: name, st (empty = pass; fail|unchecked), s, sum.
pb records that exist but could not be read. ms what is not set up yet. lg service log tail (only when asked for by name).`

// AgentOptions selects what an agent payload carries.
type AgentOptions struct {
	// Since is a cursor from an earlier payload. Sections unchanged since then are left out.
	Since string
	// Sections limits the payload to these tags. Empty means every section except the opt-in ones;
	// "all" includes those too.
	Sections []string
}

// section is one table of the agent format, before defaults are squeezed out.
type section struct {
	tag  string
	cols []string
	rows [][]string
	// ditto: an empty first cell means "same as the row above" (rows grouped under one name).
	ditto bool
	// optIn sections are sent only when named: they change on every service cycle, which would put
	// them in every delta.
	optIn bool
}

// AgentSections lists every section tag in payload order.
func AgentSections() []string {
	var out []string
	for _, sec := range agentSections(Snapshot{}, nil) {
		out = append(out, sec.tag)
	}
	return out
}

// Agent renders the snapshot in the agent format. With o.Since it returns only what changed since
// that cursor. The payload ends with the new cursor, which is also returned on its own.
//
// The cursor is a short id for "what this reader has seen": a hash per section, kept in
// JM_HOME/report/cursors.json. It is short because a model has to carry it and send it back; the
// hashes themselves would cost more tokens than most deltas. The id is derived from the hashes, so
// an unchanged machine maps to the cursor it already has and nothing is written.
func Agent(home string, s Snapshot, o AgentOptions) (payload, cursor string, err error) {
	want, err := selectSections(o.Sections)
	if err != nil {
		return "", "", err
	}
	since := strings.TrimPrefix(strings.TrimSpace(o.Since), "@")
	state, serr := loadCursors(home)
	seen, known := state.find(since)

	// Each section is rendered twice: with ages for the reader, and with absolute times for the
	// hash. Hashing the ages would make every section "change" as the clock moves.
	rel := agentSections(s, func(t time.Time) string { return age(s.Time, t) })
	abs := agentSections(s, func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	})

	var b strings.Builder
	if since != "" && !known {
		b.WriteString("!unknown cursor: full report\n")
	}
	// Start from what the reader had seen, so a call filtered to some sections does not forget the
	// others.
	next := map[string]string{}
	for k, v := range seen {
		next[k] = v
	}
	for i, sec := range rel {
		if !want[sec.tag] {
			continue
		}
		body := sec.render()
		if body == "" {
			if _, had := seen[sec.tag]; had {
				b.WriteString("-" + sec.tag + "\n")
			}
			delete(next, sec.tag)
			continue
		}
		sum := sha256.Sum256([]byte(abs[i].render()))
		h := hex.EncodeToString(sum[:5])
		if seen[sec.tag] != h {
			b.WriteString(body)
		}
		next[sec.tag] = h
	}
	cursor = cursorID(next)
	if _, have := state.find(cursor); !have || serr != nil {
		state.add(cursor, next)
		if err := saveCursors(home, state); err != nil {
			// The payload is still correct; only the next call loses its delta.
			b.WriteString("!cursor not saved: the next call returns the full report\n")
		}
	}
	b.WriteString("@" + cursor)
	return Scrub(b.String(), home), cursor, nil
}

func selectSections(names []string) (map[string]bool, error) {
	all := agentSections(Snapshot{}, nil)
	want := map[string]bool{}
	var asked []string
	for _, n := range names {
		for _, p := range strings.Split(n, ",") {
			if p = strings.TrimSpace(p); p != "" {
				asked = append(asked, p)
			}
		}
	}
	if len(asked) == 0 {
		for _, sec := range all {
			want[sec.tag] = !sec.optIn
		}
		return want, nil
	}
	valid := map[string]bool{}
	for _, sec := range all {
		valid[sec.tag] = true
	}
	for _, a := range asked {
		switch {
		case a == "all":
			for tag := range valid {
				want[tag] = true
			}
		case valid[a]:
			want[a] = true
		default:
			return nil, fmt.Errorf("unknown report section %q (sections: %s, or all)", a, strings.Join(AgentSections(), " "))
		}
	}
	return want, nil
}

// render writes the section with defaults squeezed out. It returns "" when nothing is left.
func (sec section) render() string {
	keep := make([]bool, len(sec.cols))
	some := false
	for _, r := range sec.rows {
		for i, c := range r {
			if c != "" && i < len(keep) {
				keep[i], some = true, true
			}
		}
	}
	if !some {
		return ""
	}
	var b strings.Builder
	b.WriteString(sec.tag + ":")
	b.WriteString(strings.Join(pick(sec.cols, keep), "|"))
	b.WriteByte('\n')
	prev := ""
	for _, r := range sec.rows {
		if sec.ditto && len(r) > 0 {
			first := r[0]
			if first == prev {
				r = append([]string{""}, r[1:]...)
			}
			prev = first
		}
		cells := pick(r, keep)
		for len(cells) > 0 && cells[len(cells)-1] == "" {
			cells = cells[:len(cells)-1]
		}
		for i, c := range cells {
			cells[i] = cell(c)
		}
		b.WriteString(guard(strings.Join(cells, "|")))
		b.WriteByte('\n')
	}
	return b.String()
}

// cell makes any text one cell: one line, with the separator replaced. It is applied to every cell
// on the way out, not at each place a value is put in, because summaries, labels and log lines are
// written by commands and models and none of them may add a row or a column.
func cell(s string) string {
	if strings.ContainsAny(s, "|\n\r\t") {
		s = strings.ReplaceAll(oneLine(s), "|", "/")
	}
	return s
}

var looksLikeHeader = regexp.MustCompile(`^[a-z]{1,2}:`)

// guard keeps a row from being read as structure. A row that starts like a section header or like
// one of the control lines (-tag, @cursor, !note) is indented by one space.
func guard(row string) string {
	if row != "" && (strings.ContainsRune("-@!", rune(row[0])) || looksLikeHeader.MatchString(row)) {
		return " " + row
	}
	return row
}

func pick(v []string, keep []bool) []string {
	out := make([]string, 0, len(v))
	for i, c := range v {
		if i < len(keep) && keep[i] {
			out = append(out, c)
		}
	}
	return out
}

// Cell helpers. Each returns "" for the default, which is what lets render drop it.

func flag(v bool) string {
	if v {
		return "1"
	}
	return ""
}

func count(v int64) string {
	if v == 0 {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

// unless is count with a non-zero default.
func unless(v, def int64) string {
	if v == def {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

// meas is a measurement: three significant figures, no leading zero.
func meas(v float64) string {
	if v == 0 {
		return ""
	}
	return tight(sig3(v))
}

func tight(s string) string {
	if strings.HasPrefix(s, "0.") {
		return s[1:]
	}
	if strings.HasPrefix(s, "-0.") {
		return "-" + s[2:]
	}
	if strings.HasPrefix(s, "+0.") {
		return "+" + s[2:]
	}
	return s
}

// text is free text bounded to limit characters: a summary is worth a line, not a page.
func text(s string, limit int) string {
	return cutRunes(oneLine(s), limit)
}

func agentSections(s Snapshot, when func(time.Time) string) []section {
	if when == nil {
		when = func(time.Time) string { return "" }
	}
	whenp := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return when(*t)
	}
	var out []section

	// st
	sw, sv := s.Switches, s.Service
	svc := ""
	switch {
	case sv.Alive:
		svc = sv.State
	case sv.Known:
		svc = "down"
	}
	prov := sw.Provider
	if prov == "subscription" {
		prov = ""
	}
	st := []string{flag(sw.Enabled), flag(sw.Agent), svc, flag(sw.AutoApply), unless(sw.IntervalSec, 300), sv.Proposer, prov,
		count(sw.Calls24h), unless(sw.MaxCallsPerDay, 4), flag(sw.Canary), "", "", "", text(sw.Error, 160), text(sv.LastError, 160), short(s.Directive)}
	if t := sw.Throttle; t != nil {
		st[10], st[11], st[12] = strconv.Itoa(t.JobsPct), when(t.Until), text(t.Why, 100)
	}
	out = append(out, section{tag: "st", rows: [][]string{st},
		cols: []string{"on", "ag", "svc", "auto", "ivl", "by", "prov", "calls", "cap", "canary", "thr", "thru", "why", "err", "lerr", "dir"}})

	// po
	po := section{tag: "po", cols: []string{"ram", "rsv", "scr", "out", "prot", "dev", "os", "cores", "tot", "stor", "gb", "net"}}
	if p := s.Policy; p != nil {
		d := p.Device
		osArch := d.OS
		if d.Arch != "" {
			osArch += "/" + d.Arch
		}
		po.rows = append(po.rows, []string{count(p.RAMBudgetMB), count(p.CacheReserveMB), count(p.ScratchBudgetGB), count(p.OutputBudgetGB),
			count(int64(p.Protected)), text(d.Name, 40), text(osArch, 40), count(int64(d.CPUCores)), count(d.RAMTotalMB), text(d.StorageKind, 20),
			count(d.StorageGB), text(d.Network, 40)})
	}
	out = append(out, po)

	// fd
	fd := section{tag: "fd", cols: []string{"sev", "kind", "subj", "sum"}}
	for _, f := range sv.Findings {
		sev := ""
		if f.Severity == "warn" {
			sev = "w"
		}
		fd.rows = append(fd.rows, []string{sev, text(f.Kind, 40), text(f.Subject, 40), text(f.Summary, 160)})
	}
	out = append(out, fd)

	// w
	w := section{tag: "w", cols: []string{"m", "now", "med", "min", "max", "pts", "n", "age", "cyc"}}
	if s.Watch.Samples > 0 {
		series := func(name string, x Series, extra ...string) []string {
			return append([]string{name, meas(x.Last), meas(x.Median), meas(x.Min), meas(x.Max), points(x.Points, 16)}, extra...)
		}
		w.rows = append(w.rows,
			series("cpu", s.Watch.CPU, count(int64(s.Watch.Samples)), whenp(s.Watch.Last), count(sv.Cycles)),
			series("fs", s.Watch.Fsync))
	}
	out = append(out, w)

	// ev, ej
	co := s.Corrections
	statuses := []string{"proposed", "applied", "kept", "rolled-back", "refused", "failed"}
	ev := section{tag: "ev", cols: append([]string{"n", "bad"}, statuses...)}
	ej := section{tag: "ej", cols: []string{"age", "id", "act", "par", "src", "cls", "st", "fnd", "ms0", "ms1", "det"}}
	if co.Entries > 0 {
		row := []string{count(int64(co.Entries)), text(co.ChainError, 160)}
		for _, name := range statuses {
			row = append(row, count(int64(co.Counts[name])))
		}
		ev.rows = append(ev.rows, row)
		for _, e := range co.Recent {
			ej.rows = append(ej.rows, []string{when(e.Time), text(e.ID, 20), text(e.Action, 30), params(e.Params), text(e.Source, 12), text(e.Class, 12),
				text(e.Status, 16), text(e.Finding, 60), count(e.BeforeMs), count(e.AfterMs), text(e.Detail, 100)})
		}
	}
	out = append(out, ev, ej)

	// hw, hp, hf, hb
	hw := section{tag: "hw", cols: []string{"id", "scale", "age", "press", "cpus", "dur", "ram", "jobs", "stor"}}
	hp := section{tag: "hp", cols: []string{"ph", "st", "s", "key", "err"}}
	hf := section{tag: "hf", cols: []string{"t"}}
	hb := section{tag: "hb", cols: []string{"t"}}
	if h := s.Hwtest; h != nil {
		hw.rows = append(hw.rows, []string{text(h.ID, 30), text(h.Scale, 12), when(h.Finished), flag(h.Pressure), count(int64(h.CPUs)),
			meas(h.Finished.Sub(h.Started).Seconds()), count(h.Recommend.RAMBudgetMB), count(int64(h.Recommend.MaxUseful)), text(h.Recommend.Storage, 20)})
		for _, p := range h.Phases {
			status := p.Status
			if status == "ok" {
				status = ""
			}
			var key []string
			for _, m := range p.Key {
				key = append(key, m.Name+"="+tight(sig3(m.Value)))
			}
			hp.rows = append(hp.rows, []string{text(p.Name, 12), text(status, 12), meas(p.Seconds), strings.Join(key, " "), text(p.Error, 120)})
		}
		for _, f := range h.Findings {
			hf.rows = append(hf.rows, []string{text(f, 200)})
		}
		for _, f := range h.Recommend.Basis {
			hb.rows = append(hb.rows, []string{text(f, 200)})
		}
	}
	out = append(out, hw, hp, hf, hb)

	// tu
	tu := section{tag: "tu", cols: []string{"name", "jobs", "s", "mb", "cpus", "age", "stop"}}
	for _, t := range s.Tune {
		tu.rows = append(tu.rows, []string{text(t.Name, 64), count(int64(t.Jobs)), meas(t.WallSec), count(t.PerJobMB), count(int64(t.CPUs)), when(t.Time), text(t.StoppedOn, 60)})
	}
	out = append(out, tu)

	// be
	be := section{tag: "be", ditto: true, cols: []string{"name", "label", "n", "fail", "med", "vs", "noisy"}}
	for _, b := range s.Bench {
		for _, g := range b.Groups {
			vs := ""
			switch {
			case g.Baseline:
				vs = "base"
			case g.VsFirstPct != 0:
				vs = tight(signed(g.VsFirstPct))
			}
			be.rows = append(be.rows, []string{text(b.Name, 64), text(g.Label, 40), count(int64(g.Runs)), count(int64(g.Failed)), meas(g.MedianWall), vs, flag(g.Noisy)})
		}
	}
	out = append(out, be)

	// lb, li, lx
	lb := section{tag: "lb", cols: []string{"name", "dir", "run", "warm", "cold", "spread", "page", "nexp", "forged"}}
	li := section{tag: "li", ditto: true, cols: []string{"tgt", "kind", "sum"}}
	lx := section{tag: "lx", ditto: true, cols: []string{"tgt", "label", "v", "d", "runs", "s", "age"}}
	for _, t := range s.Lab {
		lb.rows = append(lb.rows, []string{text(t.Name, 64), text(t.Dir, 160), text(strings.Join(t.Run, " "), 120), meas(t.WarmSec), meas(t.ColdSec),
			meas(t.SpreadPct), whenp(t.Profiled), count(int64(t.Experiments)), count(int64(t.Forged))})
		for _, in := range t.Inefficiencies {
			li.rows = append(li.rows, []string{text(t.Name, 64), text(in.Kind, 30), text(in.Summary, 160)})
		}
		for _, e := range t.Recent {
			d := ""
			if e.DeltaPct != 0 {
				d = tight(signed(e.DeltaPct))
			}
			lx.rows = append(lx.rows, []string{text(t.Name, 64), text(e.Label, 40), text(e.Verdict, 16), d, count(int64(e.Runs)), meas(e.SpentSec), when(e.Time)})
		}
	}
	out = append(out, lb, li, lx)

	// ck, cc
	ck := section{tag: "ck", cols: []string{"v", "age", "unsealed", "wall", "sum", "repo"}}
	cc := section{tag: "cc", cols: []string{"name", "st", "s", "sum"}}
	if g := s.Gate; g != nil {
		ck.rows = append(ck.rows, []string{text(g.Verdict, 12), when(g.Time), flag(!g.Sealed), meas(g.WallSec), meas(g.SerialSec), text(g.Repo, 60)})
		for _, c := range g.Checks {
			status := c.Status
			if status == "pass" {
				status = ""
			}
			cc.rows = append(cc.rows, []string{text(c.Name, 30), text(status, 12), meas(c.Seconds), text(c.Summary, 120)})
		}
	}
	out = append(out, ck, cc)

	// pb, ms, lg
	pb := section{tag: "pb", cols: []string{"t"}}
	for _, p := range s.Problems {
		pb.rows = append(pb.rows, []string{text(p, 200)})
	}
	ms := section{tag: "ms", cols: []string{"t"}}
	for _, g := range s.NotSetUp {
		ms.rows = append(ms.rows, []string{g.What})
	}
	lg := section{tag: "lg", optIn: true, cols: []string{"t"}}
	for _, l := range sv.Log {
		lg.rows = append(lg.rows, []string{text(l, 200)})
	}
	return append(out, pb, ms, lg)
}

// points is the newest n values of a series as one cell.
func points(v []float64, n int) string {
	if len(v) > n {
		v = v[len(v)-n:]
	}
	parts := make([]string, len(v))
	for i, x := range v {
		parts[i] = tight(sig3(x))
	}
	return strings.Join(parts, ",")
}

// Scrub removes the home's location from text bound for an agent. The home holds the signing key
// and the hidden tests, so its path is withheld over MCP (see internal/mcp). The match ignores
// letter case and slash direction, because Windows spells one folder many ways.
func Scrub(s, home string) string { return ScrubPath(s, home, "JM_HOME") }

// ScrubPath replaces every spelling of one folder's path in s with a fixed word. It is what Scrub
// does for the home; internal/advise uses it for the other paths that must not leave the machine
// (a program's own folder, the user's home folder: both usually contain the user's name).
func ScrubPath(s, path, with string) string {
	path = strings.TrimRight(path, `/\`)
	if len(path) < 3 {
		return s // a root: replacing it would rewrite every path in the text
	}
	variants := []string{path}
	slashed, backed := strings.ReplaceAll(path, `\`, "/"), strings.ReplaceAll(path, "/", `\`)
	// Also as JSON and source code write it, with every backslash doubled.
	spellings := []string{slashed, backed, strings.ReplaceAll(backed, `\`, `\\`)}
	if len(path) > 3 && path[1] == ':' { // and as Unix-like shells on Windows do
		spellings = append(spellings, "/"+path[:1]+slashed[2:])
	}
	for _, v := range spellings {
		if v != path {
			variants = append(variants, v)
		}
	}
	for _, v := range variants {
		if len(s) < len(v) {
			continue
		}
		var b strings.Builder
		for i := 0; i < len(s); {
			if i+len(v) <= len(s) && strings.EqualFold(s[i:i+len(v)], v) {
				b.WriteString(with)
				i += len(v)
				continue
			}
			b.WriteByte(s[i])
			i++
		}
		s = b.String()
	}
	return s
}

// --- cursors ---

// maxCursors bounds the state file. A reader whose cursor has been pushed out gets one full report
// and a fresh cursor: the failure is a few hundred extra bytes, never a wrong answer.
const maxCursors = 64

type cursorEntry struct {
	ID       string            `json:"id"`
	Sections map[string]string `json:"h"` // section tag -> content hash
}

type cursorFile struct {
	Cursors []cursorEntry `json:"cursors"` // oldest first
}

func cursorPath(home string) string { return filepath.Join(Dir(home), "cursors.json") }

// Dir is where the report keeps its own files: the cursor state and the default HTML page.
func Dir(home string) string { return filepath.Join(home, "report") }

func loadCursors(home string) (cursorFile, error) {
	var f cursorFile
	b, err := os.ReadFile(cursorPath(home))
	if err != nil {
		if os.IsNotExist(err) {
			return f, nil
		}
		return f, err
	}
	// A damaged state file only costs deltas, so it is replaced rather than reported.
	if err := json.Unmarshal(b, &f); err != nil {
		return cursorFile{}, err
	}
	return f, nil
}

func (f cursorFile) find(id string) (map[string]string, bool) {
	if id == "" {
		return nil, false
	}
	for _, c := range f.Cursors {
		if c.ID == id {
			return c.Sections, true
		}
	}
	return nil, false
}

func (f *cursorFile) add(id string, sections map[string]string) {
	kept := f.Cursors[:0]
	for _, c := range f.Cursors {
		if c.ID != id {
			kept = append(kept, c)
		}
	}
	f.Cursors = append(kept, cursorEntry{ID: id, Sections: sections})
	if len(f.Cursors) > maxCursors {
		f.Cursors = f.Cursors[len(f.Cursors)-maxCursors:]
	}
}

func saveCursors(home string, f cursorFile) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(cursorPath(home), b, 0o600)
}

// cursorID names a set of section hashes. Eight hex characters: short enough to carry, and with at
// most maxCursors alive a clash is not a practical concern.
func cursorID(sections map[string]string) string {
	tags := make([]string, 0, len(sections))
	for t := range sections {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	h := sha256.New()
	for _, t := range tags {
		h.Write([]byte(t + "=" + sections[t] + ";"))
	}
	return hex.EncodeToString(h.Sum(nil)[:4])
}
