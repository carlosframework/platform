//go:build browser

package console

// The console's browser harness.
//
// Almost everything this console does is server-rendered HTML, and an
// HTTP-level Go test is the right tool for almost all of it — that is what
// the rest of this package's tests are. A handful of claims, though, are
// only true once a layout engine has run: that a monospaced pane's columns
// line up, that a page does not scroll sideways, that muted ink stays
// legible on its ground in BOTH colour schemes. Those cannot be asserted
// against a string of HTML at all, and until this file existed they were
// carried by somebody promising to look — which the memory of this repo
// records as "STILL UNSEEN IN A BROWSER" on branch after branch.
//
// This is deliberately NOT titogo's suite. That repo drives a real JS layer
// and pays for it with a browser reaper, a shard planner and 41 test files.
// Here the browser is a measuring instrument for a few layout invariants,
// so the harness is one file and the bar for adding a test is that a Go
// test genuinely cannot make the assertion.
//
// Skips when no browser is present, and under -short. In CI that silence
// would be indistinguishable from success, so CARLOS_TEST_BROWSER_REQUIRED=1
// turns the skip into a failure — the workflow sets it.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// browserTimeout bounds one page's whole session. A console page fetches
// nothing from anywhere (inline CSS, in-code SVG icons), so a slow load
// means something is wrong rather than something is downloading.
const browserTimeout = 30 * time.Second

// testBrowserPath finds a CDP browser beyond chromedp's own search, the
// same widening titogo's suite needed: CARLOS_TEST_BROWSER wins outright;
// a system Chrome/Chromium means "let chromedp find it" (empty string);
// otherwise Playwright's cached builds fill in, headless shell first
// because it exists to be exactly this. Empty string with no system
// browser is the no-browser case, which callers turn into a skip.
func testBrowserPath() (path string, found bool) {
	if p := os.Getenv("CARLOS_TEST_BROWSER"); p != "" {
		return p, true
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "headless-shell"} {
		if _, err := exec.LookPath(name); err == nil {
			return "", true // chromedp finds these itself
		}
	}
	home, _ := os.UserHomeDir()
	var candidates []string
	for _, pattern := range []string{
		filepath.Join(home, ".cache/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-linux*/chrome-headless-shell"),
		filepath.Join(home, ".cache/ms-playwright/chromium-*/chrome-linux/chrome"),
		filepath.Join(home, "Library/Caches/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-mac-*/chrome-headless-shell"),
		filepath.Join(home, "Library/Caches/ms-playwright/chromium-*/chrome-mac-*/Chromium.app/Contents/MacOS/Chromium"),
	} {
		if m, _ := filepath.Glob(pattern); len(m) > 0 {
			sort.Strings(m)
			candidates = append(candidates, m[len(m)-1]) // newest build wins
		}
	}
	for _, p := range append(candidates, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome") {
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

// browserSlots bounds how many headless browsers exist at once. A Chrome is
// more than one core's worth of work, and this package's other tests are
// already using the box.
var browserSlots = make(chan struct{}, browserBound())

func browserBound() int {
	n := runtime.GOMAXPROCS(0) / 2
	if n < 2 {
		n = 2
	}
	return n
}

// browserScheme is the colour scheme a page is measured under. The console
// declares its dark palette entirely in a prefers-color-scheme block, so
// "dark" here is the only way anything ever exercises half this stylesheet.
type browserScheme string

const (
	schemeLight browserScheme = "light"
	schemeDark  browserScheme = "dark"
)

// serveTemplate renders one template with p and serves it, returning the
// URL. The whole page is self-contained — inline CSS, in-code SVG — so a
// one-route server is a faithful copy of what the console serves.
func serveTemplate(t *testing.T, name string, p page) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := templates.ExecuteTemplate(w, name, p); err != nil {
			t.Errorf("render %s: %v", name, err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// openPage loads url in a headless browser at the given viewport and colour
// scheme, and returns a context to run further chromedp actions on. Call
// t.Parallel() BEFORE this: the slot must be acquired in the parallel phase,
// or the serial phase holds every browser at once.
func openPage(t *testing.T, url string, w, h int64, scheme browserScheme) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser test: -short")
	}
	path, found := testBrowserPath()
	if !found {
		if os.Getenv("CARLOS_TEST_BROWSER_REQUIRED") != "" {
			t.Fatal("no browser found and CARLOS_TEST_BROWSER_REQUIRED is set — " +
				"a silently skipped browser job is indistinguishable from a passing one")
		}
		t.Skip("browser test: no Chrome/Chromium found (set CARLOS_TEST_BROWSER)")
	}

	browserSlots <- struct{}{}
	t.Cleanup(func() { <-browserSlots })

	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.NoSandbox, chromedp.WindowSize(int(w), int(h)))
	if path != "" {
		opts = append(opts, chromedp.ExecPath(path))
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	t.Cleanup(cancelAlloc)
	ctx, cancelCtx := chromedp.NewContext(allocCtx)
	t.Cleanup(cancelCtx)
	ctx, cancelTimeout := context.WithTimeout(ctx, browserTimeout)
	t.Cleanup(cancelTimeout)

	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(w, h, 1, false),
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{
			{Name: "prefers-color-scheme", Value: string(scheme)},
		}),
		chromedp.Navigate(url),
		chromedp.WaitReady("body"),
	); err != nil {
		t.Fatalf("open %s (%s, %dx%d): %v", url, scheme, w, h, err)
	}
	return ctx
}

