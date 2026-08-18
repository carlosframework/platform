//go:build browser

package console

// The Logs tab's layout invariants, measured in a real browser.
//
// Every claim in here was made by a human reading CSS and believing it, on
// the branch that built the pane (PR #209). These are the ones a Go test
// cannot reach: whether a monospaced column really lines up, whether the
// pane rather than the page takes the sideways overflow, whether the
// at-load scroll actually lands at the foot, and whether the muted ink is
// legible on its ground in the dark palette nothing has ever exercised.

import (
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
)

// logsPageWith builds the Logs tab over n records that deliberately vary in
// the two dimensions the pane pads: stream tag width (app vs platform) and
// host width. If the padding, the monospaced font or white-space:pre were
// wrong, these records are the ones that would show it.
func logsPageWith(n int) page {
	ts := time.Date(2026, 8, 16, 13, 49, 38, 0, time.UTC)
	var rows []applog.Record
	for i := 0; i < n; i++ {
		r := applog.Record{
			TS:     ts.Add(time.Duration(i) * time.Second),
			Stream: "app",
			Host:   "test1.bdk.oncarlos.com",
			Msg:    fmt.Sprintf(`time=2026-08-16T13:49:%02dZ level=INFO msg=request ref=%08x route="GET /" status=200 ms=0`, i%60, i*2654435761),
		}
		switch i % 3 {
		case 1:
			r.Stream, r.Msg = "platform", "instance woke (version ee59628)"
		case 2:
			r.Host = "a.oncarlos.com" // a short host, to exercise the padding
		}
		rows = append(rows, r)
	}
	// The two toned lines the pane colours, so a contrast measurement has
	// something to measure. Placed rather than counted in, so every test's
	// expected line count stays exactly n.
	if len(rows) >= 2 {
		rows[len(rows)-1].Level = applog.LevelError
		rows[len(rows)-2].Level = applog.LevelWarn
	}
	return page{
		Title: "Logs", CSRF: "tok", AppName: "taskmonger", ActiveTab: "logs", ActiveNav: "apps",
		Account: &Account{Name: "tom@keymail.dev", Sqid: "bdk"}, Nav: "/a/bdk",
		Address: "tom@keymail.dev", LogSince: "1h", LogRows: rows,
	}
}

// TestLogsPaneColumnsLineUp is the whole point of a fixed-width font: every
// message begins at the same x, whatever the stream tag and host beside it
// were. It is one assertion over three mechanisms — the window-wide padding
// in logsview.go, white-space:pre on the line, and the monospaced family —
// and it fails if any of the three is wrong.
func TestLogsPaneColumnsLineUp(t *testing.T) {
	t.Parallel()
	url := serveTemplate(t, "app_logs", logsPageWith(12))
	ctx := openPage(t, url, 1280, 900, schemeLight)
	settle(t, ctx)

	var lefts []float64
	evalJS(t, ctx, `Array.from(document.querySelectorAll("#logterm .tl-m"))
		.map(function (e) { return e.getBoundingClientRect().left; })`, &lefts)
	if len(lefts) != 12 {
		t.Fatalf("found %d message spans, want 12", len(lefts))
	}
	for i, l := range lefts {
		if d := l - lefts[0]; d > 0.5 || d < -0.5 {
			t.Fatalf("message %d starts at x=%.2f, line 0 starts at x=%.2f — the columns do not line up", i, l, lefts[0])
		}
	}

	// And the family really is monospaced: a wide glyph and a narrow one
	// must measure the same. A proportional fallback would sail through the
	// alignment check above whenever the padded prefixes happened to match.
	var wIsI bool
	evalJS(t, ctx, `(function () {
		var probe = document.createElement("span");
		probe.style.cssText = "position:absolute;visibility:hidden;white-space:pre";
		probe.style.font = getComputedStyle(document.querySelector("#logterm .tl-m")).font;
		document.body.appendChild(probe);
		probe.textContent = "WWWWWWWWWW"; var w = probe.getBoundingClientRect().width;
		probe.textContent = "iiiiiiiiii"; var i = probe.getBoundingClientRect().width;
		probe.remove();
		return Math.abs(w - i) < 0.5;
	})()`, &wIsI)
	if !wIsI {
		t.Fatal("the pane's font is not monospaced — 'W' and 'i' measure differently")
	}
}

