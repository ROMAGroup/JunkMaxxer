package report

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"time"
)

// The HTML page. One file, nothing fetched: styles are inline, charts are inline SVG, and there is
// no script at all, so the page works offline, can be mailed or attached to a ticket, and has
// nothing in it that could run. A Content-Security-Policy that allows only inline styles makes the
// last point hold even if an escape were ever missed.
//
// Every value reaches the page through page.f, which escapes string arguments. The data includes
// text written by models and by the commands being measured, so escaping is done by the writer
// rather than remembered at each call site.
//
// Chart rules followed here: one hue for every data mark (the series are not being told apart, so
// colour carries nothing but "this is data"); status colours only where the colour means a state,
// and always beside an icon and a word; text in ink colours, never in the data colour; values
// reachable without hovering (labels beside each mark, and a table under the sparklines).

// raw is markup that is already safe. Only constants and the output of this file's own builders
// are ever converted to it.
type raw string

type page struct {
	b strings.Builder
}

// f writes formatted markup. String arguments are escaped; raw ones are not.
func (pg *page) f(format string, args ...any) {
	for i, a := range args {
		if s, ok := a.(string); ok {
			args[i] = html.EscapeString(s)
		}
	}
	fmt.Fprintf(&pg.b, format, args...)
}

const pageCSS = `
:root{color-scheme:light;--plane:#f9f9f9;--surface:#fff;--ink:#191919;--ink2:#666;--grid:#e7e7e7;--axis:#c2c2c2;
--border:rgba(11,11,11,.10);--series:#257de0;--track:#cce3fd;--good:#0aac23;--warn:#fbb315;--serious:#f18a59;--crit:#dc3c3d;--mark:#fff}
@media (prefers-color-scheme:dark){:root{color-scheme:dark;--plane:#0b0b0b;--surface:#191919;--ink:#efefef;--ink2:#9c9c9c;--grid:#303030;
--axis:#474747;--border:rgba(255,255,255,.10);--series:#338ced;--track:#0e3d7e;--mark:#191919}}
*{box-sizing:border-box}
body{margin:0;background:var(--plane);color:var(--ink);font:14px/1.45 system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:1120px;margin:0 auto;padding:20px 16px 48px}
h1{font-size:20px;font-weight:600;margin:0}
h2{font-size:15px;font-weight:600;margin:0 0 2px}
h3{font-size:14px;font-weight:600;margin:14px 0 4px}
.sub,.meta,th,.k,small{color:var(--ink2)}
.sub{margin:0 0 10px;font-size:13px}
.meta{font-size:13px;margin:2px 0 12px;overflow-wrap:anywhere}
code,pre{font:12.5px/1.45 ui-monospace,Consolas,Menlo,monospace}
pre{margin:6px 0 0;white-space:pre-wrap;overflow-wrap:anywhere;color:var(--ink2)}
.card{background:var(--surface);border:1px solid var(--border);border-radius:8px;padding:14px 16px;margin-top:12px}
.chips{display:flex;flex-wrap:wrap;gap:8px}
.chip{display:inline-flex;align-items:center;gap:6px;background:var(--surface);border:1px solid var(--border);border-radius:999px;padding:4px 11px 4px 8px;font-size:13px}
.chip b{font-weight:600}
.ic{width:14px;height:14px;flex:none;vertical-align:-2px}
.ic .bg{stroke:none}.ic .fg{fill:none;stroke:var(--mark);stroke-width:1.8;stroke-linecap:round;stroke-linejoin:round}
.ic.good .bg{fill:var(--good)}.ic.bad .bg{fill:var(--crit)}.ic.warn .bg{fill:var(--warn)}.ic.warn .fg{stroke:#0b0b0b}
.ic.off .bg{fill:none;stroke:var(--axis);stroke-width:1.5}
.st{display:inline-flex;align-items:center;gap:5px;white-space:nowrap}
.tiles{display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));gap:12px;margin-top:12px}
.tile{background:var(--surface);border:1px solid var(--border);border-radius:8px;padding:12px 14px;min-width:0}
.tile .k{font-size:12.5px}
.tile .v{font-size:24px;font-weight:600;line-height:1.25}
.tile .v small{font-size:13px;font-weight:400}
.tile .d{font-size:12.5px;color:var(--ink2)}
.spark{display:block;width:100%;height:auto;margin-top:6px}
.spark .ln{fill:none;stroke:var(--series);stroke-width:2;stroke-linejoin:round;stroke-linecap:round}
.spark .ar{fill:var(--series);fill-opacity:.1}
.spark .dot{fill:var(--series);stroke:var(--surface);stroke-width:2}
.spark .base{stroke:var(--grid);stroke-width:1}
.spark .hit{fill:var(--ink);fill-opacity:0}.spark .hit:hover{fill-opacity:.08}
.meter{height:8px;border-radius:4px;background:var(--track);margin-top:8px;overflow:hidden}
.meter i{display:block;height:100%;background:var(--series);border-radius:4px}
.scroll{overflow-x:auto}
table{border-collapse:collapse;width:100%;font-size:13px}
th{font-weight:500;text-align:left;font-size:12.5px}
th,td{padding:5px 12px 5px 0;border-bottom:1px solid var(--grid);vertical-align:top}
tr:last-child td{border-bottom:0}
td.n,th.n{text-align:right;font-variant-numeric:tabular-nums;white-space:nowrap}
td.nw{white-space:nowrap}
td.wide{min-width:180px}
.bar{display:block;height:10px;min-width:2px;background:var(--series);border-radius:0 4px 4px 0}
td.barc{width:34%;min-width:120px;vertical-align:middle}
tr:hover .bar{filter:brightness(1.12)}
ul{margin:6px 0 0;padding-left:18px}li{margin:3px 0}
.attn{border-left:3px solid var(--warn)}
details{margin-top:8px}summary{cursor:pointer;color:var(--ink2);font-size:12.5px}
.grid2{display:grid;grid-template-columns:repeat(auto-fit,minmax(320px,1fr));gap:0 28px}
.kv{display:grid;grid-template-columns:max-content 1fr;gap:3px 14px;font-size:13px;margin:0}
.kv dt{color:var(--ink2)}.kv dd{margin:0;overflow-wrap:anywhere}
footer{color:var(--ink2);font-size:12.5px;margin-top:18px}
`

