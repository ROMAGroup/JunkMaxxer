package report

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// agentCall renders the agent format and fails the test on an error.
func agentCall(t *testing.T, home string, s Snapshot, o AgentOptions) (payload, cursor string) {
	t.Helper()
	payload, cursor, err := Agent(home, s, o)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(payload, "@"+cursor) {
		t.Fatalf("the payload must end with its cursor %q:\n%s", cursor, payload)
	}
	return payload, cursor
}

// tags lists the sections present in a payload, in order.
func tags(payload string) string {
	var out []string
	for _, l := range strings.Split(payload, "\n") {
		if m := regexp.MustCompile(`^([a-z]{1,2}):`).FindStringSubmatch(l); m != nil {
			out = append(out, m[1])
		}
	}
	return strings.Join(out, " ")
}

func TestAgentFormatIsHalfTheJSONAndAnUnchangedMachineCostsAFewBytes(t *testing.T) {
	home, s := t.TempDir(), fixture()
	full, cursor := agentCall(t, home, s, AgentOptions{})
	asJSON, err := JSON(s)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	again, cursor2 := agentCall(t, home, s, AgentOptions{Since: cursor})
	t.Logf("agent format %d bytes; indented JSON %d bytes (%.0f%%); compact JSON %d bytes (%.0f%%); unchanged delta %d bytes",
		len(full), len(asJSON), 100*float64(len(full))/float64(len(asJSON)), len(compact), 100*float64(len(full))/float64(len(compact)), len(again))
	if len(full)*2 > len(asJSON) {
		t.Errorf("agent format is %d bytes, more than half of the %d bytes of indented JSON", len(full), len(asJSON))
	}
	if len(again) >= 80 {
		t.Errorf("a call on unchanged state returned %d bytes: %q", len(again), again)
	}
	if again != "@"+cursor || cursor2 != cursor {
		t.Errorf("unchanged state should return its cursor and nothing else, got %q (cursor was %q)", again, cursor)
	}
}

func TestAgentDeltaCarriesOnlyTheSectionsThatChanged(t *testing.T) {
	home, s := t.TempDir(), fixture()
	_, cursor := agentCall(t, home, s, AgentOptions{})

	s.Bench[0].Groups[1].MedianWall = 39.9
	s.Switches.Calls24h = 3
	delta, cursor2 := agentCall(t, home, s, AgentOptions{Since: cursor})
	if got := tags(delta); got != "st be" {
		t.Fatalf("changed sections = %q, want %q:\n%s", got, "st be", delta)
	}
	if cursor2 == cursor {
		t.Error("the cursor did not move although the state changed")
	}
	// The new cursor covers the change; the old one still describes what its holder saw.
	if again, _ := agentCall(t, home, s, AgentOptions{Since: cursor2}); again != "@"+cursor2 {
		t.Errorf("after the delta, nothing should be left to send: %q", again)
	}
	if old, _ := agentCall(t, home, s, AgentOptions{Since: cursor}); tags(old) != "st be" {
		t.Errorf("a reader still on the old cursor must get the same delta, got sections %q", tags(old))
	}
}

func TestAgentDeltaIgnoresTheClock(t *testing.T) {
	// Ages are relative to now, so every age in the payload changes as time passes. That must not
	// count as a change, or no delta would ever be empty.
	home, s := t.TempDir(), fixture()
	first, cursor := agentCall(t, home, s, AgentOptions{})
	s.Time = s.Time.Add(7 * time.Minute)
	later, _ := agentCall(t, home, s, AgentOptions{})
	if first == later {
		t.Fatal("the test is not testing anything: ages did not move")
	}
	if delta, _ := agentCall(t, home, s, AgentOptions{Since: cursor}); delta != "@"+cursor {
		t.Errorf("seven minutes later with nothing changed, the delta is not empty:\n%s", delta)
	}
}

func TestAgentDeltaAnnouncesASectionThatWentAway(t *testing.T) {
	home, s := t.TempDir(), fixture()
	_, cursor := agentCall(t, home, s, AgentOptions{})
	s.Bench, s.Switches.Throttle = nil, nil
	s.Derive()
	delta, _ := agentCall(t, home, s, AgentOptions{Since: cursor})
	lines := "\n" + delta + "\n"
	if !strings.Contains(lines, "\n-be\n") {
		t.Errorf("the benchmarks are gone but the delta does not say so:\n%s", delta)
	}
	if !strings.Contains(lines, "\nms:t\nbench\n") {
		t.Errorf("the delta should list bench as not set up now:\n%s", delta)
	}
	if strings.Contains(delta, "thr") {
		t.Errorf("the throttle ended but its columns are still sent:\n%s", delta)
	}
}

