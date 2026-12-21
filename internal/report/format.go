package report

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// sig3 formats a measurement to three significant figures. The numbers in a report are timings of
// real work on a noisy machine: digits past the third are noise, and they cost a reader (and a
// model's context) as much as the first three.
func sig3(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "?"
	}
	if v == 0 {
		return "0"
	}
	a, sign, suffix := math.Abs(v), "", ""
	if v < 0 {
		sign = "-"
	}
	switch {
	case a >= 1e9:
		a, suffix = a/1e9, "G"
	case a >= 1e6:
		a, suffix = a/1e6, "M"
	case a >= 1e4:
		a, suffix = a/1e3, "k"
	}
	dec := 0
	switch {
	case a >= 1000:
		a = math.Round(a/10) * 10
	case a >= 100:
	case a >= 10:
		dec = 1
	case a >= 1:
		dec = 2
	default:
		dec = 2 - int(math.Floor(math.Log10(a)))
	}
	s := strconv.FormatFloat(a, 'f', dec, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "0" || s == "" {
		return "0"
	}
	return sign + s + suffix
}

// signed is sig3 with an explicit plus, for changes.
func signed(v float64) string {
	if v > 0 {
		return "+" + sig3(v)
	}
	return sig3(v)
}

// span is a duration in its largest sensible unit: a report needs "3h", not "3h4m11.2s".
func span(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	switch {
	case d < 90*time.Second:
		return strconv.Itoa(int(d.Seconds())) + "s"
	case d < 90*time.Minute:
		return strconv.Itoa(int(d.Minutes()+0.5)) + "m"
	case d < 36*time.Hour:
		return strconv.Itoa(int(d.Hours()+0.5)) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24+0.5)) + "d"
}

// age is a time relative to now, compact: "12m" is 12 minutes ago, "+12m" is 12 minutes ahead.
func age(now, t time.Time) string {
	if t.IsZero() {
		return ""
	}
	if t.After(now) {
		return "+" + span(t.Sub(now))
	}
	return span(now.Sub(t))
}

// ageWords is age for people.
func ageWords(now, t time.Time) string {
	switch {
	case t.IsZero():
		return "never"
	case t.After(now):
		return "in " + span(t.Sub(now))
	}
	return span(now.Sub(t)) + " ago"
}

// asciiFold maps the non-ASCII punctuation that models and tools commonly emit onto ASCII, so a
// summary reads naturally instead of as a row of question marks.
var asciiFold = strings.NewReplacer(
	"\u2018", "'", "\u2019", "'", "\u201c", `"`, "\u201d", `"`,
	"\u2013", "-", "\u2014", "-", "\u2026", "...", "\u2192", "->", "\u2190", "<-",
	"\u00d7", "x", "\u2265", ">=", "\u2264", "<=", "\u00b5", "u", "\u00b0", " deg", "\u00a0", " ",
)

// oneLine collapses all whitespace, including newlines, to single spaces. Every text in a report is
// a cell in a row; text written by a model or a command must not be able to break the layout.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// clean makes text safe for any console: one line, printable ASCII only. Windows consoles on
// legacy code pages render anything else as garbage, and a control character (an ANSI escape in a
// model's output, say) could repaint the screen.
func clean(s string) string {
	s = oneLine(asciiFold.Replace(s))
	ok := true
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			ok = false
			break
		}
	}
	if ok {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			b.WriteByte('?')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cut shortens s to at most n bytes of ASCII, marking the cut. For text that may hold other
// characters use cutRunes.
func cut(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	if n <= 2 {
		return s[:n]
	}
	return s[:n-2] + ".."
}

// cutRunes shortens s to at most n characters without splitting one.
func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 2 {
		return string(r[:max(n, 0)])
	}
	return string(r[:n-2]) + ".."
}

// params renders an action's integers in a stable order.
func params(p map[string]int64) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		keys[i] = k + "=" + strconv.FormatInt(p[k], 10)
	}
	return strings.Join(keys, " ")
}

// short is the first eight characters of a hash or id: enough to recognise it.
func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