// icon is a status glyph. A status colour never appears without one and a word beside it, because
// colour alone does not survive colour blindness or a greyscale print.
func icon(tone string) raw {
	fg := ""
	switch tone {
	case "good":
		fg = `<path class="fg" d="M4.6 8.3l2.3 2.3 4.6-5"/>`
	case "bad":
		fg = `<path class="fg" d="M5.3 5.3l5.4 5.4M10.7 5.3l-5.4 5.4"/>`
	case "warn":
		return `<svg class="ic warn" viewBox="0 0 16 16" aria-hidden="true"><path class="bg" d="M8 1.2l7.2 13H.8z"/><path class="fg" d="M8 6v4M8 12.2v.2"/></svg>`
	default:
		tone = "off"
	}
	return raw(`<svg class="ic ` + tone + `" viewBox="0 0 16 16" aria-hidden="true"><circle class="bg" cx="8" cy="8" r="7"/>` + fg + `</svg>`)
}

func tone(v string) string {
	switch verdictStyle(v) {
	case good:
		return "good"
	case bad:
		return "bad"
	case warn:
		return "warn"
	}
	return "off"
}

// status is an icon and its word.
func (pg *page) status(word string) {
	pg.f(`<span class="st">%s%s</span>`, icon(tone(word)), word)
}

func (pg *page) chip(tn, label, value string) {
	pg.f(`<span class="chip">%s%s <b>%s</b></span>`, icon(tn), label, value)
}

