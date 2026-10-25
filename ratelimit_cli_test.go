package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ratelimit"
)

// rlConsole is a fake console for the ratelimit client: the instance list,
// the instance GET, the per-host rate-limit GET and the instance PATCH, each
// driven by the test, with every request recorded so a test can prove a
// door was not knocked on.
type rlConsole struct {
	ts            *httptest.Server
	seen          []string
	list          string                          // body for GET .../instances
	record        string                          // body for GET .../instances/<host>
	current       string                          // body for GET .../rate-limit
	currentStatus int                             // status for GET .../rate-limit; 0 is 200
	patch         func(host string) (int, string) // status and body for PATCH .../instances/<host>
	bodies        map[string]string               // PATCH body by host
}

func newRLConsole(t *testing.T) *rlConsole {
	t.Helper()
	fc := &rlConsole{bodies: map[string]string{}, current: `{"host":"h","settings":{}}`, record: `{"host":"h"}`}
	fc.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fc.seen = append(fc.seen, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPatch:
			host := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			b, _ := io.ReadAll(r.Body)
			fc.bodies[host] = string(b)
			status, body := 200, `{"host":"`+host+`"}`
			if fc.patch != nil {
				status, body = fc.patch(host)
			}
			w.WriteHeader(status)
			w.Write([]byte(body))
		case strings.HasSuffix(r.URL.Path, "/rate-limit"):
			if fc.currentStatus != 0 {
				w.WriteHeader(fc.currentStatus)
			}
			w.Write([]byte(fc.current))
		case strings.Contains(r.URL.Path, "/instances/"):
			w.Write([]byte(fc.record))
		default:
			w.Write([]byte(fc.list))
		}
	}))
	t.Cleanup(fc.ts.Close)
	return fc
}

// patchedSettings is the rate_limit object of a recorded PATCH body.
func patchedSettings(t *testing.T, body string) ratelimit.Settings {
	t.Helper()
	var in struct {
		RateLimit *ratelimit.Settings `json:"rate_limit"`
	}
	if err := json.Unmarshal([]byte(body), &in); err != nil || in.RateLimit == nil {
		t.Fatalf("PATCH body %q: want a rate_limit object (%v)", body, err)
	}
	return *in.RateLimit
}

func mustPath(t *testing.T, v string) pathEdit {
	t.Helper()
	p, ok := parseRatelimitPath(v)
	if !ok {
		t.Fatalf("parseRatelimitPath(%q) refused", v)
	}
	return p
}

func ratelimitSet(fc *rlConsole, hosts []string, change func(ratelimit.Settings) ratelimit.Settings) (int, string) {
	var out bytes.Buffer
	failed := ratelimitApply(newTestSession(fc.ts.URL), apiAcct{Seg: "bah"}, "app", hosts, change, &out)
	return failed, out.String()
}

func TestRatelimitSetOverlaysFlags(t *testing.T) {
	fc := newRLConsole(t)
	fc.record = `{"host":"a.example.com","rate_limit":{"rate":500}}`
	burst := 2000
	failed, out := ratelimitSet(fc, []string{"a.example.com"}, func(cur ratelimit.Settings) ratelimit.Settings {
		return overlayRatelimit(cur, nil, nil, nil, &burst, nil, nil)
	})
	if failed != 0 {
		t.Fatalf("failed = %d: %s", failed, out)
	}
	got := fc.bodies["a.example.com"]
	if got != `{"rate_limit":{"rate":500,"burst":2000}}` {
		t.Errorf("PATCH body = %s, want the current rate kept and the burst added", got)
	}
	if !strings.Contains(out, ratelimitSetOK+" a.example.com") {
		t.Errorf("output = %q", out)
	}
}