// TestLogsPaneHasNoBlankLines guards the trap this pane was built around:
// white-space:pre on the PANE would turn the newlines between the line divs
// into rendered blank lines, doubling the height of every log. Measured,
// not read: the pane's scrollable height must be the lines' own heights and
// its padding, with nothing else in between.
func TestLogsPaneHasNoBlankLines(t *testing.T) {
	t.Parallel()
	url := serveTemplate(t, "app_logs", logsPageWith(10))
	ctx := openPage(t, url, 1280, 900, schemeLight)
	settle(t, ctx)

	var m struct {
		ScrollHeight float64 `json:"scrollHeight"`
		LinesHeight  float64 `json:"linesHeight"`
		PadY         float64 `json:"padY"`
		Lines        int     `json:"lines"`
	}
	evalJS(t, ctx, `(function () {
		var t = document.getElementById("logterm");
		var cs = getComputedStyle(t);
		var lines = Array.from(t.querySelectorAll(".tl"));
		return {
			scrollHeight: t.scrollHeight,
			linesHeight: lines.reduce(function (a, e) { return a + e.getBoundingClientRect().height; }, 0),
			padY: parseFloat(cs.paddingTop) + parseFloat(cs.paddingBottom),
			lines: lines.length
		};
	})()`, &m)

	if m.Lines != 10 {
		t.Fatalf("pane has %d lines, want 10", m.Lines)
	}
	if slack := m.ScrollHeight - (m.LinesHeight + m.PadY); slack > 2 || slack < -2 {
		t.Fatalf("pane is %.1fpx taller than its %d lines plus padding (%.1f + %.1f = %.1f, measured %.1f) — "+
			"something is rendering between the lines",
			slack, m.Lines, m.LinesHeight, m.PadY, m.LinesHeight+m.PadY, m.ScrollHeight)
	}
}

// TestLogsPaneTakesTheOverflow: lines do not wrap, so something has to
// scroll sideways — and it must be the pane, never the page. A page body
// that scrolls horizontally is the failure mode this whole design risks,
// and it is invisible in the HTML.
func TestLogsPaneTakesTheOverflow(t *testing.T) {
	t.Parallel()
	p := logsPageWith(6)
	// One line far wider than any viewport, the way a real stack trace or a
	// logfmt line with a long path arrives.
	p.LogRows[0].Msg = `time=2026-08-16T13:49:38.848Z level=ERROR msg="upstream refused" ` +
		`path=/data/very/long/path/that/goes/on/test1.bdk.oncarlos.com.db ` +
		`err="dial unix /run/carlos/test1.bdk.oncarlos.com.sock: connect: connection refused" retry=3 backoff=8s`

	for _, w := range []int64{1280, 390} { // desktop, then a phone
		w := w
		t.Run(fmt.Sprintf("%dpx", w), func(t *testing.T) {
			t.Parallel()
			ctx := openPage(t, serveTemplate(t, "app_logs", p), w, 900, schemeLight)
			settle(t, ctx)

			var m struct {
				DocScroll  float64 `json:"docScroll"`
				DocClient  float64 `json:"docClient"`
				PaneScroll float64 `json:"paneScroll"`
				PaneClient float64 `json:"paneClient"`
			}
			evalJS(t, ctx, `(function () {
				var d = document.documentElement, t = document.getElementById("logterm");
				return {docScroll: d.scrollWidth, docClient: d.clientWidth,
				        paneScroll: t.scrollWidth, paneClient: t.clientWidth};
			})()`, &m)

			if m.DocScroll > m.DocClient+1 {
				t.Errorf("the PAGE scrolls sideways at %dpx (scrollWidth %.0f > clientWidth %.0f) — the pane should have absorbed it",
					w, m.DocScroll, m.DocClient)
			}
			if m.PaneScroll <= m.PaneClient+1 {
				t.Errorf("the pane does not scroll sideways at %dpx (scrollWidth %.0f <= clientWidth %.0f) — the long line wrapped instead",
					w, m.PaneScroll, m.PaneClient)
			}

			// And the thing that scroll is FOR: no line wraps. This is the
			// asked-for behaviour ("currently in a HTML table with
			// wrapping"), and it needs its own measurement — a pane can
			// scroll sideways and still wrap, because width:max-content
			// keeps the box wide either way.
			var tallest struct {
				H    float64 `json:"h"`
				Line float64 `json:"line"`
			}
			evalJS(t, ctx, `(function () {
				var lines = Array.from(document.querySelectorAll("#logterm .tl"));
				return {
					h: Math.max.apply(null, lines.map(function (e) { return e.getBoundingClientRect().height; })),
					line: parseFloat(getComputedStyle(lines[0]).lineHeight)
				};
			})()`, &tallest)
			if tallest.H > tallest.Line+1 {
				t.Errorf("at %dpx the tallest line is %.1fpx against a %.1fpx line-height — a message wrapped onto a second row",
					w, tallest.H, tallest.Line)
			}
		})
	}
}