// HTML renders the snapshot as one self-contained page.
func HTML(s Snapshot) string {
	pg := &page{}
	pg.f(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">
<title>JunkMaxxer report</title>
<style>%s</style>
</head>
<body>
<main>
<h1>JunkMaxxer report</h1>
<p class="meta">%s &middot; home <code>%s</code> &middot; directive <code>%s</code></p>
`, raw(pageCSS), s.Time.Local().Format("Mon 2006-01-02 15:04 MST"), s.Home, short(s.Directive))

	pg.chips(s)
	if len(s.Attention) > 0 {
		pg.f(`<section class="card attn"><h2>%sNeeds attention</h2><ul>`, icon("warn"))
		for _, a := range s.Attention {
			pg.f(`<li>%s</li>`, oneLine(a))
		}
		pg.f("</ul></section>\n")
	}
	pg.tiles(s)
	pg.machine(s)
	pg.service(s)
	pg.corrections(s)
	pg.hwtest(s)
	pg.bench(s)
	pg.tune(s)
	pg.lab(s)
	pg.gate(s)
	if len(s.NotSetUp) > 0 {
		pg.f(`<section class="card"><h2>Not set up yet</h2><p class="sub">Nothing has been recorded for these. Each line is the command that starts it.</p><dl class="kv">`)
		for _, g := range s.NotSetUp {
			pg.f(`<dt>%s</dt><dd><code>%s</code></dd>`, g.What, g.How)
		}
		pg.f("</dl></section>\n")
	}
	pg.f(`<footer>Written by <code>jm report -html</code>. A snapshot: it does not update itself. Budgets and device facts are declared by the operator; speeds are measured by timing work, not read from the OS.</footer>
</main>
</body>
</html>
`)
	return pg.b.String()
}

func (pg *page) chips(s Snapshot) {
	onOff := func(v bool) (string, string) {
		if v {
			return "good", "on"
		}
		return "off", "off"
	}
	pg.f(`<div class="chips">`)
	t, w := onOff(s.Switches.Enabled)
	pg.chip(t, "JunkMaxxer", w)
	t, w = onOff(s.Switches.Agent)
	if s.Switches.Agent && !s.Switches.AgentMayRun {
		t, w = "warn", "on, waiting (JunkMaxxer is off)"
	}
	pg.chip(t, "agent", w)
	switch {
	case s.Service.Alive:
		pg.chip("good", "service", "running, "+s.Service.State)
	case s.Service.Known && s.Switches.Enabled:
		pg.chip("bad", "service", "not running")
	case s.Service.Known:
		pg.chip("off", "service", "not running")
	default:
		pg.chip("off", "service", "never started")
	}
	if g := s.Gate; g != nil {
		pg.chip(tone(g.Verdict), "check", g.Verdict+", "+ageWords(s.Time, g.Time))
	} else {
		pg.chip("off", "check", "none yet")
	}
	if t := s.Switches.Throttle; t != nil {
		pg.chip("warn", "throttle", fmt.Sprintf("jobs at %d%% for %s more", t.JobsPct, span(t.Until.Sub(s.Time))))
	}
	pg.f("</div>\n")
}

// tile is a stat tile: a label, one number, and a line of context.
func (pg *page) tile(label, value, unit, context string, extra raw) {
	pg.f(`<div class="tile"><div class="k">%s</div><div class="v">%s <small>%s</small></div><div class="d">%s</div>%s</div>`,
		label, value, unit, context, extra)
}

func meter(frac float64) raw {
	frac = math.Max(0, math.Min(1, frac))
	return raw(fmt.Sprintf(`<div class="meter"><i style="width:%.1f%%"></i></div>`, frac*100))
}

func (pg *page) tiles(s Snapshot) {
	pg.f(`<div class="tiles">`)
	if p := s.Policy; p != nil {
		context, extra := "declared budget", raw("")
		if p.Device.RAMTotalMB > 0 {
			frac := float64(p.RAMBudgetMB) / float64(p.Device.RAMTotalMB)
			context = fmt.Sprintf("%.0f%% of the %d MB declared", frac*100, p.Device.RAMTotalMB)
			extra = meter(frac)
		}
		pg.tile("RAM budget", strconv.FormatInt(p.RAMBudgetMB, 10), "MB", context, extra)
	}
	if s.Watch.Samples > 0 {
		vsMedian := func(x Series) string {
			if x.Median == 0 {
				return ""
			}
			return fmt.Sprintf("median %s (now %s%%), range %s to %s", sig3(x.Median), signed((x.Last-x.Median)/x.Median*100), sig3(x.Min), sig3(x.Max))
		}
		pg.tile("One-core speed", sig3(s.Watch.CPU.Last), "MB/s", vsMedian(s.Watch.CPU), sparkline(s.Watch.CPU, "MB/s"))
		pg.tile("Small synced write", sig3(s.Watch.Fsync.Last), "ms", vsMedian(s.Watch.Fsync), sparkline(s.Watch.Fsync, "ms"))
	}
	if c := s.Corrections; c.Entries > 0 {
		context := fmt.Sprintf("%d applied or kept, %d waiting, %d undone", c.Counts["applied"]+c.Counts["kept"], c.Counts["proposed"], c.Counts["rolled-back"])
		pg.tile("Corrections journal", strconv.Itoa(c.Entries), "entries", context, "")
	}
	if sw := s.Switches; sw.Agent {
		extra := raw("")
		if sw.MaxCallsPerDay > 0 {
			extra = meter(float64(sw.Calls24h) / float64(sw.MaxCallsPerDay))
		}
		pg.tile("Agent calls, last 24h", strconv.FormatInt(sw.Calls24h, 10), "of "+strconv.FormatInt(sw.MaxCallsPerDay, 10), sw.Provider+" provider", extra)
	}
	pg.f("</div>\n")
}

// sparkline draws a series as a 2px line over a faint area, with a dot on the newest point. The
// vertical scale runs from the lowest to the highest value shown; the tile's context line prints
// that range, and every column answers to hover with its value.
func sparkline(x Series, unit string) raw {
	n := len(x.Points)
	if n < 2 {
		return ""
	}
	const w, h, pad = 240.0, 52.0, 6.0
	step := (w - 2*pad) / float64(n-1)
	xy := func(i int) (float64, float64) {
		y := h / 2
		if x.Max > x.Min {
			y = h - pad - (x.Points[i]-x.Min)/(x.Max-x.Min)*(h-2*pad)
		}
		return pad + float64(i)*step, y
	}
	var line strings.Builder
	for i := range x.Points {
		px, py := xy(i)
		cmd := "L"
		if i == 0 {
			cmd = "M"
		}
		fmt.Fprintf(&line, "%s%.1f %.1f", cmd, px, py)
	}
	lx, ly := xy(n - 1)
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="spark" viewBox="0 0 %.0f %.0f" role="img" aria-label="%s">`, w, h,
		html.EscapeString(fmt.Sprintf("%d samples, oldest to newest, from %s to %s %s", n, sig3(x.Min), sig3(x.Max), unit)))
	fmt.Fprintf(&b, `<path class="base" d="M0 %.1fH%.0f"/>`, h-0.5, w)
	fmt.Fprintf(&b, `<path class="ar" d="%sL%.1f %.0fL%.1f %.0fZ"/><path class="ln" d="%s"/>`, line.String(), lx, h, pad, h, line.String())
	fmt.Fprintf(&b, `<circle class="dot" cx="%.1f" cy="%.1f" r="4"/>`, lx, ly)
	for i, v := range x.Points {
		px, _ := xy(i)
		when := "newest sample"
		if back := n - 1 - i; back > 0 {
			when = strconv.Itoa(back) + " before the newest"
		}
		fmt.Fprintf(&b, `<rect class="hit" x="%.1f" y="0" width="%.1f" height="%.0f"><title>%s</title></rect>`, px-step/2, step, h,
			html.EscapeString(sig3(v)+" "+unit+", "+when))
	}
	b.WriteString("</svg>")
	return raw(b.String())
}

