package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
)

// gatedEdge stands in for the edge in front of a gated static route: the
// real internal/gate decides, and only an admitted request reaches the
// handler that stamps the version (discussion #164).
func gatedEdge(t *testing.T, host, hash, ver string) *httptest.Server {
	t.Helper()
	g := gate.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.Admit(w, r, host, hash) {
			return
		}
		w.Header().Set("X-Carlos-Version", ver)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func passFor(host, hash string) string {
	return (&http.Cookie{Name: gate.CookieName, Value: gate.Mint(host, hash, time.Now().Add(time.Minute))}).String()
}

// TestWatchVersionThroughGateWithPass: with the console's pass on every
// poll, the gate lets the watch through and the deploy goes live, where it
// used to time out on the login page.
func TestWatchVersionThroughGateWithPass(t *testing.T) {
	const host, hash = "report.bab.test", "$2a$10$stand-in-hash"
	srv := gatedEdge(t, host, hash, "v2")
	var out bytes.Buffer
	err := watchVersion(&out, []watchTarget{{Host: host, Origin: srv.URL, Cookie: passFor(host, hash), Gated: true}},
		"v2", 2*time.Second, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("a watch holding a valid pass must go live: %v", err)
	}
	if !strings.Contains(out.String(), host) {
		t.Fatalf("live line missing: %q", out.String())
	}
}

// TestWatchVersionGatedDiagnostics: a gate's 401 is never reported as a wake
// or route failure. Holding a pass it refuses, the report says the pass was
// refused; holding none, it says a gate may be set and how to check.
func TestWatchVersionGatedDiagnostics(t *testing.T) {
	const host, hash = "report.bab.test", "$2a$10$stand-in-hash"
	srv := gatedEdge(t, host, hash, "v2")
	for _, c := range []struct {
		name   string
		target watchTarget
		want   string
	}{
		{"refused pass", watchTarget{Host: host, Origin: srv.URL, Cookie: passFor(host, "$2a$10$old-password"), Gated: true},
			"the password gate refused the watch's pass (HTTP 401)"},
		{"no pass", watchTarget{Host: host, Origin: srv.URL},
			"HTTP 401 with no version header. a password gate may be set on this host"},
	} {
		err := watchVersion(&bytes.Buffer{}, []watchTarget{c.target}, "v2", 50*time.Millisecond, 10*time.Millisecond, nil)
		if err == nil {
			t.Fatalf("%s: must time out", c.name)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: report = %v, want it to contain %q", c.name, err, c.want)
		}
		if strings.Contains(err.Error(), "failing to wake") {
			t.Errorf("%s: a gate's 401 blamed on a wake: %v", c.name, err)
		}
	}
}

// TestWatchVersionAppOwn401IsNotTheGate: an app's own 401 carries the
// version header (the edge stamps it before proxying), so it is judged by
// the ordinary rules and never mistaken for the gate.
func TestWatchVersionAppOwn401IsNotTheGate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Carlos-Version", "v2")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	err := watchVersion(&bytes.Buffer{}, []watchTarget{{Host: "x.test", Origin: srv.URL}}, "v2",
		50*time.Millisecond, 10*time.Millisecond, nil)
	if err == nil || !strings.Contains(err.Error(), "serving v2 but HTTP 401") {
		t.Fatalf("an app's own 401 must read as the app failing: %v", err)
	}
}