func TestAgentUnknownCursorGetsTheFullReportAndSaysSo(t *testing.T) {
	home, s := t.TempDir(), fixture()
	full, _ := agentCall(t, home, s, AgentOptions{})
	got, _ := agentCall(t, home, s, AgentOptions{Since: "deadbeef"})
	if got != "!unknown cursor: full report\n"+full {
		t.Errorf("an unknown cursor must fall back to everything, marked:\n%s", got)
	}
	// A damaged state file is the same case: deltas are lost, answers are not.
	if err := os.WriteFile(cursorPath(home), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, cursor := agentCall(t, home, s, AgentOptions{Since: "deadbeef"})
	if !strings.HasPrefix(got, "!unknown cursor") {
		t.Errorf("damaged cursor state: %s", got)
	}
	if again, _ := agentCall(t, home, s, AgentOptions{Since: cursor}); again != "@"+cursor {
		t.Errorf("the state file was not repaired: %q", again)
	}
}

func TestAgentCursorAcceptsTheLineAsPrinted(t *testing.T) {
	home, s := t.TempDir(), fixture()
	_, cursor := agentCall(t, home, s, AgentOptions{})
	if got, _ := agentCall(t, home, s, AgentOptions{Since: " @" + cursor + "\n"}); got != "@"+cursor {
		t.Errorf("a cursor pasted with its @ and whitespace was not recognised: %q", got)
	}
}

func TestAgentSectionsFilter(t *testing.T) {
	home, s := t.TempDir(), fixture()
	only, _ := agentCall(t, home, s, AgentOptions{Sections: []string{"po, be", "ck"}})
	if got := tags(only); got != "po be ck" {
		t.Errorf("sections = %q, want %q", got, "po be ck")
	}
	if _, _, err := Agent(home, s, AgentOptions{Sections: []string{"nope"}}); err == nil || !strings.Contains(err.Error(), "st po fd") {
		t.Errorf("an unknown section must be refused with the list of real ones, got %v", err)
	}
	// The log tail changes every cycle, so it is sent only when asked for.
	def, _ := agentCall(t, home, s, AgentOptions{})
	if strings.Contains(def, "lg:") {
		t.Error("the service log is in the default payload")
	}
	if all, _ := agentCall(t, home, s, AgentOptions{Sections: []string{"all"}}); !strings.Contains(all, "lg:t\n") || !strings.Contains(all, "cycle 312") {
		t.Errorf("sections=all should include the log tail:\n%s", all)
	}
}

func TestAgentFilteredCallKeepsWhatTheReaderAlreadySaw(t *testing.T) {
	home, s := t.TempDir(), fixture()
	_, cursor := agentCall(t, home, s, AgentOptions{})
	s.Gate.Verdict = "PASS"
	s.Derive()
	delta, cursor2 := agentCall(t, home, s, AgentOptions{Since: cursor, Sections: []string{"ck"}})
	if tags(delta) != "ck" {
		t.Fatalf("filtered delta sections = %q:\n%s", tags(delta), delta)
	}
	if rest, _ := agentCall(t, home, s, AgentOptions{Since: cursor2}); rest != "@"+cursor2 {
		t.Errorf("asking for one section made the reader forget the others:\n%s", rest)
	}
	// A reader that only ever asked for one section has not seen the rest.
	_, narrow := agentCall(t, home, s, AgentOptions{Sections: []string{"ck"}})
	if widened, _ := agentCall(t, home, s, AgentOptions{Since: narrow}); !strings.Contains(widened, "po:") || strings.Contains(widened, "ck:") {
		t.Errorf("widening a filtered cursor should send exactly the unseen sections:\n%s", widened)
	}
}

func TestAgentOmitsDefaultsEmptyColumnsAndEmptySections(t *testing.T) {
	home := t.TempDir()
	fresh := Collect(home, fixtureNow)
	payload, _ := agentCall(t, home, fresh, AgentOptions{})
	want := "st:dir\n" + short(fresh.Directive) + "\nms:t\npolicy\nservice\nhwtest\nbench\ntune\nlab\ncheck\n"
	if !strings.HasPrefix(payload, want) || tags(payload) != "st ms" {
		t.Errorf("a machine with everything at its default should say only that:\n%s", payload)
	}
	// On the full fixture: columns whose every row is the default are gone, and rows lose their
	// trailing defaults.
	full, _ := agentCall(t, home, fixture(), AgentOptions{})
	for _, want := range []string{
		"st:on|ag|svc|by|calls|canary|thr|thru|why|dir\n",  // no auto, ivl, prov, cap, err, lerr
		"ev:n|proposed|applied|kept|rolled-back|refused\n", // intact chain, nothing failed
		"ck:v|age|wall|sum|repo\n",                         // sealed is the default
		"\ngotest|before|5||42.1|base\n",                   // no fail, not noisy
		"\n|lean|1|1|55|+30.6|1\n",                         // name repeats the row above
		"\nseal||.21|61 files match the seal\n",            // pass is the default status
		"\nproofs|unchecked|.01|lake is not installed\n",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("payload lacks %q:\n%s", want, full)
		}
	}
}