func (pg *page) open(title, sub string) {
	pg.f(`<section class="card"><h2>%s</h2><p class="sub">%s</p>`, title, sub)
}

func (pg *page) close() { pg.f("</section>\n") }

// thead opens a table. A header starting with "#" is a right-aligned numeric column.
func (pg *page) thead(cols ...string) {
	pg.f(`<div class="scroll"><table><thead><tr>`)
	for _, c := range cols {
		if name, num := strings.CutPrefix(c, "#"); num {
			pg.f(`<th class="n">%s</th>`, name)
		} else {
			pg.f(`<th>%s</th>`, c)
		}
	}
	pg.f(`</tr></thead><tbody>`)
}

func (pg *page) tend() { pg.f("</tbody></table></div>") }

func (pg *page) machine(s Snapshot) {
	p := s.Policy
	if p == nil {
		return
	}
	pg.open("Machine", "Declared by the operator in policy.json. Nothing here is probed from the OS.")
	pg.f(`<div class="grid2"><dl class="kv">`)
	row := func(k, v string) {
		if v != "" {
			pg.f(`<dt>%s</dt><dd>%s</dd>`, k, v)
		}
	}
	d := p.Device
	osArch := d.OS
	if d.Arch != "" {
		osArch = strings.TrimPrefix(d.OS+"/"+d.Arch, "/")
	}
	row("Purpose", p.Purpose)
	row("Device", d.Name)
	row("System", osArch)
	row("CPU cores", count(int64(d.CPUCores)))
	row("RAM", mb(d.RAMTotalMB))
	row("Storage", strings.TrimSpace(d.StorageKind+" "+gb(d.StorageGB)))
	row("Network", d.Network)
	pg.f(`</dl><dl class="kv">`)
	row("RAM budget", mb(p.RAMBudgetMB))
	if p.CacheReserveMB > 0 {
		row("Cache reserve", fmt.Sprintf("%d MB, so jobs plan from %d MB", p.CacheReserveMB, p.JobRAMMB))
	}
	row("Scratch budget", gb(p.ScratchBudgetGB))
	row("Output budget", gb(p.OutputBudgetGB))
	row("Protected paths", count(int64(p.Protected)))
	if h := s.Hwtest; h != nil && h.Recommend.RAMBudgetMB > 0 {
		row("Measured", fmt.Sprintf("the hardware test %s supports a RAM budget of %d MB", ageWords(s.Time, h.Finished), h.Recommend.RAMBudgetMB))
	}
	if t := s.Switches.Throttle; t != nil {
		row("Throttle", fmt.Sprintf("governed jobs capped to %d%% for %s more: %s", t.JobsPct, span(t.Until.Sub(s.Time)), oneLine(t.Why)))
	}
	pg.f(`</dl></div>`)
	pg.close()
}