// TestPassGatedTargets: open hosts pass through untouched and never cost a
// console call; a gated host gets its pass; a host the console REFUSES a
// pass for leaves the watch with a line naming the host and why; a host
// whose gate was cleared meanwhile is watched as open; and a console that
// merely FAILED keeps the host in the watch, pass-less, so a blip can never
// turn into a green deploy nobody checked.
func TestPassGatedTargets(t *testing.T) {
	targets := []watchTarget{{Host: "open.test"}, {Host: "gated.test"}, {Host: "nopass.test"},
		{Host: "cleared.test"}, {Host: "busy.test"}}
	gated := map[string]gateDoor{"gated.test": doorPassword, "nopass.test": doorPassword, "cleared.test": doorPassword, "busy.test": doorPassword}
	var asked []string
	pass := func(_ context.Context, host string) (string, error) {
		asked = append(asked, host)
		switch host {
		case "nopass.test":
			return "", &gatePassRefused{errors.New("404 page not found")}
		case "cleared.test":
			return "", errGateOpen
		case "busy.test":
			return "", errors.New("too many instance requests")
		}
		return "carlos_gate=v1.1.x", nil
	}
	var out bytes.Buffer
	got := passGatedTargets(&out, targets, gated, "v2", "edge", pass)
	var hosts []string
	for _, g := range got {
		hosts = append(hosts, g.Host)
	}
	if strings.Join(hosts, ",") != "open.test,gated.test,cleared.test,busy.test" {
		t.Fatalf("watched %v, want every host but nopass.test", hosts)
	}
	if got[0].Cookie != "" || got[0].Gated {
		t.Errorf("open host picked up a pass: %+v", got[0])
	}
	if got[1].Cookie != "carlos_gate=v1.1.x" || !got[1].Gated {
		t.Errorf("gated host = %+v, want its pass", got[1])
	}
	for _, g := range got[2:] {
		if g.Cookie != "" || g.Gated {
			t.Errorf("%s = %+v, want it watched with no pass", g.Host, g)
		}
	}
	if strings.Join(asked, ",") != "gated.test,nopass.test,cleared.test,busy.test" {
		t.Errorf("asked the console for %v, want only the gated hosts", asked)
	}
	for _, want := range []string{
		"gated.test has a password gate. the watch checks the version",
		"nopass.test has a password gate and the console could not give the watch a pass: 404 page not found",
		"v2 is on edge. its version can't be checked from outside, so this host is not watched",
		"busy.test has a password gate and the console could not give the watch a pass: too many instance requests\n  watching it anyway",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

// TestInstanceGatePassClassifiesAnswers: the console's answers map onto the
// three outcomes passGatedTargets acts on, and a 200 comes back as a Cookie
// header value ready to send.
func TestInstanceGatePassClassifiesAnswers(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		check  func(cookie string, err error) bool
	}{
		{http.StatusOK, `{"name":"carlos_gate","value":"v1.9.abc","expires":"2026-09-26T21:00:00Z"}`,
			func(c string, err error) bool { return err == nil && c == "carlos_gate=v1.9.abc" }},
		{http.StatusConflict, `{"error":"no password gate is set on h.test"}`,
			func(_ string, err error) bool { return errors.Is(err, errGateOpen) }},
		{http.StatusNotFound, "404 page not found\n",
			func(_ string, err error) bool { var r *gatePassRefused; return errors.As(err, &r) }},
		{http.StatusForbidden, `{"error":"this credential holds role \"operate\""}`,
			func(_ string, err error) bool { var r *gatePassRefused; return errors.As(err, &r) }},
		{http.StatusTooManyRequests, `{"error":"too many instance requests"}`,
			func(_ string, err error) bool {
				var r *gatePassRefused
				return err != nil && !errors.As(err, &r) && !errors.Is(err, errGateOpen)
			}},
		{http.StatusOK, `{}`,
			func(_ string, err error) bool { return err != nil }},
	} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/instances/h.test/gate-pass") {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			w.WriteHeader(c.status)
			w.Write([]byte(c.body))
		}))
		sess := &apiSession{c: newConsoleClient(ts.URL, "tok"), console: ts.URL}
		cookie, err := sess.instanceGatePass(context.Background(), apiAcct{Seg: "bab"}, "report", "h.test")
		ts.Close()
		if !c.check(cookie, err) {
			t.Errorf("status %d: got (%q, %v)", c.status, cookie, err)
		}
	}
}

