package report

import (
	"regexp"
	"strings"
	"testing"
)

func TestHTMLEscapesEveryValue(t *testing.T) {
	// Every string in the snapshot carries markup. None of it may reach the page as markup.
	page := HTML(hostile(`<script>alert(1)</script><img src=x onerror=y>" onmouseover="z" '&`))
	for _, bad := range []string{"<script", "<img", `" onmouseover="`, "onerror=y>"} {
		if i := strings.Index(page, bad); i >= 0 {
			t.Fatalf("unescaped %q reached the page: ...%s...", bad, page[max(i-80, 0):min(i+80, len(page))])
		}
	}
	if n := strings.Count(page, "&lt;script&gt;alert(1)&lt;/script&gt;"); n < 60 {
		t.Errorf("only %d escaped values on the page; the hostile fixture has far more strings than that", n)
	}
}

func TestHTMLIsSelfContained(t *testing.T) {
	page := HTML(fixture())
	// Nothing fetched and nothing executable: the page must work from a mail attachment, offline.
	for _, bad := range []string{"http://", "https://", "<script", "<link", "<iframe", " src=", " href=", "@import", "url(", "javascript:"} {
		if strings.Contains(page, bad) {
			t.Errorf("the page contains %q", bad)
		}
	}
	for _, want := range []string{"<!DOCTYPE html>", "prefers-color-scheme:dark", `content="default-src 'none'; style-src 'unsafe-inline'"`, "<svg class=\"spark\""} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

var htmlTag = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9]*)[^<>]*?(/?)>`)

func TestHTMLTagsAreBalanced(t *testing.T) {
	// SVG elements are not void in HTML: an unclosed <path> would swallow the marks after it.
	void := map[string]bool{"meta": true, "br": true}
	for name, s := range map[string]Snapshot{"full": fixture(), "empty": {Time: fixtureNow}, "hostile": hostile("</td></table><b>")} {
		page := HTML(s)
		// The stylesheet is not markup.
		if i, j := strings.Index(page, "<style>"), strings.Index(page, "</style>"); i >= 0 && j > i {
			page = page[:i] + page[j+len("</style>"):]
		}
		var stack []string
		for _, m := range htmlTag.FindAllStringSubmatch(page, -1) {
			closing, tag, selfClosed := m[1] == "/", strings.ToLower(m[2]), m[3] == "/"
			switch {
			case selfClosed || (void[tag] && !closing):
			case !closing:
				stack = append(stack, tag)
			case len(stack) == 0 || stack[len(stack)-1] != tag:
				t.Fatalf("%s page: </%s> closes %v", name, tag, stack)
			default:
				stack = stack[:len(stack)-1]
			}
		}
		if len(stack) != 0 {
			t.Errorf("%s page: unclosed %v", name, stack)
		}
	}
}

func TestHTMLShowsStatusAsIconAndWordNeverColourAlone(t *testing.T) {
	page := HTML(fixture())
	for _, word := range []string{"INCOMPLETE", "unchecked", "applied", "refused", "faster", "broken", "failed", "noisy"} {
		if !regexp.MustCompile(`<svg class="ic [a-z]+"[^>]*>.*?</svg>` + word).MatchString(page) {
			t.Errorf("status %q is not shown as an icon followed by its word", word)
		}
	}
}

func TestHTMLGivesSparklineValuesWithoutHovering(t *testing.T) {
	page := HTML(fixture())
	// The newest value, the median and the range are printed on the tile, and every plotted point is
	// in the table under the service card: hover is a convenience, not the only way to a number.
	for _, want := range []string{"One-core speed", ">639 <small>MB/s</small>", "median 803", "range 639 to 820", "Sample values (48 plotted of 288 kept"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if n := strings.Count(page, `<rect class="hit"`); n != 96 {
		t.Errorf("%d hover targets, want one per plotted point of two sparklines (96)", n)
	}
}