func mb(v int64) string {
	if v <= 0 {
		return ""
	}
	return strconv.FormatInt(v, 10) + " MB"
}

func (pg *page) service(s Snapshot) {
	sv, sw := s.Service, s.Switches
	if !sv.Known && s.Watch.Samples == 0 {
		return
	}
	state := "not running"
	if sv.Alive {
		state = fmt.Sprintf("%s, pid %d", sv.State, sv.PID)
	}
	auto := "Automatic changes are off: proposals wait for the operator."
	if sw.AutoApply {
		auto = "Automatic changes are on."
	}
	pg.open("Service", fmt.Sprintf("%s. %d cycles so far, one every %s. %s", state, sv.Cycles, span(time.Duration(sw.IntervalSec)*time.Second), auto))
	if sv.LastError != "" {
		pg.f(`<p>`)
		pg.status("failed")
		pg.f(` last error: %s</p>`, oneLine(sv.LastError))
	}
	if len(sv.Findings) > 0 {
		pg.thead("Found", "Kind", "Summary", "Mechanism")
		for _, f := range sv.Findings {
			pg.f(`<tr><td>`)
			if f.Severity == "warn" {
				pg.f(`<span class="st">%swarn</span>`, icon("warn"))
			} else {
				pg.f(`<span class="st">%s%s</span>`, icon("off"), f.Severity)
			}
			pg.f(`</td><td class="nw">%s</td><td class="wide">%s</td><td class="wide">%s</td></tr>`, findingKey(f), oneLine(f.Summary), oneLine(f.Cause))
		}
		pg.tend()
	} else if sv.Known {
		pg.f(`<p class="sub">No findings in the last cycle.</p>`)
	}
	if n := len(s.Watch.CPU.Points); n > 0 {
		pg.f(`<details><summary>Sample values (%d plotted of %d kept, oldest first)</summary>`, n, s.Watch.Samples)
		pg.thead("#Sample", "#One core, MB/s", "#Synced write, ms")
		for i := range s.Watch.CPU.Points {
			fs := ""
			if i < len(s.Watch.Fsync.Points) {
				fs = sig3(s.Watch.Fsync.Points[i])
			}
			pg.f(`<tr><td class="n">%d</td><td class="n">%s</td><td class="n">%s</td></tr>`, i+1, sig3(s.Watch.CPU.Points[i]), fs)
		}
		pg.tend()
		pg.f(`</details>`)
	}
	if len(sv.Log) > 0 {
		pg.f(`<details><summary>Service log, last %d lines</summary><pre>`, len(sv.Log))
		for _, l := range sv.Log {
			pg.f("%s\n", l)
		}
		pg.f(`</pre></details>`)
	}
	pg.close()
}

