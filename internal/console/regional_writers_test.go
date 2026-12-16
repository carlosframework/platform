package console

// Regional domains (#447) Task 3: every console door that writes a claim or
// an instance record at a regional name refuses it or answers a no-op (spec
// §6.3), and a regional claim is out of a team credential's scope (§6.4).
// Regional claims are written by domains.SetClaimPlacements, the real writer.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The two hosts a test regional claim is bound to: home and uk.
const (
	rdHomeHost = "shop-ie.example.net"
	rdUKHost   = "shop-uk.example.net"
)

// putRegionalClaim stores a regional claim on host for acct/app through the
// real writer: home bound to home, uk bound to rdUKHost, Route home.
func putRegionalClaim(t *testing.T, st release.Store, host, acct, app, home string, wildcard, catchall bool) {
	t.Helper()
	if err := writeRegionalClaim(st, host, acct, app, home, wildcard, catchall); err != nil {
		t.Fatal(err)
	}
}

func writeRegionalClaim(st release.Store, host, acct, app, home string, wildcard, catchall bool) error {
	c := domains.Claim{Host: host, Account: acct, App: app, Route: home,
		CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
		Wildcard: wildcard, Catchall: catchall,
		Placements: []domains.Placement{{Region: "", Host: home}, {Region: "uk", Host: rdUKHost}}}
	changed, err := domains.SetClaimPlacements(context.Background(), st, c, nil, "")
	if err == nil && !changed {
		err = errors.New("SetClaimPlacements wrote nothing")
	}
	return err
}

// regionalClaimBytes is the stored claim's bytes and ETag.
func regionalClaimBytes(t *testing.T, st release.Store, host string) (string, string) {
	t.Helper()
	raw, etag, err := st.Get(context.Background(), domains.ClaimKey(host))
	if err != nil {
		t.Fatalf("claim %s: %v", host, err)
	}
	return string(raw), etag
}

func requireClaimUnchanged(t *testing.T, st release.Store, host, raw, etag, what string) {
	t.Helper()
	if gotRaw, gotETag := regionalClaimBytes(t, st, host); gotRaw != raw || gotETag != etag {
		t.Fatalf("%s: claim %s rewritten:\n%s (%s)\nwas\n%s (%s)", what, host, gotRaw, gotETag, raw, etag)
	}
}

func requireNoRecord(t *testing.T, st release.Store, app, host string) {
	t.Helper()
	if _, _, err := st.Get(context.Background(), provision.RecordKey("bab", app, host)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record bab/%s/%s: %v, want none", app, host, err)
	}
}

// rdHeldMsg is RD-27 for host.
func rdHeldMsg(host string) string {
	return host + " is a regional domain, so it cannot also be an instance's hostname. choose another name."
}

// eventsOf is the activity rows of app in the ops account with action.
func eventsOf(t *testing.T, st *Store, app, action string) int {
	t.Helper()
	events, err := st.Events(OpsAccountID, app, 200)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Action == action {
			n++
		}
	}
	return n
}

// wildFailHits is every principal's count in the wildcard-failure limiter.
func wildFailHits(s *Server) int {
	l := s.cli.wildFail
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, w := range l.hits {
		n += w.n
	}
	return n
}