func TestRatelimitPathFlagParse(t *testing.T) {
	p, ok := parseRatelimitPath("/api/:share=32,rate=1000")
	if !ok || p.Prefix != "/api/" || p.ClientShare != 32 || p.Rate != 1000 || p.Burst != 0 {
		t.Fatalf("parse = %+v, %v", p, ok)
	}
	for _, bad := range []string{"", "/api/", "/api/:", "api/:rate=1", "/api/:rate", "/api/:rate=x",
		"/api/:rate=-1", "/api/:speed=1", "/api/:rate=1,rate=2", "/api/:rate=1,"} {
		if _, ok := parseRatelimitPath(bad); ok {
			t.Errorf("parse accepted %q", bad)
		}
	}

	var cur ratelimit.Settings
	add := []pathEdit{mustPath(t, "/api/:share=8"), mustPath(t, "/api/:share=32,rate=1000")}
	cur = overlayRatelimit(cur, nil, nil, nil, nil, add, nil)
	if len(cur.Paths) != 1 || cur.Paths[0].ClientShare != 32 || cur.Paths[0].Rate != 1000 {
		t.Fatalf("the last -path for a prefix should win: %+v", cur.Paths)
	}
	// A later -path for the same prefix changes only the numbers it names.
	cur = overlayRatelimit(cur, nil, nil, nil, nil, []pathEdit{mustPath(t, "/api/:burst=50")}, nil)
	if r := cur.Paths[0].Rule; r.ClientShare != 32 || r.Rate != 1000 || r.Burst != 50 {
		t.Fatalf("named values should overlay the old rule: %+v", cur.Paths)
	}
	cur = overlayRatelimit(cur, nil, nil, nil, nil, nil, []string{"/nope/", "/api/"})
	if len(cur.Paths) != 0 {
		t.Fatalf("-remove-path left %+v", cur.Paths)
	}

	// Through the wire: the rule is in the PATCH body.
	fc := newRLConsole(t)
	failed, out := ratelimitSet(fc, []string{"a.example.com"}, func(c ratelimit.Settings) ratelimit.Settings {
		return overlayRatelimit(c, nil, nil, nil, nil, add[1:], nil)
	})
	if failed != 0 {
		t.Fatalf("failed = %d: %s", failed, out)
	}
	if got := patchedSettings(t, fc.bodies["a.example.com"]); len(got.Paths) != 1 || got.Paths[0].Prefix != "/api/" {
		t.Errorf("PATCHed %+v", got)
	}
}