func (pg *page) corrections(s Snapshot) {
	c := s.Corrections
	if c.Entries == 0 {
		return
	}
	pg.open("Corrections", fmt.Sprintf("What the service proposed or changed. Counted by where each correction ended: %d proposed, %d applied, %d kept, %d rolled back, %d refused, %d failed.",
		c.Counts["proposed"], c.Counts["applied"], c.Counts["kept"], c.Counts["rolled-back"], c.Counts["refused"], c.Counts["failed"]))
	pg.f(`<p>`)
	if c.ChainError == "" {
		pg.f(`<span class="st">%sjournal intact</span>: all %d entries pass the chain and signature check.`, icon("good"), c.Entries)
	} else {
		pg.f(`<span class="st">%sjournal fails verification</span> after %d of %d entries: %s`, icon("bad"), c.Verified, c.Entries, oneLine(c.ChainError))
	}
	pg.f(`</p>`)
	pg.thead("When", "Id", "Action", "By", "Status", "Finding", "Detail")
	for _, e := range c.Recent {
		detail := oneLine(e.Detail)
		if e.BeforeMs > 0 && e.AfterMs > 0 {
			detail = strings.TrimSpace(fmt.Sprintf("%s canary %d ms before, %d ms after", detail, e.BeforeMs, e.AfterMs))
		}
		pg.f(`<tr><td class="nw">%s</td><td><code>%s</code></td><td class="nw">%s</td><td>%s</td><td>`,
			ageWords(s.Time, e.Time), e.ID, strings.TrimSpace(e.Action+" "+params(e.Params)), e.Source)
		pg.status(e.Status)
		pg.f(`</td><td>%s</td><td class="wide">%s</td></tr>`, e.Finding, detail)
	}
	pg.tend()
	pg.close()
}