// evalJS runs expr in the page and decodes the result into out.
func evalJS(t *testing.T, ctx context.Context, expr string, out any) {
	t.Helper()
	if err := chromedp.Run(ctx, chromedp.Evaluate(expr, out)); err != nil {
		t.Fatalf("evaluate %s: %v", expr, err)
	}
}

// settle waits two animation frames, so a measurement is taken after layout
// and after any at-load script (the Logs pane's scroll-to-foot) has run.
// Two frames rather than a sleep: it is the browser saying it is done, not
// us guessing how long that takes on a loaded CI box.
func settle(t *testing.T, ctx context.Context) {
	t.Helper()
	err := chromedp.Run(ctx, chromedp.Evaluate(
		`new Promise(function (r) { requestAnimationFrame(function () { requestAnimationFrame(r); }); })`,
		nil,
		func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams { return p.WithAwaitPromise(true) },
	))
	if err != nil {
		t.Fatalf("settle: %v", err)
	}
}

// contrastJS is a function expression returning the WCAG contrast ratio
// between an element's own ink and the ground it actually sits on.
//
// It has to composite: --accent-soft is a TRANSLUCENT fill (rgba over the
// page's --bg), so reading one background-color and comparing is a
// confidently wrong answer. This walks up from the element, laying each
// translucent layer over the next opaque one, exactly as the compositor
// does, and only then measures.
const contrastJS = `(function (sel) {
  function parse(c) {
    var m = c.match(/rgba?\(([^)]+)\)/);
    if (!m) return null;
    var p = m[1].split(",").map(function (v) { return parseFloat(v); });
    return {r: p[0], g: p[1], b: p[2], a: p.length > 3 ? p[3] : 1};
  }
  function over(fg, bg) {
    return {r: fg.a * fg.r + (1 - fg.a) * bg.r,
            g: fg.a * fg.g + (1 - fg.a) * bg.g,
            b: fg.a * fg.b + (1 - fg.a) * bg.b, a: 1};
  }
  function lum(c) {
    var v = [c.r, c.g, c.b].map(function (x) {
      x /= 255;
      return x <= 0.03928 ? x / 12.92 : Math.pow((x + 0.055) / 1.055, 2.4);
    });
    return 0.2126 * v[0] + 0.7152 * v[1] + 0.0722 * v[2];
  }
  var el = document.querySelector(sel);
  if (!el) return -1;
  var ink = parse(getComputedStyle(el).color);
  // Every layer from the element up to <html>, nearest first.
  var layers = [], n = el;
  while (n) { layers.push(parse(getComputedStyle(n).backgroundColor)); n = n.parentElement; }
  layers.push({r: 255, g: 255, b: 255, a: 1}); // the canvas under everything
  // Composite from the bottom up: find the deepest opaque layer, then lay
  // each translucent one above it back over the result.
  var base = null, start = layers.length - 1;
  for (var i = layers.length - 1; i >= 0; i--) {
    if (layers[i] && layers[i].a === 1) { base = layers[i]; start = i; break; }
  }
  for (var j = start - 1; j >= 0; j--) {
    if (layers[j] && layers[j].a > 0) base = over(layers[j], base);
  }
  if (ink.a < 1) ink = over(ink, base);
  var l1 = lum(ink), l2 = lum(base);
  var hi = Math.max(l1, l2), lo = Math.min(l1, l2);
  return (hi + 0.05) / (lo + 0.05);
})`

// contrastOf measures sel's contrast ratio against its composited ground.
func contrastOf(t *testing.T, ctx context.Context, sel string) float64 {
	t.Helper()
	var ratio float64
	evalJS(t, ctx, fmt.Sprintf("%s(%q)", contrastJS, sel), &ratio)
	if ratio < 0 {
		t.Fatalf("contrast: no element matched %q", sel)
	}
	return ratio
}