// newShopApp adds app shop to the ops account of an instanceFixture.
func newShopApp(t *testing.T, fx *consoleFixture) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// TestTeamScopeRefusesRegionalClaim (W4): a regional claim bound to the
// team's own instance is still out of its scope. The per-host GET, the
// placements GET and DELETE answer an unknown hostname's not-found bytes,
// attach answers what a claim held for an out-of-scope route answers, the
// list leaves it out, and the claim is untouched.
func TestTeamScopeRefusesRegionalClaim(t *testing.T) {
	w := newTeamWorld(t, "code-team-regional")
	ownerMintsServices(t, w.fx)
	const host = "shop.example.com"
	putRegionalClaim(t, w.fx.rel, host, "bab", "titogo", "mine.go.tito.io", false, false)
	raw, etag := regionalClaimBytes(t, w.fx.rel, host)

	unknownStatus, _, unknown := rawReq(t, http.MethodGet, w.url("/domains/nope.example.com"), w.team, "")
	if unknownStatus != http.StatusNotFound {
		t.Fatalf("GET an unknown hostname = %d %s", unknownStatus, unknown)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/domains/" + host},
		{http.MethodGet, "/domains/" + host + "/placements"},
		{http.MethodDelete, "/domains/" + host},
	} {
		if status, _, out := rawReq(t, c.method, w.url(c.path), w.team, ""); status != unknownStatus || out != unknown {
			t.Errorf("%s %s = %d %s, want the unknown hostname's %d %s", c.method, c.path, status, out, unknownStatus, unknown)
		}
	}
	// Attach: a hostname this app holds for a route out of the team's
	// scope answers as taken, the same bytes as any other holder's.
	owner := cliToken(t, w.fx, "paul@keymail.dev", "code-team-regional-owner") // attach is owner-only (H4-M7)
	attachDomain(t, w.fx, owner, "theirs.example.com", "theirs.go.tito.io")
	wantStatus, _, want := rawReq(t, http.MethodPost, w.url("/domains"), w.team, attachBody("theirs.example.com", "mine.go.tito.io"))
	if wantStatus != http.StatusConflict {
		t.Fatalf("attach over an out-of-scope claim = %d %s", wantStatus, want)
	}
	if status, _, out := rawReq(t, http.MethodPost, w.url("/domains"), w.team, attachBody(host, "mine.go.tito.io")); status != wantStatus || out != want {
		t.Errorf("attach over the regional claim = %d %s, want the out-of-scope claim's %d %s", status, out, wantStatus, want)
	}
	status, out := getJSON(t, w.url("/domains"), w.team)
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, out)
	}
	for _, row := range out["domains"].([]any) {
		if row.(map[string]any)["host"] == host {
			t.Errorf("the team's list shows the regional claim: %v", row)
		}
	}
	requireClaimUnchanged(t, w.fx.rel, host, raw, etag, "team doors")

	// A person sees it, marked regional; a single-mode row has no mode.
	status, got := getJSON(t, w.url("/domains/"+host), w.member)
	if row, _ := got["domain"].(map[string]any); status != http.StatusOK || row["mode"] != "regional" {
		t.Errorf("member GET %s = %d %v, want mode regional", host, status, got)
	}
	status, got = getJSON(t, w.url("/domains/theirs.example.com"), w.member)
	row, _ := got["domain"].(map[string]any)
	if _, has := row["mode"]; status != http.StatusOK || row == nil || has {
		t.Errorf("member GET theirs.example.com = %d %v, want no mode", status, got)
	}
}