func TestAgentTextCannotAddRowsColumnsOrSections(t *testing.T) {
	home := t.TempDir()
	plainPayload, _ := agentCall(t, home, fixture(), AgentOptions{Sections: []string{"all"}})
	known := map[string]int{}
	for _, sec := range agentSections(Snapshot{}, nil) {
		known[sec.tag] = len(sec.cols)
	}
	// Text that tries to end its cell, end its row, and then pose as each kind of structural line.
	for _, attack := range []string{"|x|y\nst:on\n-po\n@00000000\n!note", "st:on|", "-po", "@00000000", "!note", "be:name\n"} {
		s := fixture()
		rewrite(reflectValue(&s), func(old string) string {
			if strings.Contains(attack, "\n") && !strings.HasSuffix(attack, "\n") {
				return old + attack
			}
			return attack + old
		})
		payload, _ := agentCall(t, home, s, AgentOptions{Sections: []string{"all"}})
		lines := strings.Split(payload, "\n")
		width, headers := 0, []string{}
		for i, l := range lines[:len(lines)-1] {
			if tag, cols, ok := strings.Cut(l, ":"); ok && known[tag] > 0 && !strings.ContainsAny(cols, " /") {
				width = strings.Count(cols, "|") + 1
				headers = append(headers, tag)
				continue
			}
			if strings.HasPrefix(l, "-") || strings.HasPrefix(l, "@") || strings.HasPrefix(l, "!") {
				t.Fatalf("attack %q, line %d: text became the control line %q", attack, i+1, l)
			}
			if n := strings.Count(l, "|") + 1; n > width {
				t.Fatalf("attack %q, line %d has %d cells under a %d-column header: %q", attack, i+1, n, width, l)
			}
		}
		if got, want := strings.Join(headers, " "), tags(plainPayload); got != want {
			t.Errorf("attack %q changed the sections: %q, want %q", attack, got, want)
		}
		if got, want := len(lines), strings.Count(plainPayload, "\n")+1; got != want {
			t.Errorf("attack %q changed the number of lines: %d, want %d", attack, got, want)
		}
	}
}

