package analytics

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestBotName(t *testing.T) {
	for ua, want := range map[string]string{
		"":    BotNoUserAgent,
		"   ": BotNoUserAgent,
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)":      "Googlebot",
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2)":    "GPTBot",
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0)": "ClaudeBot",
		"Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)":            "Ahrefs",
		"curl/8.4.0":             "curl",
		"python-requests/2.31.0": "Python requests",
		"SomethingBot/1.0":       BotOther,
	} {
		if got := BotName(ua); got != want {
			t.Errorf("BotName(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestBrowserAndDevice(t *testing.T) {
	for _, tc := range []struct{ ua, browser, device string }{
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15", "Safari", "Desktop"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1", "Safari", "Mobile"},
		{"Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/120.0 Mobile/15E148 Safari/604.1", "Chrome", "Tablet"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36 Edg/120.0", "Edge", "Desktop"},
		{"Mozilla/5.0 (Linux; Android 14; SM-S918B) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/23.0 Chrome/115.0 Mobile Safari/537.36", "Samsung Internet", "Mobile"},
		{"Mozilla/5.0 (X11; Linux x86_64; rv:121.0) Gecko/20100101 Firefox/121.0", "Firefox", "Desktop"},
		{"Mozilla/5.0 (Linux; Android 14; Pixel Tablet) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36", "Chrome", "Tablet"},
		{"Lynx/2.9.0", "Other", "Desktop"},
	} {
		if got := BrowserFamily(tc.ua); got != tc.browser {
			t.Errorf("BrowserFamily(%q) = %q, want %q", tc.ua, got, tc.browser)
		}
		if got := DeviceClass(tc.ua); got != tc.device {
			t.Errorf("DeviceClass(%q) = %q, want %q", tc.ua, got, tc.device)
		}
	}
}

const safariUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15"

func pageObs(path string, when time.Time, ip string) Obs {
	return Obs{Acct: release.OpsAccount, App: "site", Host: "site.example.com", Method: "GET", Status: 200,
		ContentType: "text/html", Path: path, UA: safariUA, ClientIP: ip, When: when, Bytes: 100}
}

// A browser that reads pages faster than a person: its first paceLimit-1
// views are page views, the rest of the minute and everything until
// paceHold after its last view are an unnamed crawler's. Another visitor at
// the same time is untouched.
func TestPaceCountsAFastReaderAsACrawler(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	m := NewMeter(t.TempDir(), "box1", func() time.Time { return t0 })
	for i := 0; i < 40; i++ {
		m.Observe(pageObs(fmt.Sprintf("/posts/%d.html", i), t0.Add(time.Duration(i)*time.Second), "203.0.113.1"))
	}
	m.Observe(pageObs("/", t0.Add(30*time.Second), "203.0.113.2"))     // a person, same minute
	m.Observe(pageObs("/late", t0.Add(20*time.Minute), "203.0.113.1")) // inside the hold
	m.Observe(pageObs("/back", t0.Add(80*time.Minute), "203.0.113.1")) // after the hold
	d := drainOne(t, m)
	var pv, bots int64
	for _, h := range d.Hours {
		pv += h.PV
		bots += h.Bots
	}
	if pv != paceLimit-1+1+1 || bots != 40-(paceLimit-1)+1 {
		t.Fatalf("page views %d bots %d, want %d and %d", pv, bots, paceLimit-1+2, 40-(paceLimit-1)+1)
	}
	if d.BotNames[BotByPace] != bots {
		t.Errorf("bot names = %v", d.BotNames)
	}
	if d.Pages.counts["/posts/30.html"] != 0 || d.Pages.counts["/back"] != 1 || d.Pages.counts["/late"] != 0 {
		t.Errorf("pages = %v", d.Pages.counts)
	}
	if d.Browsers["Safari"] != pv || d.Devices["Desktop"] != pv {
		t.Errorf("browsers %v devices %v, want only the page views", d.Browsers, d.Devices)
	}
}

// A steady reader (one page every 4 s, 15 a minute) is never a crawler.
func TestPaceLeavesASteadyReaderAlone(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	m := NewMeter(t.TempDir(), "box1", func() time.Time { return t0 })
	for i := 0; i < 60; i++ {
		m.Observe(pageObs("/p", t0.Add(time.Duration(i)*4*time.Second), "203.0.113.1"))
	}
	d := drainOne(t, m)
	var bots int64
	for _, h := range d.Hours {
		bots += h.Bots
	}
	if bots != 0 {
		t.Fatalf("a reader at 15 pages a minute counted %d bot views", bots)
	}
}

// The pace map is bounded: past paceMaxVisitors, idle visitors are dropped,
// and a new visitor goes unchecked rather than growing the map.
func TestPaceMapIsBounded(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	m := &Meter{}
	for i := 0; i < paceMaxVisitors; i++ {
		m.tooFast(AppKey{App: "a"}, uint64(i), t0)
	}
	if m.tooFast(AppKey{App: "a"}, 1<<40, t0); len(m.paces) != paceMaxVisitors {
		t.Fatalf("map grew to %d", len(m.paces))
	}
	m.tooFast(AppKey{App: "a"}, 1<<41, t0.Add(paceHold+time.Minute))
	if len(m.paces) != 1 {
		t.Fatalf("idle visitors not dropped: %d left", len(m.paces))
	}
}

// The new counts reach the day file and the window read, summed across
// boxes, and a day file from before them still reads.
func TestAgentCountsRoundTrip(t *testing.T) {
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	t0 := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	for _, box := range []string{"box1", "box2"} {
		m := NewMeter(t.TempDir(), box, func() time.Time { return t0 })
		m.Observe(pageObs("/", t0, "203.0.113.1"))
		bot := pageObs("/", t0, "203.0.113.9")
		bot.UA = "Mozilla/5.0 (compatible; GPTBot/1.2)"
		m.Observe(bot)
		for k, ds := range m.Drain() {
			for _, d := range ds {
				if err := UpsertDay(context.Background(), store, k.Acct, k.App, d); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	sum, err := ReadRange(context.Background(), store, release.OpsAccount, "site", t0, t0)
	if err != nil {
		t.Fatal(err)
	}
	if sum.BotNames["GPTBot"] != 2 || sum.Browsers["Safari"] != 2 || sum.Devices["Desktop"] != 2 {
		t.Fatalf("bot names %v browsers %v devices %v", sum.BotNames, sum.Browsers, sum.Devices)
	}
}

func drainOne(t *testing.T, m *Meter) Delta {
	t.Helper()
	for _, ds := range m.Drain() {
		if len(ds) != 1 {
			t.Fatalf("%d deltas, want 1", len(ds))
		}
		return ds[0]
	}
	t.Fatal("nothing drained")
	return Delta{}
}

// Every bot BotName names is a bot to IsPageview, so it is counted under its
// name and never as a page view.
func TestNamedBotsAreBots(t *testing.T) {
	for _, b := range botNames {
		ua := "Mozilla/5.0 (compatible; " + b.marker + "/1.0)"
		if !IsBot(ua) {
			t.Errorf("%s names %q but IsBot says person", b.marker, b.name)
		}
	}
	t0 := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	m := NewMeter(t.TempDir(), "box1", func() time.Time { return t0 })
	o := pageObs("/", t0, "203.0.113.1")
	o.UA = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot"
	m.Observe(o)
	d := drainOne(t, m)
	if d.BotNames["ChatGPT"] != 1 || d.Hours["09"].PV != 0 {
		t.Fatalf("ChatGPT-User: bot names %v, page views %d", d.BotNames, d.Hours["09"].PV)
	}
}

// A view stamped earlier than the latest one does not shorten the hold.
func TestPaceHoldRunsFromTheLatestView(t *testing.T) {
	noon := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	m := &Meter{}
	k := AppKey{App: "a"}
	for i := 0; i < paceLimit; i++ {
		m.tooFast(k, 1, noon)
	}
	m.tooFast(k, 1, noon.Add(-time.Hour)) // out of order
	if !m.tooFast(k, 1, noon.Add(time.Second)) {
		t.Fatal("an out-of-order view released a flagged crawler")
	}
	if m.tooFast(k, 1, noon.Add(paceHold+2*time.Second)) {
		t.Fatal("still flagged past the hold after the latest view")
	}
}