// TestAttachOnARegionalClaim (W6 console): attach naming a bound host is a
// 200 no-op (created false, no write, no serial bump, no audit); naming any
// other route is 409 with RD-26's text, and writes nothing. The paths door
// answers the same 409.
func TestAttachOnARegionalClaim(t *testing.T) {
	fx, member := domainOwnerFixture(t, "code-rd-attach")
	newShopApp(t, fx)
	const host = "shop.example.com"
	putRegionalClaim(t, fx.rel, host, "bab", "shop", rdHomeHost, false, false)
	raw, etag := regionalClaimBytes(t, fx.rel, host)
	before := serial(t, fx)
	url := domainsURL(fx, "bab", "shop")
	for _, bound := range []string{rdHomeHost, rdUKHost} {
		code, _, out := rawReq(t, http.MethodPost, url, member, attachBody(host, bound))
		if code != http.StatusOK {
			t.Fatalf("attach naming bound %s = %d %s, want 200", bound, code, out)
		}
		var got domainAttachResp
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if got.Created || got.Host != host {
			t.Fatalf("attach naming bound %s = %+v, want created false", bound, got)
		}
	}
	code, _, out := rawReq(t, http.MethodPost, url, member, attachBody(host, "other.example.net"))
	if code != http.StatusConflict || cutoverErrorOf(out) != domains.ErrRegionalClaim.Error() {
		t.Fatalf("attach naming another route = %d %s, want 409 RD-26", code, out)
	}
	// The paths door on the same claim: SetClaimPaths refuses it, 409 RD-26.
	code, _, out = rawReq(t, http.MethodPut, url+"/"+host+"/paths", member, `{"paths":{"docs":"`+rdUKHost+`"}}`)
	if code != http.StatusConflict || cutoverErrorOf(out) != domains.ErrRegionalClaim.Error() {
		t.Fatalf("paths = %d %s, want 409 RD-26", code, out)
	}
	requireClaimUnchanged(t, fx.rel, host, raw, etag, "attach and paths")
	if got := serial(t, fx); got != before {
		t.Fatalf("serial %d after attaches that wrote nothing, was %d", got, before)
	}
	if n := eventsOf(t, fx.st, "shop", "domain-attach"); n != 0 {
		t.Fatalf("%d domain-attach rows, want none", n)
	}
}

// TestFirstRouteAttachOnARegionalHostWritesNoRecord (W6): an app with no
// ready route attaching a regional host it owns is refused 409 RD-26 before
// any record is declared, lifetimes off and on, and on a host-claim console.
func TestFirstRouteAttachOnARegionalHostWritesNoRecord(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on], func(t *testing.T) {
			var (
				l   lifetimesFx
				ctx = context.Background()
			)
			if on {
				lo := newLtOn(t)
				l, ctx = lo.lifetimesFx, onCtx(t, lo.fx.srv)
			} else {
				l = newLifetimesFx(t)
			}
			putRegionalClaim(t, l.fx.rel, ltDomain, "bab", ltApp, rdHomeHost, false, false)
			raw, etag := regionalClaimBytes(t, l.fx.rel, ltDomain)
			acct, err := l.fx.st.AccountBySqid("bab")
			if err != nil || acct == nil {
				t.Fatalf("account bab: %v", err)
			}
			_, ref := l.fx.srv.attachDomain(ctx, testSigninHold(l.fx.srv), acct, ltApp, ltDomain, "", "stable", "paul@keymail.dev")
			if ref == nil || ref.Status != http.StatusConflict || ref.Msg != domains.ErrRegionalClaim.Error() {
				t.Fatalf("first-route attach = %+v, want 409 RD-26", ref)
			}
			requireNoRecord(t, l.fx.rel, ltApp, ltDomain)
			if n, err := l.fx.st.PendingForHost(ltDomain, ""); err != nil || n != 0 {
				t.Fatalf("PendingForHost = %d, %v, want 0", n, err)
			}
			requireClaimUnchanged(t, l.fx.rel, ltDomain, raw, etag, "first-route attach")
		})
	}
	t.Run("host-claim console", func(t *testing.T) {
		fx := newConsoleFixture(t)
		fx.srv.cfg.HostClaim = true
		putRegionalClaim(t, fx.rel, ltDomain, "bab", ltApp, rdHomeHost, false, false)
		raw, etag := regionalClaimBytes(t, fx.rel, ltDomain)
		acct, err := fx.st.AccountBySqid("bab")
		if err != nil || acct == nil {
			t.Fatalf("account bab: %v", err)
		}
		_, ref := fx.srv.attachClaimFirstRoute(context.Background(), namespaceView{}, acct, ltApp, ltDomain, "stable", "paul@keymail.dev")
		if ref == nil || ref.Status != http.StatusConflict || ref.Msg != domains.ErrRegionalClaim.Error() {
			t.Fatalf("host-claim first-route attach = %+v, want 409 RD-26", ref)
		}
		requireNoRecord(t, fx.rel, ltApp, ltDomain)
		requireClaimUnchanged(t, fx.rel, ltDomain, raw, etag, "host-claim first-route attach")
	})
}