func (pg *page) hwtest(s Snapshot) {
	h := s.Hwtest
	if h == nil {
		return
	}
	pressure := "Pressure phases were not allowed."
	if h.Pressure {
		pressure = "Pressure phases were allowed."
	}
	pg.open("Hardware test", fmt.Sprintf("Run %s, scale %s, finished %s, took %s. %s", h.ID, h.Scale, ageWords(s.Time, h.Finished),
		seconds(h.Finished.Sub(h.Started).Seconds()), pressure))
	longest := 0.0
	for _, ph := range h.Phases {
		longest = math.Max(longest, ph.Seconds)
	}
	pg.thead("Phase", "Status", "#Time", "", "Headline numbers")
	for _, ph := range h.Phases {
		pg.f(`<tr><td>%s</td><td>`, ph.Name)
		pg.status(ph.Status)
		pg.f(`</td><td class="n">%s</td><td class="barc">`, seconds(ph.Seconds))
		if longest > 0 && ph.Seconds > 0 {
			pg.f(`<span class="bar" style="width:%.1f%%" title="%s"></span>`, ph.Seconds/longest*100, ph.Name+": "+seconds(ph.Seconds))
		}
		pg.f(`</td><td class="wide">`)
		for i, m := range ph.Key {
			if i > 0 {
				pg.f(` &middot; `)
			}
			pg.f(`%s <b>%s</b>`, m.Name, m.amount())
		}
		if ph.Error != "" {
			pg.f(`<div>%s</div>`, oneLine(ph.Error))
		}
		pg.f(`</td></tr>`)
	}
	pg.tend()
	if len(h.Findings) > 0 {
		pg.f(`<h3>Findings</h3><ul>`)
		for _, f := range h.Findings {
			pg.f(`<li>%s</li>`, oneLine(f))
		}
		pg.f(`</ul>`)
	}
	r := h.Recommend
	if r.RAMBudgetMB > 0 || r.MaxUseful > 0 || r.Storage != "" || len(r.Basis) > 0 {
		pg.f(`<h3>Recommended policy</h3><dl class="kv">`)
		if r.RAMBudgetMB > 0 {
			pg.f(`<dt>ram_budget_mb</dt><dd>%d</dd>`, r.RAMBudgetMB)
		}
		if r.MaxUseful > 0 {
			pg.f(`<dt>max useful jobs</dt><dd>%d</dd>`, r.MaxUseful)
		}
		if r.Storage != "" {
			pg.f(`<dt>storage</dt><dd>%s</dd>`, r.Storage)
		}
		pg.f(`</dl>`)
		if len(r.Basis) > 0 {
			pg.f(`<ul>`)
			for _, b := range r.Basis {
				pg.f(`<li>%s</li>`, oneLine(b))
			}
			pg.f(`</ul>`)
		}
	}
	pg.close()
}

func (pg *page) bench(s Snapshot) {
	if len(s.Bench) == 0 {
		return
	}
	pg.open("Benchmarks", "Median wall time of the passing runs under each label. Bars share one scale within a benchmark; shorter is faster. A label marked noisy is not evidence.")
	for _, b := range s.Bench {
		pg.f(`<h3>%s <small>%d runs recorded</small></h3>`, b.Name, b.Runs)
		top := 0.0
		for _, g := range b.Groups {
			top = math.Max(top, g.MedianWall)
		}
		pg.thead("Label", "", "#Median", "#Against first", "#Runs", "#Failed", "")
		for _, g := range b.Groups {
			pg.f(`<tr><td class="nw">%s</td><td class="barc">`, g.Label)
			if top > 0 && g.MedianWall > 0 {
				pg.f(`<span class="bar" style="width:%.1f%%" title="%s"></span>`, g.MedianWall/top*100, g.Label+": "+seconds(g.MedianWall))
			}
			vs := signed(g.VsFirstPct) + "%"
			switch {
			case g.Baseline:
				vs = "baseline"
			case g.Runs == 0:
				vs = "no passing run"
			}
			pg.f(`</td><td class="n">%s</td><td class="n">%s</td><td class="n">%d</td><td class="n">%d</td><td>`, seconds(g.MedianWall), vs, g.Runs, g.Failed)
			if g.Noisy {
				pg.f(`<span class="st">%snoisy</span>`, icon("warn"))
			}
			pg.f(`</td></tr>`)
		}
		pg.tend()
		if b.Bad > 0 {
			pg.f(`<p class="sub">%d corrupt ledger line(s) were skipped.</p>`, b.Bad)
		}
	}
	pg.close()
}