// A malformed -path is refused before any request, and before the CLI so
// much as looks for a console, with exit status 2.
func TestRatelimitMalformedPathExits2(t *testing.T) {
	out, err := runCarlosCLI(t, "ratelimit", "set", "-app", "site", "-path", "/api/:rate=lots")
	if err == nil || !strings.Contains(out, ratelimitCopy(ratelimitBadPath, "value", "/api/:rate=lots")) {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if ee, ok := err.(interface{ ExitCode() int }); !ok || ee.ExitCode() != 2 {
		t.Fatalf("exit = %v, want 2", err)
	}
}

// set reads the settings it overlays from the instance's record, never
// through the rate-limit GET: that one sums every box's usage objects for
// its counts, and an unreadable one must not stop a settings change. A
// record with no rate_limit is the defaults.
func TestRatelimitSetSkipsTheCounts(t *testing.T) {
	fc := newRLConsole(t)
	fc.currentStatus = http.StatusBadGateway
	fc.current = `{"error":"could not read the instance's usage"}`
	fc.record = `{"host":"a.example.com","rate_limit":{"rate":500}}`
	burst := 2000
	change := func(cur ratelimit.Settings) ratelimit.Settings {
		return overlayRatelimit(cur, nil, nil, nil, &burst, nil, nil)
	}
	failed, out := ratelimitSet(fc, []string{"a.example.com"}, change)
	if failed != 0 {
		t.Fatalf("failed = %d with the counts unreadable: %s", failed, out)
	}
	if got := fc.bodies["a.example.com"]; got != `{"rate_limit":{"rate":500,"burst":2000}}` {
		t.Errorf("PATCH body = %s, want the record's rate kept and the burst added", got)
	}
	for _, s := range fc.seen {
		if strings.HasSuffix(s, "/rate-limit") {
			t.Errorf("set read the counts: %v", fc.seen)
		}
	}

	fc.record = `{"host":"b.example.com"}`
	if failed, out := ratelimitSet(fc, []string{"b.example.com"}, change); failed != 0 {
		t.Fatalf("failed = %d: %s", failed, out)
	}
	if got := fc.bodies["b.example.com"]; got != `{"rate_limit":{"burst":2000}}` {
		t.Errorf("PATCH body = %s, want only the burst on a record with no settings", got)
	}
}

func TestRatelimitClearSendsEmptyObject(t *testing.T) {
	fc := newRLConsole(t)
	failed, out := ratelimitSet(fc, []string{"a.example.com"}, nil)
	if failed != 0 {
		t.Fatalf("failed = %d: %s", failed, out)
	}
	if got := fc.bodies["a.example.com"]; got != `{"rate_limit":{}}` {
		t.Errorf("PATCH body = %s, want an empty rate_limit object", got)
	}
	if !strings.Contains(out, ratelimitClearOK+" a.example.com") {
		t.Errorf("output = %q", out)
	}
	for _, s := range fc.seen {
		if strings.HasPrefix(s, "GET") {
			t.Errorf("clear read first: %v", fc.seen)
		}
	}
}

func TestRatelimitFanOutReportsEach(t *testing.T) {
	fc := newRLConsole(t)
	fc.patch = func(host string) (int, string) {
		if host == "b.example.com" {
			return http.StatusConflict, `{"error":"the record moved under you"}`
		}
		return 200, `{"host":"` + host + `"}`
	}
	rate := 100
	failed, out := ratelimitSet(fc, []string{"a.example.com", "b.example.com", "c.example.com"},
		func(cur ratelimit.Settings) ratelimit.Settings {
			return overlayRatelimit(cur, nil, nil, &rate, nil, nil, nil)
		})
	if failed != 1 {
		t.Errorf("failed = %d, want 1", failed)
	}
	for _, want := range []string{
		ratelimitSetOK + " a.example.com\n",
		ratelimitSetBad + " b.example.com: the record moved under you\n",
		ratelimitSetOK + " c.example.com\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if n := len(fc.bodies); n != 3 {
		t.Errorf("%d PATCHes, want 3", n)
	}

	// And the lister: no -host is every instance, -host is that one alone.
	fc.list = `{"instances":[{"host":"a.example.com"},{"host":"b.example.com"}],"total":2}`
	sess := newTestSession(fc.ts.URL)
	if got, trunc := ratelimitHosts(sess, apiAcct{Seg: "bah"}, "app", ""); len(got) != 2 || trunc {
		t.Errorf("hosts = %v, truncated %v", got, trunc)
	}
	fc.seen = nil
	if got, trunc := ratelimitHosts(sess, apiAcct{Seg: "bah"}, "app", "x.example.com"); len(got) != 1 || trunc || len(fc.seen) != 0 {
		t.Errorf("hosts = %v, requests %v", got, fc.seen)
	}
}

const rlShowFull = `{"host":"a.example.com",
 "settings":{"busy_at":32,"client_share":40,"rate":5000,"paths":[{"prefix":"/api/","client_share":8}]},
 "defaults":{"busy_at":64,"client_share":16,"rate":300,"burst":1000},
 "ceiling":{"client_share":20,"rate":1000,"burst":2000},
 "effective":{"busy_at":32,"base":{"client_share":20,"rate":1000,"burst":1000},
   "paths":[{"prefix":"/api/","client_share":8,"rate":1000,"burst":1000}]},
 "counts":{"shed":12,"ceiling":3,"since":"2026-10-23T10:00:00Z"}}`

const rlShowPlain = `{"host":"b.example.com","settings":{},
 "defaults":{"busy_at":64,"client_share":16,"rate":300,"burst":1000},
 "ceiling":null,
 "effective":{"busy_at":64,"base":{"client_share":16,"rate":300,"burst":1000}},
 "counts":{"shed":0,"ceiling":0,"since":"2026-10-23T10:00:00Z"}}`

func TestRatelimitShowMarksDefaultsAndCeiling(t *testing.T) {
	fc := newRLConsole(t)
	fc.current = rlShowPlain
	var out bytes.Buffer
	if failed := ratelimitShow(newTestSession(fc.ts.URL), apiAcct{Seg: "bah"}, "app", []string{"b.example.com"}, &out); failed != 0 {
		t.Fatalf("failed = %d", failed)
	}
	want := "b.example.com\n" +
		"  busy at              64 requests in flight (default)\n" +
		"  per address, busy    16 requests in flight (default)\n" +
		"  backstop             300 a second, bursts of 1000 (default)\n" +
		"  last 24 hours        0 turned away while busy, 0 over the backstop\n"
	if out.String() != want {
		t.Errorf("plain show:\n%s\nwant:\n%s", out.String(), want)
	}
	if strings.Contains(out.String(), "plan caps") {
		t.Errorf("a null ceiling printed a cap: %s", out.String())
	}

	fc.current = rlShowFull
	out.Reset()
	ratelimitShow(newTestSession(fc.ts.URL), apiAcct{Seg: "bah"}, "app", []string{"a.example.com"}, &out)
	want = "a.example.com\n" +
		"  busy at              32 requests in flight\n" +
		"  per address, busy    20 requests in flight (the plan caps this; you set 40)\n" +
		"  backstop             1000 a second, bursts of 1000 (the plan caps this; you set 5000 a second, bursts of 1000)\n" +
		"  plan ceiling         share 20, 1000 a second, bursts of 2000\n" +
		"  /api/  8 in flight per address when busy, backstop 1000 a second, bursts of 1000\n" +
		"  last 24 hours        12 turned away while busy, 3 over the backstop\n"
	if out.String() != want {
		t.Errorf("capped show:\n%s\nwant:\n%s", out.String(), want)
	}
	if strings.Contains(out.String(), "counting what it would") {
		t.Errorf("the observe line must not be printed: %s", out.String())
	}
}

// TestRatelimitShowPrintsPlanCeiling: the ceiling line names only the
// numbers the plan actually sets, in the order share, rate, burst, and a
// null or all-zero ceiling prints no line at all.
func TestRatelimitShowPrintsPlanCeiling(t *testing.T) {
	fc := newRLConsole(t)
	show := func(ceiling string) string {
		fc.current = strings.Replace(rlShowPlain, `"ceiling":null`, `"ceiling":`+ceiling, 1)
		var out bytes.Buffer
		if failed := ratelimitShow(newTestSession(fc.ts.URL), apiAcct{Seg: "bah"}, "app", []string{"b.example.com"}, &out); failed != 0 {
			t.Fatalf("failed = %d", failed)
		}
		return out.String()
	}
	const line = "  plan ceiling         share 64, 5000 a second\n"
	got := show(`{"client_share":64,"rate":5000}`)
	if !strings.Contains(got, "backstop             300 a second, bursts of 1000 (default)\n"+line+"  last 24 hours") {
		t.Errorf("non-clamping ceiling:\n%s\nwant the line %q after the backstop line", got, line)
	}
	if got := show(`{"burst":2000}`); !strings.Contains(got, "  plan ceiling         bursts of 2000\n") {
		t.Errorf("burst only:\n%s", got)
	}
	for _, c := range []string{`null`, `{}`, `{"client_share":0,"rate":0,"burst":0}`} {
		if got := show(c); strings.Contains(got, "plan ceiling") {
			t.Errorf("ceiling %s printed a line:\n%s", c, got)
		}
	}
}

func TestRatelimitOldConsole(t *testing.T) {
	fc := newRLConsole(t)
	fc.patch = func(string) (int, string) {
		return http.StatusBadRequest, `{"error":"nothing to update — send addrs, probe, steering, environment, gate, or a combination"}`
	}
	_, err := newTestSession(fc.ts.URL).instanceSetRateLimit(t.Context(), apiAcct{Seg: "bah"}, "app", "h", ratelimit.Settings{})
	if err == nil || err.Error() != ratelimitConsoleOld {
		t.Fatalf("err = %v, want exactly %q", err, ratelimitConsoleOld)
	}
}

func TestRatelimitUsageNamesTheVerbs(t *testing.T) {
	out, err := runCarlosCLI(t, "ratelimit")
	if err == nil {
		t.Fatalf("bare `ratelimit` exited 0: %s", out)
	}
	for _, w := range []string{"show", "set", "clear"} {
		if !strings.Contains(out, w) {
			t.Fatalf("usage should name %s: %s", w, out)
		}
	}
}

// The docs carry the usage text word for word.
func TestRatelimitDocsCarryTheUsage(t *testing.T) {
	raw, err := os.ReadFile("docs/site/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "### carlos ratelimit\n\n```text\n"+ratelimitUsage+"```\n") {
		t.Error("docs/site/cli.md does not carry the ratelimit usage text verbatim")
	}
}

// The console cut the list at its cap: the fan-out is partial, so it says
// so (the note `carlos instances list` gives) and counts as a failure.
func TestRatelimitTruncatedListIsNotSuccess(t *testing.T) {
	fc := newRLConsole(t)
	fc.list = `{"instances":[{"host":"a.example.com"},{"host":"b.example.com"}],"truncated":true,"total":2}`
	hosts, truncated := ratelimitHosts(newTestSession(fc.ts.URL), apiAcct{Seg: "bah"}, "app", "")
	if len(hosts) != 2 || !truncated {
		t.Fatalf("hosts = %v, truncated = %v", hosts, truncated)
	}
	var out bytes.Buffer
	if failed := ratelimitTruncatedNote(&out, truncated); failed != 1 || !strings.Contains(out.String(), instancesTruncatedNote) {
		t.Errorf("failed = %d, output = %q", failed, out.String())
	}
	out.Reset()
	if failed := ratelimitTruncatedNote(&out, false); failed != 0 || out.Len() != 0 {
		t.Errorf("a complete list: failed = %d, output = %q", failed, out.String())
	}
}

// A zero named in -path is a reset: the field goes back to inheriting the
// base rule. It is not the same as leaving the field out.
func TestRatelimitPathZeroResetsAField(t *testing.T) {
	fc := newRLConsole(t)
	fc.record = `{"host":"a.example.com","rate_limit":{"paths":[{"prefix":"/api/","client_share":32,"rate":1000}]}}`
	edit := mustPath(t, "/api/:rate=0")
	failed, out := ratelimitSet(fc, []string{"a.example.com"}, func(cur ratelimit.Settings) ratelimit.Settings {
		return overlayRatelimit(cur, nil, nil, nil, nil, []pathEdit{edit}, nil)
	})
	if failed != 0 {
		t.Fatalf("failed = %d: %s", failed, out)
	}
	got := patchedSettings(t, fc.bodies["a.example.com"])
	if len(got.Paths) != 1 || got.Paths[0].Rate != 0 || got.Paths[0].ClientShare != 32 {
		t.Errorf("PATCHed %+v, want rate 0 and share 32", got.Paths)
	}
}

// -h prints the approved usage and only that, not the flag package's
// generated list of flag descriptions.
func TestRatelimitHelpPrintsTheApprovedUsage(t *testing.T) {
	for _, verb := range []string{"set", "show", "clear"} {
		out, _ := runCarlosCLI(t, "ratelimit", verb, "-h")
		if out != ratelimitUsage {
			t.Errorf("ratelimit %s -h printed:\n%s", verb, out)
		}
	}
}