// TestSetDomainCapabilitiesRefusesARegionalChangeBeforeDNS: through the
// attach door on a bound host, a capability change on a regional claim is
// 409 RD-26 before any DNS work (no CNAME lookup, no wildFail count) and
// writes nothing; the same values are a 200 that writes nothing, audits
// nothing and bumps no serial.
func TestSetDomainCapabilitiesRefusesARegionalChangeBeforeDNS(t *testing.T) {
	fx, member := domainOwnerFixture(t, "code-rd-caps")
	newShopApp(t, fx)
	fx.srv.delegationZone = "acme.example.org"
	var lookups atomic.Int32
	fx.srv.lookupCNAME = func(context.Context, string) (string, error) {
		lookups.Add(1)
		return "", errors.New("not found")
	}
	const plain, both = "shop.example.com", "all.example.com"
	putRegionalClaim(t, fx.rel, plain, "bab", "shop", rdHomeHost, false, false)
	putRegionalClaim(t, fx.rel, both, "bab", "shop", rdHomeHost, true, true)
	url := domainsURL(fx, "bab", "shop")
	cases := []struct {
		host, flags string
		refused     bool
	}{
		{plain, `"wildcard":true`, true},
		{plain, `"catchall":true`, true},
		{plain, `"wildcard":true,"catchall":true`, true},
		{both, `"wildcard":false`, true},
		{both, `"catchall":false`, true},
		{plain, `"wildcard":false`, false},
		{plain, `"wildcard":false,"catchall":false`, false},
		{plain, `"catchall":false`, false},
		{both, `"wildcard":true`, false},
		{both, `"catchall":true`, false},
		{both, `"wildcard":true,"catchall":true`, false},
	}
	for _, c := range cases {
		raw, etag := regionalClaimBytes(t, fx.rel, c.host)
		before := serial(t, fx)
		body := `{"host":"` + c.host + `","route":"` + rdHomeHost + `",` + c.flags + `}`
		code, _, out := rawReq(t, http.MethodPost, url, member, body)
		switch {
		case c.refused && (code != http.StatusConflict || cutoverErrorOf(out) != domains.ErrRegionalClaim.Error()):
			t.Errorf("%s = %d %s, want 409 RD-26", body, code, out)
		case !c.refused && code != http.StatusOK:
			t.Errorf("%s = %d %s, want 200", body, code, out)
		}
		requireClaimUnchanged(t, fx.rel, c.host, raw, etag, body)
		if got := serial(t, fx); got != before {
			t.Errorf("%s: serial %d, was %d", body, got, before)
		}
	}
	if n := lookups.Load(); n != 0 {
		t.Fatalf("lookupCNAME called %d times, want 0", n)
	}
	if n := wildFailHits(fx.srv); n != 0 {
		t.Fatalf("wildFail counted %d failures, want 0", n)
	}
	if n := eventsOf(t, fx.st, "shop", "domain-capabilities"); n != 0 {
		t.Fatalf("%d domain-capabilities rows, want none", n)
	}
}

// rdCreate posts an instance create of host to app shop as token.
func rdCreate(t *testing.T, fx *consoleFixture, token, host string) (int, string) {
	t.Helper()
	code, _, body := rawReq(t, http.MethodPost, instancesURL(fx, "bab", ltApp), token, `{"host":"`+host+`"}`)
	return code, body
}