// TestGatePassesLazy: the rollout watch's passes are fetched only for gated
// hosts, once each; a pass, a refusal and a cleared gate are final, while a
// failure is asked again no sooner than gatePassRetry.
func TestGatePassesLazy(t *testing.T) {
	gated := map[string]gateDoor{"gated.test": doorPassword, "refused.test": doorPassword, "cleared.test": doorPassword, "busy.test": doorPassword}
	asked := map[string]int{}
	g := newGatePasses(gated, func(_ context.Context, host string) (string, error) {
		asked[host]++
		switch host {
		case "refused.test":
			return "", &gatePassRefused{errors.New("deploy credential ci can't get a gate pass")}
		case "cleared.test":
			return "", errGateOpen
		case "busy.test":
			return "", errors.New("too many instance requests")
		}
		return "carlos_gate=v1.1.x", nil
	})
	clock := time.Now()
	g.now = func() time.Time { return clock }

	for i := 0; i < 3; i++ {
		if got := g.apply(watchTarget{Host: "open.test"}); got.Gated || got.Cookie != "" || got.PassErr != "" {
			t.Fatalf("open host = %+v", got)
		}
		if got := g.apply(watchTarget{Host: "gated.test"}); !got.Gated || got.Cookie != "carlos_gate=v1.1.x" {
			t.Fatalf("gated host = %+v, want its pass", got)
		}
		if got := g.apply(watchTarget{Host: "refused.test"}); !got.Gated || got.Cookie != "" || !strings.Contains(got.PassErr, "can't get a gate pass") {
			t.Fatalf("refused host = %+v, want the refusal as its reason", got)
		}
		if got := g.apply(watchTarget{Host: "cleared.test"}); got.Gated || got.PassErr != "" {
			t.Fatalf("cleared host = %+v, want it treated as open", got)
		}
		g.apply(watchTarget{Host: "busy.test"})
	}
	for _, h := range []string{"gated.test", "refused.test", "cleared.test", "busy.test"} {
		if asked[h] != 1 {
			t.Errorf("%s asked %d times inside the retry window, want 1", h, asked[h])
		}
	}
	if asked["open.test"] != 0 {
		t.Error("an open host cost a console call")
	}
	clock = clock.Add(gatePassRetry)
	g.apply(watchTarget{Host: "busy.test"})
	g.apply(watchTarget{Host: "refused.test"})
	if asked["busy.test"] != 2 || asked["refused.test"] != 1 {
		t.Errorf("after the retry window: busy asked %d (want 2), refused asked %d (want 1)", asked["busy.test"], asked["refused.test"])
	}
}

// TestCheckTargetNamesAMissingPass: a gated host the console gave no pass
// for is reported with the console's reason, not as a wake failure.
func TestCheckTargetNamesAMissingPass(t *testing.T) {
	const host, hash = "report.bab.test", "$2a$10$stand-in-hash"
	srv := gatedEdge(t, host, hash, "v2")
	live, diag := checkTarget(&http.Client{Timeout: time.Second},
		watchTarget{Host: host, Origin: srv.URL, Gated: true, PassErr: "too many instance requests"}, "v2", 1)
	want := "a password gate is set on this host and the console could not give the watch a pass: too many instance requests"
	if live || diag != want {
		t.Fatalf("checkTarget = %v, %q; want false, %q", live, diag, want)
	}
}

// TestGatePassesRefreshBeforeExpiry: a pass is reused for gatePassReuse and
// then fetched afresh, so a watch longer than the pass's lifetime never
// polls with an expired one.
func TestGatePassesRefreshBeforeExpiry(t *testing.T) {
	n := 0
	g := newGatePasses(map[string]gateDoor{"gated.test": doorPassword}, func(context.Context, string) (string, error) {
		n++
		return "carlos_gate=v1." + string(rune('0'+n)), nil
	})
	clock := time.Now()
	g.now = func() time.Time { return clock }
	first := g.apply(watchTarget{Host: "gated.test"}).Cookie
	clock = clock.Add(gatePassReuse - time.Second)
	if got := g.apply(watchTarget{Host: "gated.test"}).Cookie; got != first || n != 1 {
		t.Fatalf("inside the reuse window: cookie %q after %d fetches, want %q after 1", got, n, first)
	}
	clock = clock.Add(time.Second)
	if got := g.apply(watchTarget{Host: "gated.test"}).Cookie; got == first || n != 2 {
		t.Fatalf("at the reuse window: cookie %q after %d fetches, want a fresh one after 2", got, n)
	}
}

// TestRolloutWatchFallbackCarriesThePass: when no box reports on the hosts
// (here the console has no list for the app), the rollout watch falls back
// to the plain URL watch, and that watch must carry the gate pass too. It
// used not to, which was #164's failure all over again on that path.
func TestRolloutWatchFallbackCarriesThePass(t *testing.T) {
	const host, hash = "report.bab.test", "$2a$10$stand-in-hash"
	srv := gatedEdge(t, host, hash, B)
	g := newGatePasses(map[string]gateDoor{host: doorPassword}, func(context.Context, string) (string, error) { return passFor(host, hash), nil })
	rw := testWatch(&bytes.Buffer{},
		func(time.Time) (watchList, error) {
			return watchList{}, &listStatusError{status: http.StatusNotFound, err: errors.New("no list")}
		},
		func(t watchTarget, n int64) (bool, string) {
			return checkTarget(&http.Client{Timeout: time.Second}, g.apply(t), B, n)
		})
	rw.timeout = 2 * time.Second
	rw.prep = g.apply
	if err := rw.run([]watchTarget{{Host: host, Origin: srv.URL}}); err != nil {
		t.Fatalf("the fallback watch must go live through the gate: %v", err)
	}
}