func TestAgentNeverRevealsTheHome(t *testing.T) {
	home := t.TempDir()
	s := fixture()
	s.Home = home
	// The path can turn up in any text: an error message, a log line, a folder inside the home, in
	// either slash direction and any letter case.
	variants := []string{home, strings.ReplaceAll(home, `\`, "/"), strings.ToUpper(home), strings.ToLower(home)}
	i := 0
	rewrite(reflectValue(&s), func(old string) string {
		i++
		return old + " " + variants[i%len(variants)] + `\lab\x`
	})
	s.Home = home
	payload, _ := agentCall(t, home, s, AgentOptions{Sections: []string{"all"}})
	low := strings.ToLower(strings.ReplaceAll(payload, `\`, "/"))
	if strings.Contains(low, strings.ToLower(strings.ReplaceAll(home, `\`, "/"))) {
		t.Fatalf("the home's location is in the agent payload:\n%s", payload)
	}
	if !strings.Contains(payload, "JM_HOME") {
		t.Error("expected the placeholder where the path was")
	}
	if got := Scrub(`C:\x and c:/X/y`, `/`); got != `C:\x and c:/X/y` {
		t.Errorf("a root home must not rewrite every path: %q", got)
	}
}

func TestLegendExplainsEverySectionAndColumn(t *testing.T) {
	for _, sec := range agentSections(Snapshot{}, nil) {
		if !regexp.MustCompile(`(?m)(^|\. )` + sec.tag + ` `).MatchString(Legend) {
			t.Errorf("the legend does not introduce section %q", sec.tag)
		}
		for _, col := range sec.cols {
			if !regexp.MustCompile(`\b` + regexp.QuoteMeta(col) + `\b`).MatchString(Legend) {
				t.Errorf("the legend does not mention column %q of section %q", col, sec.tag)
			}
		}
	}
	// The legend is paid for once; the payload on every call. It must never be in the payload.
	payload, _ := agentCall(t, t.TempDir(), fixture(), AgentOptions{})
	if strings.Contains(payload, "significant figures") || strings.Contains(payload, "CURSOR") {
		t.Error("the legend leaked into the payload")
	}
}

func TestCursorStateStaysSmall(t *testing.T) {
	home, s := t.TempDir(), fixture()
	var first string
	for i := 0; i < maxCursors+20; i++ {
		s.Switches.Calls24h = int64(i)
		_, c := agentCall(t, home, s, AgentOptions{})
		if i == 0 {
			first = c
		}
	}
	f, err := loadCursors(home)
	if err != nil || len(f.Cursors) != maxCursors {
		t.Fatalf("cursor file holds %d cursors (err %v), want it capped at %d", len(f.Cursors), err, maxCursors)
	}
	// The pushed-out reader is not stranded: it gets everything once.
	if got, _ := agentCall(t, home, s, AgentOptions{Since: first}); !strings.HasPrefix(got, "!unknown cursor") {
		t.Errorf("an expired cursor should fall back to the full report: %.60q", got)
	}
	if st, err := os.Stat(cursorPath(home)); err != nil || st.Size() > 32<<10 {
		t.Errorf("cursor file size %v (err %v): the state must stay a few kilobytes", st.Size(), err)
	}
}

func TestMeasurementsAreRoundedButSettingsAreExact(t *testing.T) {
	home, s := t.TempDir(), fixture()
	s.Policy.RAMBudgetMB = 6143 // a setting: must not be rounded to 6140
	s.Bench[0].Groups[0].MedianWall = 42.13579
	payload, _ := agentCall(t, home, s, AgentOptions{Sections: []string{"po", "be"}})
	if !strings.Contains(payload, "\n6143|1024|") {
		t.Errorf("a budget was rounded:\n%s", payload)
	}
	if !strings.Contains(payload, "|42.1|") || strings.Contains(payload, "42.13") {
		t.Errorf("a timing was not cut to three significant figures:\n%s", payload)
	}
}

func TestOperatorGuideCarriesTheLegendVerbatim(t *testing.T) {
	doc, err := os.ReadFile("../../REPORT.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ReplaceAll(string(doc), "\r\n", "\n"), "```\n"+Legend+"\n```") {
		t.Error("REPORT.md does not quote the agent format's legend exactly; copy it from `jm report -agent -legend`")
	}
}

func TestScrubPathCatchesEverySpellingOfAFolder(t *testing.T) {
	const dir = `C:\Users\someone\src\app`
	for _, in := range []string{
		`open C:\Users\someone\src\app\main.go failed`,
		`open C:/Users/someone/src/app/main.go failed`,
		`open c:\users\SOMEONE\src\app\main.go failed`, // Windows does not care about case
		`open C:\Users\someone\src\app\ failed`,
	} {
		out := ScrubPath(in, dir, "TARGET")
		if strings.Contains(strings.ToLower(out), "someone") || !strings.Contains(out, "TARGET") {
			t.Errorf("%q -> %q", in, out)
		}
	}
	if out := ScrubPath("a /srv/app/x and /srv/app again", "/srv/app/", "TARGET"); out != "a TARGET/x and TARGET again" {
		t.Errorf("trailing slash: %q", out)
	}
	// A root would match every path in the text, and an empty path every position.
	for _, root := range []string{"", "/", `C:\`, "C:"} {
		if out := ScrubPath(`see C:\tmp and /tmp`, root, "X"); out != `see C:\tmp and /tmp` {
			t.Errorf("root %q rewrote the text: %q", root, out)
		}
	}
	if out := ScrubPath("short", `C:\a\very\long\path`, "X"); out != "short" {
		t.Errorf("%q", out)
	}
	if out := Scrub(`read C:/JM/Home/policy.json`, `c:\jm\home`); out != "read JM_HOME/policy.json" {
		t.Errorf("Scrub: %q", out)
	}
}

func TestScrubPathKnowsOtherWaysToWriteAWindowsPath(t *testing.T) {
	for _, in := range []string{`{"a": "C:\\Users\\someone\\src"}`, "cd /c/Users/someone/src"} {
		if out := ScrubPath(in, `C:\Users\someone`, "HOME"); strings.Contains(out, "someone") || !strings.Contains(out, "HOME") {
			t.Errorf("%q -> %q", in, out)
		}
	}
}