// TestInstanceCreateRefusesARegionalHost (W11): an instance create at a
// regional name is refused, lifetimes off and on: 409 RD-27 when the claim
// is this account's (its own app's or another app's), and today's neutral
// bytes when it is another account's. No record or allocation is written.
func TestInstanceCreateRefusesARegionalHost(t *testing.T) {
	cases := []struct {
		name, acct, app, want string
	}{
		{"the claim's own app", "bab", ltApp, rdHeldMsg(ltOne)},
		{"another app of the account", "bab", "web", rdHeldMsg(ltOne)},
		{"another account", "acme", "web", hostHeldSentence(ltOne, nil)},
	}
	for _, on := range []bool{false, true} {
		for _, c := range cases {
			name := map[bool]string{false: "lifetimes off/", true: "lifetimes on/"}[on] + c.name
			t.Run(name, func(t *testing.T) {
				var l lifetimesFx
				if on {
					l = newLtOn(t).lifetimesFx
				} else {
					l = newLifetimesFx(t)
				}
				putRegionalClaim(t, l.fx.rel, ltOne, c.acct, c.app, rdHomeHost, false, false)
				code, out := rdCreate(t, l.fx, l.member, ltOne)
				if code != http.StatusConflict || cutoverErrorOf(out) != c.want {
					t.Fatalf("create = %d %s, want 409 %q", code, out, c.want)
				}
				requireNoRecord(t, l.fx.rel, ltApp, ltOne)
				if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 0 {
					t.Fatalf("allocations %+v, want none", rows)
				}
			})
		}
	}
}

// TestRegionalRecheckLeavesNoPendingAllocation (W11, rev 5): the door's
// first claim check passes (no claim yet) and the regional claim lands while
// the create waits for the hostname lock. The recheck under that lock
// refuses it with RD-27 before anything is durable: with lifetimes on no
// allocation is pending and the recovery pass writes no record; with
// lifetimes off the legacy create takes the app lock, then the hostname,
// and writes nothing.
func TestRegionalRecheckLeavesNoPendingAllocation(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on], func(t *testing.T) {
			var l lifetimesFx
			if on {
				l = newLtOn(t).lifetimesFx
			} else {
				l = newLifetimesFx(t)
			}
			var (
				mu       sync.Mutex
				held     []string
				fired    atomic.Bool
				writeErr error
			)
			h := func(kind, key, event string) {
				if event != lockHeld {
					return
				}
				mu.Lock()
				held = append(held, kind+" "+key)
				mu.Unlock()
				if kind == "host" && key == ltOne && fired.CompareAndSwap(false, true) {
					err := writeRegionalClaim(l.fx.rel, ltOne, "bab", ltApp, rdHomeHost, false, false)
					mu.Lock()
					writeErr = err
					mu.Unlock()
				}
			}
			lifetimeLockHook.Store(&h)
			t.Cleanup(func() { lifetimeLockHook.Store(nil) })
			code, out := rdCreate(t, l.fx, l.member, ltOne)
			lifetimeLockHook.Store(nil)
			mu.Lock()
			err := writeErr
			mu.Unlock()
			if !fired.Load() || err != nil {
				t.Fatalf("the claim was not written under the hostname lock (fired %v): %v", fired.Load(), err)
			}
			if code != http.StatusConflict || cutoverErrorOf(out) != rdHeldMsg(ltOne) {
				t.Fatalf("create = %d %s, want 409 RD-27", code, out)
			}
			requireNoRecord(t, l.fx.rel, ltApp, ltOne)
			mu.Lock()
			app, host := slices.Index(held, "app bab/"+ltApp), slices.Index(held, "host "+ltOne)
			mu.Unlock()
			if app < 0 || host < 0 || app > host {
				t.Fatalf("locks held %v, want the app lock then the hostname", held)
			}
			if !on {
				return
			}
			// Errorf, so the recovery leg below still runs and shows what a
			// pending allocation would become.
			if n, err := l.fx.st.PendingForHost(ltOne, ""); err != nil || n != 0 {
				t.Errorf("PendingForHost = %d, %v, want 0", n, err)
			}
			recoverOn(t, l.fx.srv)
			requireNoRecord(t, l.fx.rel, ltApp, ltOne)
		})
	}
}