// TestLogsPaneOpensAtItsFoot: a terminal shows you the newest line, and the
// records are oldest-first. The inline script is an enhancement, so this
// asserts what a reader sees when it runs — the case the CI box actually
// exercises.
func TestLogsPaneOpensAtItsFoot(t *testing.T) {
	t.Parallel()
	url := serveTemplate(t, "app_logs", logsPageWith(80)) // far past the 70vh cap
	ctx := openPage(t, url, 1280, 900, schemeLight)
	settle(t, ctx)

	var m struct {
		Top    float64 `json:"top"`
		Client float64 `json:"client"`
		Scroll float64 `json:"scroll"`
	}
	evalJS(t, ctx, `(function () {
		var t = document.getElementById("logterm");
		return {top: t.scrollTop, client: t.clientHeight, scroll: t.scrollHeight};
	})()`, &m)

	if m.Scroll <= m.Client {
		t.Fatalf("80 lines did not overflow the pane (scrollHeight %.0f <= clientHeight %.0f) — the 70vh cap is not doing anything", m.Scroll, m.Client)
	}
	if m.Top+m.Client < m.Scroll-2 {
		t.Fatalf("pane opened at scrollTop %.0f, not at its foot (%.0f) — the newest line is off-screen", m.Top, m.Scroll-m.Client)
	}
}

// TestLogsPaneContrast measures the pane's ink against the ground it really
// sits on — --accent-soft is translucent, so the ratio depends on the page
// background under it, which is the whole reason this needs a compositor.
// Both schemes: the console's dark palette lives entirely inside a
// prefers-color-scheme block and nothing else in this repo ever renders it.
func TestLogsPaneContrast(t *testing.T) {
	t.Parallel()
	for _, scheme := range []browserScheme{schemeLight, schemeDark} {
		scheme := scheme
		t.Run(string(scheme), func(t *testing.T) {
			t.Parallel()
			ctx := openPage(t, serveTemplate(t, "app_logs", logsPageWith(9)), 1280, 900, scheme)
			settle(t, ctx)

			// WCAG AA for body text. The pane is small text throughout, so
			// there is no large-text exemption to fall back on.
			for _, c := range []struct {
				sel, what string
			}{
				{"#logterm .tl-m", "the message"},
				{"#logterm .tl-t", "the timestamp"},
				{"#logterm .tl-s", "the stream tag"},
				{"#logterm .tl-error .tl-m", "an error message"},
			} {
				if got := contrastOf(t, ctx, c.sel); got < 4.5 {
					t.Errorf("%s scheme: %s (%s) has contrast %.2f:1 against its ground, want >= 4.5:1",
						scheme, c.what, c.sel, got)
				}
			}
		})
	}
}