func (pg *page) tune(s Snapshot) {
	if len(s.Tune) == 0 {
		return
	}
	pg.open("Tune profiles", "The job count each workload measured fastest at on this machine.")
	pg.thead("Profile", "#Jobs", "#Wall", "#MB per job", "#CPUs", "Measured", "Sweep stopped on")
	for _, t := range s.Tune {
		pg.f(`<tr><td>%s</td><td class="n"><b>%d</b></td><td class="n">%s</td><td class="n">%s</td><td class="n">%s</td><td class="nw">%s</td><td class="wide">%s</td></tr>`,
			t.Name, t.Jobs, seconds(t.WallSec), count(t.PerJobMB), count(int64(t.CPUs)), ageWords(s.Time, t.Time), oneLine(t.StoppedOn))
	}
	pg.tend()
	pg.close()
}

func (pg *page) lab(s Snapshot) {
	if len(s.Lab) == 0 {
		return
	}
	pg.open("Lab", "Programs under optimization. Verdicts are the lab's own timing of each variant against the baseline, not the proposer's claim.")
	for _, t := range s.Lab {
		pg.f(`<h3>%s</h3><p class="meta"><code>%s</code> &middot; <code>%s</code></p>`, t.Name, t.Dir, strings.Join(t.Run, " "))
		if t.Profiled == nil {
			pg.f(`<p class="sub">Not profiled yet.</p>`)
		} else {
			pg.f(`<p>Warm run <b>%s</b>, first run <b>%s</b>, spread %s%%. Profiled %s; %d experiment(s) so far.</p>`,
				seconds(t.WarmSec), seconds(t.ColdSec), sig3(t.SpreadPct), ageWords(s.Time, *t.Profiled), t.Experiments)
		}
		if len(t.Inefficiencies) > 0 {
			pg.f(`<ul>`)
			for _, in := range t.Inefficiencies {
				pg.f(`<li><b>%s</b>: %s</li>`, in.Kind, oneLine(in.Summary))
			}
			pg.f(`</ul>`)
		}
		if t.Forged > 0 {
			pg.f(`<p><span class="st">%s%d experiment record(s) fail their signature</span> and are not shown.</p>`, icon("bad"), t.Forged)
		}
		if len(t.Recent) > 0 {
			pg.thead("When", "Variant", "Verdict", "#Median against baseline", "#Runs", "#Time spent")
			for _, e := range t.Recent {
				delta := signed(e.DeltaPct) + "%"
				if e.Verdict == "broken" {
					delta = ""
				}
				pg.f(`<tr><td class="nw">%s</td><td>%s</td><td>`, ageWords(s.Time, e.Time), e.Label)
				pg.status(e.Verdict)
				pg.f(`</td><td class="n">%s</td><td class="n">%d</td><td class="n">%s</td></tr>`, delta, e.Runs, seconds(e.SpentSec))
			}
			pg.tend()
		}
	}
	pg.close()
}

func (pg *page) gate(s Snapshot) {
	g := s.Gate
	if g == nil {
		return
	}
	sealed := "The checking material was sealed."
	if !g.Sealed {
		sealed = "The checking material was NOT sealed, so this cannot be a pass."
	}
	pg.open("Check gate", fmt.Sprintf("Newest receipt: %s, %s, %s wall (%s if the checks ran one after another). %s The receipt's signature is not verified here; jm check verify does that.",
		g.Repo, ageWords(s.Time, g.Time), seconds(g.WallSec), seconds(g.SerialSec), sealed))
	pg.f(`<p>Verdict: `)
	pg.status(g.Verdict)
	pg.f(`</p>`)
	pg.thead("Status", "Check", "#Time", "Summary")
	for _, c := range g.Checks {
		pg.f(`<tr><td>`)
		pg.status(c.Status)
		pg.f(`</td><td>%s</td><td class="n">%s</td><td class="wide">%s</td></tr>`, c.Name, seconds(c.Seconds), oneLine(c.Summary))
	}
	pg.tend()
	pg.close()
}