// TestTeamScopeHoldsForTheClaimRevisionServed (Astra T2+T3 R1 P1): a team
// request passes its scope step on a pending ordinary claim bound to its
// own instance, and the member replaces that claim with a regional one
// (SetClaimPlacements over a pending claim, spec §6.2) before the handler
// runs. DELETE, the per-host GET and the placements GET each judge the
// revision they act on: the unknown hostname's not-found bytes, and the
// regional claim's bytes untouched. DELETE is checked with lifetimes off
// and on.
func TestTeamScopeHoldsForTheClaimRevisionServed(t *testing.T) {
	cases := []struct {
		name, method, suffix string
		lifetimesOn          bool
	}{
		{"DELETE, lifetimes off", http.MethodDelete, "", false},
		{"DELETE, lifetimes on", http.MethodDelete, "", true},
		{"GET", http.MethodGet, "", false},
		{"GET placements", http.MethodGet, "/placements", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var clock *lifetimesClock
			if c.lifetimesOn {
				clock = useLifetimesClock(t)
			}
			w := newTeamWorld(t, "code-team-race")
			ownerMintsServices(t, w.fx)
			if c.lifetimesOn {
				turnLifetimesOn(t, w.fx.srv, clock)
			}
			ctx := context.Background()
			const host = "race.example.com"
			_, _, pending, err := domains.AttachClaimProven(ctx, w.fx.rel,
				domains.Claim{Host: host, Account: "bab", App: "titogo", Route: "mine.go.tito.io"},
				time.Now(), func() bool { return false })
			if err != nil || !pending {
				t.Fatalf("pending claim: pending=%v err=%v", pending, err)
			}
			unknownStatus, _, unknown := rawReq(t, http.MethodGet, w.url("/domains/nope.example.com"), w.team, "")
			if unknownStatus != http.StatusNotFound {
				t.Fatalf("GET an unknown hostname = %d %s", unknownStatus, unknown)
			}
			var (
				fired    atomic.Bool
				mu       sync.Mutex
				writeErr error
			)
			h := func(r *http.Request) {
				if !fired.CompareAndSwap(false, true) {
					return
				}
				cur, etag, err := domains.GetClaimETag(ctx, w.fx.rel, host)
				if err == nil {
					next := domains.Claim{Host: host, Account: "bab", App: "titogo", Route: "mine.go.tito.io",
						CreatedAt: cur.CreatedAt, CreatedBy: cur.CreatedBy,
						Placements: []domains.Placement{{Region: "", Host: "mine.go.tito.io"}, {Region: "uk", Host: rdUKHost}}}
					var changed bool
					if changed, err = domains.SetClaimPlacements(ctx, w.fx.rel, next, cur, etag); err == nil && !changed {
						err = errors.New("SetClaimPlacements wrote nothing")
					}
				}
				mu.Lock()
				writeErr = err
				mu.Unlock()
			}
			teamScopedHook.Store(&h)
			t.Cleanup(func() { teamScopedHook.Store(nil) })
			status, _, out := rawReq(t, c.method, w.url("/domains/"+host+c.suffix), w.team, "")
			teamScopedHook.Store(nil)
			mu.Lock()
			err = writeErr
			mu.Unlock()
			if !fired.Load() || err != nil {
				t.Fatalf("the claim was not replaced after the scope step (fired %v): %v", fired.Load(), err)
			}
			if status != unknownStatus || out != unknown {
				t.Errorf("%s %s = %d %s, want the unknown hostname's %d %s", c.method, c.suffix, status, out, unknownStatus, unknown)
			}
			got, err := domains.GetClaim(ctx, w.fx.rel, host)
			if err != nil || !got.Regional() {
				t.Fatalf("claim after the race = %+v, %v; want the regional claim standing", got, err)
			}
			if n := eventsOf(t, w.fx.st, "titogo", "domain-detach"); n != 0 {
				t.Fatalf("%d domain-detach rows, want none", n)
			}
		})
	}
}
