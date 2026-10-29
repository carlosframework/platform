package console

// Regional domains (#447) Task 8 (spec §15 step 5, part 2): no catch-all
// can be made above a regional name from any door (W11); the placements PUT
// and instance create serialise per host in both orders and across a failed
// record write (W11 rev 4 and rev 5); and a regional claim's capabilities
// cannot change at any writer (W14). Every test goes through the real
// console server, the real claim and record writers and the world the PUT's
// own tests use (newRegionalWorld).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
)

// rdCatchallMsg is RD-28 for host.
func rdCatchallMsg(host string) string {
	return "a catch-all on " + host + " would cover a regional domain under it, so it cannot be turned on."
}

// rdInstanceCatchallMsg is RD-29.
const rdInstanceCatchallMsg = "an instance catch-all cannot cover a regional domain."

// rdInstWorld is the PUT's world whose app shop also has instances under
// example.com, so an instance can be created at rdHost. With lifetimes on,
// the console's bucket sits behind an ltStore (bucket); off, bucket is nil.
type rdInstWorld struct {
	*regionalWorld
	bucket *ltStore
}

func newRDInstWorld(t *testing.T, code string, on bool) rdInstWorld {
	t.Helper()
	clock := useLifetimesClock(t)
	w := newRegionalWorld(t, code)
	if err := provision.PutManifest(context.Background(), w.fx.rel, w.fx.sqid, "shop",
		provision.Manifest{Schema: 1, App: "shop", Domain: "example.com", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	iw := rdInstWorld{regionalWorld: w}
	if on {
		iw.bucket = &ltStore{Store: w.fx.rel}
		w.fx.srv.cfg.Releases = iw.bucket
		turnLifetimesOn(t, w.fx.srv, clock)
	}
	return iw
}

// rdAnswer is one HTTP answer.
type rdAnswer struct {
	code int
	out  string
	err  error
}

// rdDo sends a request without a *testing.T, for a goroutine.
func rdDo(method, u, token, body string) rdAnswer {
	req, err := http.NewRequest(method, u, strings.NewReader(body))
	if err != nil {
		return rdAnswer{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return rdAnswer{err: err}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	return rdAnswer{code: res.StatusCode, out: string(raw), err: err}
}

// createAt starts an instance create of host on app shop and returns the
// channel its answer arrives on.
func (w *regionalWorld) createAt(host string) <-chan rdAnswer {
	done := make(chan rdAnswer, 1)
	go func() {
		done <- rdDo(http.MethodPost, instancesURL(w.fx, w.fx.sqid, "shop"), w.token, `{"host":"`+host+`"}`)
	}()
	return done
}

// putAsync starts the placements PUT of rdBoth at host.
func (w *regionalWorld) putAsync(host string) <-chan rdAnswer {
	done := make(chan rdAnswer, 1)
	go func() {
		done <- rdDo(http.MethodPut, placementsURL(w.fx, "shop", host), w.token,
			`{"placements":[{"region":"ie","host":"`+rdIE+`"},{"region":"uk","host":"`+rdUK+`"}]}`)
	}()
	return done
}

// parkCreate sets instanceCreateHook to hold the create of host at stage
// until resume is closed; held closes when it gets there.
func parkCreate(t *testing.T, stage, host string) (held, resume chan struct{}) {
	t.Helper()
	held, resume = make(chan struct{}), make(chan struct{})
	var once sync.Once
	h := func(s, h string) {
		if s != stage || h != host {
			return
		}
		once.Do(func() {
			close(held)
			<-resume
		})
	}
	instanceCreateHook.Store(&h)
	t.Cleanup(func() {
		instanceCreateHook.Store(nil)
		select { // a failed test never leaves the create parked
		case <-resume:
		default:
			close(resume)
		}
	})
	return held, resume
}

// await fails the test unless ch closes (or sends) within ten seconds: an
// interleaving that never arrives is a failure, not a hang.
func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// requireRecordAt fails unless the shop record at host is there (want) or
// absent (!want).
func (w *regionalWorld) requireRecordAt(t *testing.T, host string, want bool, what string) {
	t.Helper()
	_, _, err := w.fx.rel.Get(context.Background(), provision.RecordKey(w.fx.sqid, "shop", host))
	switch {
	case want && err != nil:
		t.Fatalf("%s: record %s: %v, want it written", what, host, err)
	case !want && !errors.Is(err, os.ErrNotExist):
		t.Fatalf("%s: record %s: %v, want none", what, host, err)
	}
}

// capsReq is the attach door with flags for host bound to rdIE.
func (w *regionalWorld) capsReq(t *testing.T, host, flags string) (int, string) {
	t.Helper()
	body := `{"host":"` + host + `","route":"` + rdIE + `"`
	if flags != "" {
		body += "," + flags
	}
	code, _, out := rawReq(t, http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token, body+"}")
	return code, out
}

// delegatedCounting points the world at a delegation zone whose
// _acme-challenge CNAMEs all delegate, counting every lookup.
func (w *regionalWorld) delegatedCounting() *atomic.Int32 {
	const zone = "acme.example.org"
	var n atomic.Int32
	w.fx.srv.delegationZone = zone
	w.fx.srv.lookupCNAME = func(_ context.Context, name string) (string, error) {
		n.Add(1)
		return name + "." + zone + ".", nil
	}
	return &n
}

// TestCatchallRefusedOverARegionalName (W11): with shop.example.com
// regional, no catch-all above it can be made from any door: the claim
// capability (RD-28, before the enabling gate), and the instance catch-all
// over example.com or over the regional name itself, from the API and the
// browser (RD-29). An instance create at the name by the claim's own app is
// RD-27.
func TestCatchallRefusedOverARegionalName(t *testing.T) {
	w := newRDInstWorld(t, "code-rdrev-catchall", false).regionalWorld
	noCatchallProof(w.fx)
	lookups := w.delegatedCounting()
	ctx := context.Background()
	w.mustPut(t, rdHost, rdBoth())
	regional, regionalETag := regionalClaimBytes(t, w.fx.rel, rdHost)

	// Catchall on example.com: refused before the enabling gate, so a
	// request that also turns wildcard on makes no CNAME lookup.
	const parent = "example.com"
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", parent, rdIE)
	lookups.Store(0)
	raw, etag := regionalClaimBytes(t, w.fx.rel, parent)
	before := serial(t, w.fx)
	code, out := w.capsReq(t, parent, `"wildcard":true,"catchall":true`)
	requireRefusal(t, "wildcard and catchall on "+parent, code, out, http.StatusConflict, rdCatchallMsg(parent))
	requireClaimUnchanged(t, w.fx.rel, parent, raw, etag, "wildcard and catchall on "+parent)
	if n := lookups.Load(); n != 0 {
		t.Fatalf("CNAME lookups = %d, want 0: the scan refuses before the enabling gate", n)
	}
	if _, err := domains.SetClaimCapabilities(ctx, w.fx.rel, parent, w.fx.sqid, "shop", true, false); err != nil {
		t.Fatal(err)
	}
	raw, etag = regionalClaimBytes(t, w.fx.rel, parent)
	code, out = w.capsReq(t, parent, `"catchall":true`)
	requireRefusal(t, "catchall on "+parent, code, out, http.StatusConflict, rdCatchallMsg(parent))
	requireClaimUnchanged(t, w.fx.rel, parent, raw, etag, "catchall on "+parent)
	if got := serial(t, w.fx); got != before {
		t.Fatalf("serial %d, was %d", got, before)
	}
	if n := eventsOf(t, w.fx.st, "shop", "domain-capabilities"); n != 0 {
		t.Fatalf("%d domain-capabilities rows, want none", n)
	}

	// A claim under the parent the listing shows but cannot read: RD-28
	// too, so the answer never says which name sits there.
	const unreadParent = "example.org"
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", unreadParent, rdIE)
	if _, err := domains.SetClaimCapabilities(ctx, w.fx.rel, unreadParent, w.fx.sqid, "shop", true, false); err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, w.fx.rel, domains.ClaimKey("bob."+unreadParent), []byte("not json"))
	raw, etag = regionalClaimBytes(t, w.fx.rel, unreadParent)
	code, out = w.capsReq(t, unreadParent, `"catchall":true`)
	requireRefusal(t, "an unread claim under "+unreadParent, code, out, http.StatusConflict, rdCatchallMsg(unreadParent))
	requireClaimUnchanged(t, w.fx.rel, unreadParent, raw, etag, "an unread claim under "+unreadParent)

	// A parent with nothing regional under it takes its catch-all.
	const free = "cat.example.net"
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", free, rdIE)
	if code, out := w.capsReq(t, free, `"wildcard":true,"catchall":true`); code != http.StatusOK {
		t.Fatalf("catchall on %s = %d %s, want 200", free, code, out)
	}
	if c := w.claim(t, free); !c.Wildcard || !c.Catchall {
		t.Fatalf("claim %s = %+v, want both capabilities", free, c)
	}

	// A failed listing: 503, nothing written.
	const listed = "dog.example.net"
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", listed, rdIE)
	if _, err := domains.SetClaimCapabilities(ctx, w.fx.rel, listed, w.fx.sqid, "shop", true, false); err != nil {
		t.Fatal(err)
	}
	raw, etag = regionalClaimBytes(t, w.fx.rel, listed)
	st := w.wrap()
	st.failList[domains.ClaimsPrefix] = true
	code, out = w.capsReq(t, listed, `"catchall":true`)
	requireRefusal(t, "a failed claim listing", code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
	requireClaimUnchanged(t, w.fx.rel, listed, raw, etag, "a failed claim listing")
	// The instance catch-all door fails closed on the same listing.
	code, _, out = rawReq(t, http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token, `{"host":"*.`+listed+`"}`)
	requireRefusal(t, "an instance catch-all on a failed listing", code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
	claimAbsent(t, w.fx, "*."+listed)
	w.fx.srv.cfg.Releases = w.fx.rel

	// Instance catch-alls over example.com (the scan) and over the regional
	// name itself (domains.AttachInstanceCatchall's regional parent), from
	// the API door and the browser door.
	b := signInPaul(t, w.fx)
	csrf := sessionToken(t, w.fx, b)
	for _, p := range []string{parent, rdHost} {
		star := "*." + p
		code, _, out := rawReq(t, http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token, `{"host":"`+star+`"}`)
		requireRefusal(t, "API "+star, code, out, http.StatusConflict, rdInstanceCatchallMsg)
		claimAbsent(t, w.fx, star)
		code, _, page := postForm(t, b, w.fx.u("/apps/shop/domains/attach"), url.Values{"csrf": {csrf}, "host": {star}})
		if code != http.StatusConflict || !strings.Contains(page, rdInstanceCatchallMsg) {
			t.Fatalf("browser %s = %d, want 409 with RD-29:\n%s", star, code, page)
		}
		claimAbsent(t, w.fx, star)
	}
	// Another account's regional name under a parent the caller does not
	// hold: the caller reads only today's "hold the parent first", the same
	// as over a parent with nothing under it, so RD-29 is no oracle.
	if err := writeRegionalClaim(w.fx.rel, "alice.theirs.example.net", "zzz", "blog", "alice-ie.example.net", false, false); err != nil {
		t.Fatal(err)
	}
	for _, held := range []bool{false, true} {
		if held {
			attachShopClaim(t, w.fx, "zzz", "blog", "theirs.example.net", "theirs-ie.example.net")
		}
		code, _, theirs := rawReq(t, http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token, `{"host":"*.theirs.example.net"}`)
		requireRefusal(t, fmt.Sprintf("*.theirs.example.net (parent held elsewhere %v)", held), code, theirs,
			http.StatusConflict, catchallParentMsg("theirs.example.net"))
		_, _, unclaimed := rawReq(t, http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token, `{"host":"*.none.example.net"}`)
		if strings.ReplaceAll(theirs, "theirs.", "") != strings.ReplaceAll(unclaimed, "none.", "") {
			t.Fatalf("over another account's regional name %q reads apart from an unclaimed parent %q", theirs, unclaimed)
		}
	}
	claimAbsent(t, w.fx, "*.theirs.example.net")

	// The control: a parent with nothing regional under it.
	if code, _, out := rawReq(t, http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token, `{"host":"*.`+free+`"}`); code != http.StatusOK {
		t.Fatalf("instance catch-all on %s = %d %s, want 200", free, code, out)
	}

	// The claim's own app cannot create an instance at the name.
	code, out = rdCreate2(t, w, rdHost)
	requireRefusal(t, "instance create at "+rdHost, code, out, http.StatusConflict, rdHeldMsg(rdHost))
	w.requireRecordAt(t, rdHost, false, "instance create at "+rdHost)
	requireClaimUnchanged(t, w.fx.rel, rdHost, regional, regionalETag, "every door above")
}

// rdCreate2 is an instance create of host on the world's app shop.
func rdCreate2(t *testing.T, w *regionalWorld, host string) (int, string) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodPost, instancesURL(w.fx, w.fx.sqid, "shop"), w.token, `{"host":"`+host+`"}`)
	return code, out
}

// TestRegionalPutAndInstanceCreateSerialise (W11 rev 4), lifetimes off and
// on. A create parked after its claim check (no claim yet) lets the PUT run
// to completion and then 409s at the recheck under the host exclusion, with
// no record. A create parked after its record write, inside the exclusion,
// makes the PUT wait for the exclusion and then 409 on the walk, with no
// claim. The lock-order checker sees no inversion in either.
func TestRegionalPutAndInstanceCreateSerialise(t *testing.T) {
	for _, on := range []bool{false, true} {
		mode := map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on]
		t.Run(mode+"/the PUT first", func(t *testing.T) {
			iw := newRDInstWorld(t, "code-rdrev-ser-put", on)
			w := iw.regionalWorld
			c := installLockChecker(t)
			held, resume := parkCreate(t, instanceCreateAfterClaimCheck, rdHost)
			create := w.createAt(rdHost)
			await(t, held, "the create to reach its claim check")
			w.mustPut(t, rdHost, rdBoth())
			close(resume)
			got := await(t, create, "the resumed create")
			if got.err != nil {
				t.Fatal(got.err)
			}
			requireRefusal(t, "the resumed create", got.code, got.out, http.StatusConflict, rdHeldMsg(rdHost))
			w.requireRecordAt(t, rdHost, false, "the resumed create")
			if !w.claim(t, rdHost).Regional() {
				t.Fatal("the PUT's claim is not regional")
			}
			if on {
				if n, err := w.fx.st.PendingForHost(rdHost, ""); err != nil || n != 0 {
					t.Fatalf("PendingForHost = %d, %v, want 0", n, err)
				}
			}
			c.check(t)
		})
		t.Run(mode+"/the create first", func(t *testing.T) {
			iw := newRDInstWorld(t, "code-rdrev-ser-create", on)
			w := iw.regionalWorld
			c := installLockChecker(t)
			// The PUT waiting for the app lock the parked create holds.
			appKey := w.fx.sqid + "/shop"
			var parked atomic.Bool
			waiting := make(chan struct{})
			var waitOnce sync.Once
			inner := lifetimeLockHook.Load()
			h := func(kind, key, event string) {
				(*inner)(kind, key, event)
				if parked.Load() && kind == "app" && key == appKey && event == lockWaiting {
					waitOnce.Do(func() { close(waiting) })
				}
			}
			lifetimeLockHook.Store(&h)
			held, resume := parkCreate(t, instanceCreateAfterRecordWrite, rdHost)
			create := w.createAt(rdHost)
			await(t, held, "the create to write its record")
			parked.Store(true)
			w.requireRecordAt(t, rdHost, true, "the parked create")
			put := w.putAsync(rdHost)
			await(t, waiting, "the PUT to wait for the app lock")
			w.requireNoClaim(t, rdHost, "the PUT waiting for the exclusion")
			close(resume)
			if got := await(t, create, "the create"); got.err != nil || got.code != http.StatusCreated {
				t.Fatalf("create = %d %s %v, want 201", got.code, got.out, got.err)
			}
			got := await(t, put, "the PUT")
			if got.err != nil {
				t.Fatal(got.err)
			}
			requireRefusal(t, "the PUT after the create", got.code, got.out, http.StatusConflict, hostUnavailableMsg)
			w.requireNoClaim(t, rdHost, "the PUT after the create")
			c.check(t)
		})
	}
}

// TestRegionalPutRefusesAPendingAllocation (W11 rev 5, R4 P2-1), lifetimes
// on: a create whose record write fails after BeginAllocation leaves the
// allocation pending and no record. The PUT refuses on the pending
// operation (the neutral 409), a failed pending read is 503, and once
// recovery writes the record the PUT refuses on the walk. No claim is
// written at any point.
func TestRegionalPutRefusesAPendingAllocation(t *testing.T) {
	iw := newRDInstWorld(t, "code-rdrev-pending", true)
	w := iw.regionalWorld
	iw.bucket.setHook(failNth("put", provision.RecordKey(w.fx.sqid, "shop", rdHost), 1, true))
	code, out := rdCreate2(t, w, rdHost)
	iw.bucket.setHook(nil)
	requireRefusal(t, "the create whose record write fails", code, out, http.StatusBadGateway, msgLifetimeCreatePending)
	w.requireRecordAt(t, rdHost, false, "the failed record write")
	if n, err := w.fx.st.PendingForHost(rdHost, ""); err != nil || n != 1 {
		t.Fatalf("PendingForHost = %d, %v, want 1", n, err)
	}

	// Errorf, not Fatalf: under the mutation that drops the pending test the
	// legs below still run and show recovery writing the colliding record.
	noClaim := func(what string) {
		t.Helper()
		if _, _, err := w.fx.rel.Get(context.Background(), domains.ClaimKey(rdHost)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: claim %s: %v, want none written", what, rdHost, err)
		}
	}
	code, out = w.put(t, rdHost, rdBoth())
	if code != http.StatusConflict || cutoverErrorOf(out) != hostUnavailableMsg {
		t.Errorf("PUT with the allocation pending = %d %s, want 409 %q", code, out, hostUnavailableMsg)
	}
	noClaim("the PUT with the allocation pending")

	if _, err := w.fx.st.db.Exec(`ALTER TABLE record_migrations RENAME TO record_migrations_gone`); err != nil {
		t.Fatal(err)
	}
	code, out = w.put(t, rdHost, rdBoth())
	if code != http.StatusServiceUnavailable || cutoverErrorOf(out) != placementsUnreadableMsg {
		t.Errorf("PUT with the pending read failing = %d %s, want 503", code, out)
	}
	noClaim("the PUT with the pending read failing")
	if _, err := w.fx.st.db.Exec(`ALTER TABLE record_migrations_gone RENAME TO record_migrations`); err != nil {
		t.Fatal(err)
	}

	recoverOn(t, w.fx.srv)
	w.requireRecordAt(t, rdHost, true, "recovery")
	if n, err := w.fx.st.PendingForHost(rdHost, ""); err != nil || n != 0 {
		t.Fatalf("PendingForHost after recovery = %d, %v, want 0", n, err)
	}
	code, out = w.put(t, rdHost, rdBoth())
	requireRefusal(t, "the PUT after recovery", code, out, http.StatusConflict, hostUnavailableMsg)
	noClaim("the PUT after recovery")
}

// TestRegionalClaimCapabilitiesAreFixed (W14, ruling 6): two regional
// claims made by the PUT, shop.example.com with neither capability and
// shop2.example.com with both. Every change, in both directions, is
// refused at every writer: (a) the attach door naming a bound host, before
// any CNAME lookup or wildFail count; (b) the PUT update; (c)
// domains.SetClaimCapabilities. The same values are accepted and write
// nothing. Bytes, ETag, serial and audit rows never move.
func TestRegionalClaimCapabilitiesAreFixed(t *testing.T) {
	w := newRegionalWorld(t, "code-rdrev-fixed")
	lookups := w.delegatedCounting()
	ctx := context.Background()
	const neither, both = rdHost, "shop2.example.com"
	w.mustPut(t, neither, rdBoth())
	withBoth := rdBoth()
	withBoth.Wildcard, withBoth.Catchall = boolp(true), boolp(true)
	w.mustPut(t, both, withBoth)
	if c := w.claim(t, neither); c.Wildcard || c.Catchall {
		t.Fatalf("%s = %+v, want neither capability", neither, c)
	}
	if c := w.claim(t, both); !c.Wildcard || !c.Catchall {
		t.Fatalf("%s = %+v, want both capabilities", both, c)
	}
	lookups.Store(0)

	type state struct {
		raw, etag              string
		serial                 int64
		capRows, placementRows int
	}
	snapshot := func(host string) state {
		raw, etag := regionalClaimBytes(t, w.fx.rel, host)
		return state{raw, etag, serial(t, w.fx),
			eventsOf(t, w.fx.st, "shop", "domain-capabilities"), eventsOf(t, w.fx.st, "shop", "domain-placements")}
	}
	unchanged := func(host string, was state, what string) {
		t.Helper()
		requireClaimUnchanged(t, w.fx.rel, host, was.raw, was.etag, what)
		if now := snapshot(host); now != was {
			t.Fatalf("%s: serial %d rows %d/%d, was serial %d rows %d/%d", what,
				now.serial, now.capRows, now.placementRows, was.serial, was.capRows, was.placementRows)
		}
	}
	cases := []struct {
		host, flags        string
		wildcard, catchall bool
		changed            bool
	}{
		{neither, `"wildcard":true`, true, false, true},
		{neither, `"wildcard":true,"catchall":true`, true, true, true},
		{both, `"catchall":false`, true, false, true},
		{both, `"wildcard":false`, false, false, true}, // the cascade
		{neither, `"wildcard":false,"catchall":false`, false, false, false},
		{both, `"wildcard":true,"catchall":true`, true, true, false},
	}
	for _, c := range cases {
		what := c.host + " " + c.flags
		// (a) the attach door naming a bound host.
		was := snapshot(c.host)
		code, out := w.capsReq(t, c.host, c.flags)
		if n := lookups.Load(); n != 0 {
			t.Fatalf("(a) %s = %d %s after %d CNAME lookups, want none", what, code, out, n)
		}
		if c.changed {
			requireRefusal(t, "(a) "+what, code, out, http.StatusConflict, domains.ErrRegionalClaim.Error())
		} else if code != http.StatusOK {
			t.Fatalf("(a) %s = %d %s, want 200", what, code, out)
		}
		unchanged(c.host, was, "(a) "+what)

		// (b) the PUT update naming the same values.
		body := rdBoth()
		body.Wildcard, body.Catchall = boolp(c.wildcard), boolp(c.catchall)
		if c.flags == `"catchall":false` {
			body.Wildcard = nil
		}
		code, out = w.put(t, c.host, body)
		if c.changed {
			requireRefusal(t, "(b) "+what, code, out, http.StatusConflict, domains.ErrRegionalClaim.Error())
		} else if code != http.StatusOK {
			t.Fatalf("(b) %s = %d %s, want 200", what, code, out)
		}
		unchanged(c.host, was, "(b) "+what)

		// (c) the claim writer itself.
		changed, err := domains.SetClaimCapabilities(ctx, w.fx.rel, c.host, w.fx.sqid, "shop", c.wildcard, c.catchall)
		if c.changed && (changed || !errors.Is(err, domains.ErrRegionalClaim)) {
			t.Fatalf("(c) %s = %v, %v, want ErrRegionalClaim", what, changed, err)
		} else if !c.changed && (changed || err != nil) {
			t.Fatalf("(c) %s = %v, %v, want false, nil", what, changed, err)
		}
		unchanged(c.host, was, "(c) "+what)
	}

	// A body naming one capability: the other is the stored one (T7+T8 R1
	// P2-2). On the claim with both, an unchanged catchall:true alone, and
	// wildcard:true alone, are the same values: 200 from the PUT and the
	// attach door, no write, no audit row, no serial bump. On the claim
	// with neither, catchall:true alone is a change: RD-26, not the
	// creation-time 422.
	for _, c := range []struct {
		host, flags string
		body        placementsPutBody
		changed     bool
	}{
		{both, `"catchall":true`, placementsPutBody{Placements: rdBoth().Placements, Catchall: boolp(true)}, false},
		{both, `"wildcard":true`, placementsPutBody{Placements: rdBoth().Placements, Wildcard: boolp(true)}, false},
		{neither, `"catchall":true`, placementsPutBody{Placements: rdBoth().Placements, Catchall: boolp(true)}, true},
	} {
		what := c.host + " " + c.flags + " alone"
		was := snapshot(c.host)
		code, out := w.put(t, c.host, c.body)
		if c.changed {
			requireRefusal(t, "(b) "+what, code, out, http.StatusConflict, domains.ErrRegionalClaim.Error())
		} else if code != http.StatusOK {
			t.Fatalf("(b) %s = %d %s, want 200", what, code, out)
		}
		unchanged(c.host, was, "(b) "+what)
		code, out = w.capsReq(t, c.host, c.flags)
		if c.changed {
			requireRefusal(t, "(a) "+what, code, out, http.StatusConflict, domains.ErrRegionalClaim.Error())
		} else if code != http.StatusOK {
			t.Fatalf("(a) %s = %d %s, want 200", what, code, out)
		}
		unchanged(c.host, was, "(a) "+what)
	}
	if n := lookups.Load(); n != 0 {
		t.Fatalf("CNAME lookups = %d, want 0", n)
	}
	if n := wildFailHits(w.fx.srv); n != 0 {
		t.Fatalf("wildFail counted %d, want 0", n)
	}

	// The attach door's route-less own-claim branch (apidomains.go, a claim
	// with Route "") is unreachable for a regional claim: the writer refuses
	// a regional claim whose Route is not a bound host, every claim the PUT
	// writes has one, and an attach naming no route is never answered by
	// that branch.
	for _, h := range []string{neither, both} {
		if c := w.claim(t, h); c.Route == "" {
			t.Fatalf("%s has no Route", h)
		}
	}
	cur, etag, err := domains.GetClaimETag(ctx, w.fx.rel, neither)
	if err != nil {
		t.Fatal(err)
	}
	next := *cur
	next.Route = ""
	if changed, err := domains.SetClaimPlacements(ctx, w.fx.rel, next, cur, etag); changed || !errors.Is(err, domains.ErrBadPlacements) {
		t.Fatalf("SetClaimPlacements with no Route = %v, %v, want ErrBadPlacements", changed, err)
	}
	was := snapshot(neither)
	code, _, out := rawReq(t, http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token,
		`{"host":"`+neither+`","wildcard":true}`)
	if code == http.StatusOK {
		t.Fatalf("attach naming no route = %d %s: answered as a route-less claim", code, out)
	}
	unchanged(neither, was, "attach naming no route")
	w.mustPut(t, neither, rdSet("uk="+rdUK))
	if c := w.claim(t, neither); c.Route != rdUK {
		t.Fatalf("route after an update = %q, want %s", c.Route, rdUK)
	}
}

// TestDetachThenRecreateChangesCapabilities (Review Focus 4): the way to
// change a regional claim's capabilities is to detach it and create it
// again. The new claim carries both, verified with proof on, and nothing of
// the old claim's bytes remains.
func TestDetachThenRecreateChangesCapabilities(t *testing.T) {
	w := newRegionalWorld(t, "code-rdrev-recreate")
	w.delegatedCounting()
	w.mustPut(t, rdHost, rdBoth())
	old, _ := regionalClaimBytes(t, w.fx.rel, rdHost)
	code, _, out := rawReq(t, http.MethodDelete, domainsURL(w.fx, w.fx.sqid, "shop")+"/"+rdHost, w.token, "")
	if code != http.StatusOK || !strings.Contains(out, `"removed":true`) {
		t.Fatalf("detach = %d %s", code, out)
	}
	w.requireNoClaim(t, rdHost, "the detach")

	w.fx.srv.cfg.DomainProof = true
	w.fx.srv.lookupTXT = txtFor(w.fx.srv, w.fx.sqid, rdHost)
	body := rdBoth()
	body.Wildcard, body.Catchall = boolp(true), boolp(true)
	w.mustPut(t, rdHost, body)
	c := w.claim(t, rdHost)
	if !c.Wildcard || !c.Catchall || c.Pending || !c.Regional() {
		t.Fatalf("recreated claim = %+v, want regional, verified, with both capabilities", c)
	}
	if raw, _ := regionalClaimBytes(t, w.fx.rel, rdHost); raw == old {
		t.Fatalf("recreated claim bytes equal the old claim's: %s", raw)
	}
}

// parkCapability sets capabilityDoorHook to hold the first capability
// request on host at stage until resume is closed; held closes when it gets
// there. Later requests pass straight through.
func parkCapability(t *testing.T, stage, host string) (held, resume chan struct{}) {
	t.Helper()
	held, resume = make(chan struct{}), make(chan struct{})
	// Not a sync.Once: Once.Do blocks every concurrent caller until the
	// first returns, which would park request B behind A.
	var taken atomic.Bool
	h := func(s, h string) {
		if s != stage || h != host || !taken.CompareAndSwap(false, true) {
			return
		}
		close(held)
		<-resume
	}
	capabilityDoorHook.Store(&h)
	t.Cleanup(func() {
		capabilityDoorHook.Store(nil)
		select { // a failed test never leaves the request parked
		case <-resume:
		default:
			close(resume)
		}
	})
	return held, resume
}

// TestStaleCapabilityRequestCannotRestoreACatchall (ruling 8, the T7+T8 R1
// P1): request A re-sends wildcard and catchall true for example.com, whose
// catch-all is on, and is parked after every read its door made before the
// capability decision. Request B turns the catch-all off, and a placements
// PUT then makes shop.example.com regional under it. A resumes. A is
// refused (RD-28, or the door's retry answer), the parent's catch-all stays
// off and the regional claim is untouched: the decision is made on a read
// taken under regionalMu, never on one taken before it.
func TestStaleCapabilityRequestCannotRestoreACatchall(t *testing.T) {
	w := newRegionalWorld(t, "code-rdrev-stalecaps")
	w.delegatedCounting()
	const parent = "example.com"
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", parent, rdIE)
	if _, err := domains.SetClaimCapabilities(context.Background(), w.fx.rel, parent, w.fx.sqid, "shop", true, true); err != nil {
		t.Fatal(err)
	}

	held, resume := parkCapability(t, capabilityBeforeDecision, parent)
	a := make(chan rdAnswer, 1)
	go func() {
		a <- rdDo(http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token,
			`{"host":"`+parent+`","route":"`+rdIE+`","wildcard":true,"catchall":true}`)
	}()
	await(t, held, "request A at "+capabilityBeforeDecision)

	// B: the catch-all off.
	if code, out := w.capsReq(t, parent, `"catchall":false`); code != http.StatusOK {
		t.Fatalf("B catchall off = %d %s, want 200", code, out)
	}
	if c := w.claim(t, parent); !c.Wildcard || c.Catchall {
		t.Fatalf("after B, claim %s = %+v, want wildcard on and catchall off", parent, c)
	}
	// The PUT: shop.example.com regional under the parent.
	w.mustPut(t, rdHost, rdBoth())
	regional, regionalETag := regionalClaimBytes(t, w.fx.rel, rdHost)
	parentRaw, parentETag := regionalClaimBytes(t, w.fx.rel, parent)
	before := serial(t, w.fx)
	rows := eventsOf(t, w.fx.st, "shop", "domain-capabilities")

	close(resume)
	got := await(t, a, "request A's answer")
	if got.err != nil {
		t.Fatal(got.err)
	}
	t.Logf("request A answered %d %s", got.code, strings.TrimSpace(got.out))
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(got.out), &e)
	refused := (got.code == http.StatusConflict && e.Error == rdCatchallMsg(parent)) ||
		(got.code == http.StatusBadGateway && e.Error == capabilitiesRetryMsg)
	if !refused {
		t.Fatalf("request A = %d %s, want 409 %q or 502 %q", got.code, got.out, rdCatchallMsg(parent), capabilitiesRetryMsg)
	}
	if c := w.claim(t, parent); c.Catchall {
		t.Fatalf("claim %s = %+v: a stale request restored the catch-all over regional %s", parent, c, rdHost)
	}
	requireClaimUnchanged(t, w.fx.rel, parent, parentRaw, parentETag, "request A")
	requireClaimUnchanged(t, w.fx.rel, rdHost, regional, regionalETag, "request A")
	if c := w.claim(t, rdHost); !c.Regional() {
		t.Fatalf("claim %s = %+v, want it regional", rdHost, c)
	}
	if got := serial(t, w.fx); got != before {
		t.Fatalf("serial %d, was %d", got, before)
	}
	if n := eventsOf(t, w.fx.st, "shop", "domain-capabilities"); n != rows {
		t.Fatalf("%d domain-capabilities rows, was %d", n, rows)
	}
}

// TestCapabilityWriteIsBoundToItsRead (ruling 8): the capability door writes
// against the ETag of the read its decisions used. A claim changed between
// that read and the write (here a writer outside regionalMu, injected just
// before the door's Put) answers the door's retry, and nothing of the
// request is written over the change.
func TestCapabilityWriteIsBoundToItsRead(t *testing.T) {
	w := newRegionalWorld(t, "code-rdrev-capcas")
	w.delegatedCounting()
	ctx := context.Background()
	const host = "cat.example.net"
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", host, rdIE)
	if _, err := domains.SetClaimCapabilities(ctx, w.fx.rel, host, w.fx.sqid, "shop", true, false); err != nil {
		t.Fatal(err)
	}
	st := w.wrap()
	var injected atomic.Bool
	st.beforePut = func(key string) {
		if key != domains.ClaimKey(host) || !injected.CompareAndSwap(false, true) {
			return
		}
		c := w.claim(t, host)
		c.CreatedBy = "someone@example.com"
		body, err := json.Marshal(c)
		if err != nil {
			t.Error(err)
			return
		}
		_, etag := regionalClaimBytes(t, w.fx.rel, host)
		if _, err := w.fx.rel.Put(ctx, domains.ClaimKey(host), body, etag); err != nil {
			t.Error(err)
		}
	}
	before := serial(t, w.fx)
	code, out := w.capsReq(t, host, `"catchall":true`)
	requireRefusal(t, "catchall on with the claim changed under it", code, out, http.StatusBadGateway, capabilitiesRetryMsg)
	if !injected.Load() {
		t.Fatal("the door never wrote the claim: the injection did not run")
	}
	if c := w.claim(t, host); c.Catchall || c.CreatedBy != "someone@example.com" {
		t.Fatalf("claim %s = %+v, want the injected change and catchall off", host, c)
	}
	if got := serial(t, w.fx); got != before {
		t.Fatalf("serial %d, was %d", got, before)
	}
	if n := eventsOf(t, w.fx.st, "shop", "domain-capabilities"); n != 0 {
		t.Fatalf("%d domain-capabilities rows, want none", n)
	}
}

// capsAsync sends the attach door's capability request for host bound to
// rdIE from a goroutine, headers kept: the neutral 404 is compared header
// for header.
func (w *regionalWorld) capsAsync(host, flags string) <-chan capsAnswer {
	done := make(chan capsAnswer, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"),
			strings.NewReader(`{"host":"`+host+`","route":"`+rdIE+`",`+flags+`}`))
		if err != nil {
			done <- capsAnswer{err: err}
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+w.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- capsAnswer{err: err}
			return
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		done <- capsAnswer{code: res.StatusCode, header: res.Header, out: string(raw), err: err}
	}()
	return done
}

type capsAnswer struct {
	code   int
	header http.Header
	out    string
	err    error
}

// putCount is how many Puts went through st.
func (s *rdStore) putCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.puts)
}

// TestCapabilityClaimGoneDuringTheMutexWait (T7+T8 R2 P2-1): a capability
// request parked after the attach door's reads, before regionalMu, whose
// claim is detached (or then taken by another app) while it waits, answers
// the byte-identical 404 a lost CAS answers, with no write, no DNS lookup,
// no audit row and no serial bump.
func TestCapabilityClaimGoneDuringTheMutexWait(t *testing.T) {
	ctx := context.Background()
	const host = "cat.example.net"
	for i, leg := range []struct {
		name   string
		change func(t *testing.T, w *regionalWorld)
	}{
		{"detached", func(t *testing.T, w *regionalWorld) {
			if removed, err := domains.DetachClaim(ctx, w.fx.rel, host, w.fx.sqid, "shop"); err != nil || !removed {
				t.Fatalf("detach = %v, %v", removed, err)
			}
		}},
		{"detached and taken by another app", func(t *testing.T, w *regionalWorld) {
			if removed, err := domains.DetachClaim(ctx, w.fx.rel, host, w.fx.sqid, "shop"); err != nil || !removed {
				t.Fatalf("detach = %v, %v", removed, err)
			}
			attachShopClaim(t, w.fx, w.fx.sqid, "other", host, "other.example.net")
		}},
	} {
		t.Run(leg.name, func(t *testing.T) {
			w := newRegionalWorld(t, fmt.Sprintf("code-rdrev-capgone-%d", i))
			lookups := w.delegatedCounting()
			attachShopClaim(t, w.fx, w.fx.sqid, "shop", host, rdIE)
			st := w.wrap()
			held, resume := parkCapability(t, capabilityBeforeDecision, host)
			a := w.capsAsync(host, `"wildcard":true,"catchall":true`)
			await(t, held, "the capability request at "+capabilityBeforeDecision)

			leg.change(t, w)
			raw, etag, rerr := w.fx.rel.Get(ctx, domains.ClaimKey(host))
			puts := st.putCount()
			before := serial(t, w.fx)
			lookups.Store(0)

			close(resume)
			got := await(t, a, "the capability request's answer")
			if got.err != nil {
				t.Fatal(got.err)
			}
			assertNotFound(t, "capability request whose claim went during the mutex wait",
				canonicalNotFound(t), got.code, got.header, got.out)
			if n := st.putCount(); n != puts {
				t.Fatalf("%d store writes after the claim went, want none", n-puts)
			}
			raw2, etag2, rerr2 := w.fx.rel.Get(ctx, domains.ClaimKey(host))
			if string(raw2) != string(raw) || etag2 != etag || errors.Is(rerr2, os.ErrNotExist) != errors.Is(rerr, os.ErrNotExist) {
				t.Fatalf("claim %s changed: %s (%s, %v), was %s (%s, %v)", host, raw2, etag2, rerr2, raw, etag, rerr)
			}
			if n := lookups.Load(); n != 0 {
				t.Fatalf("%d CNAME lookups for a claim the caller no longer holds, want none", n)
			}
			if got := serial(t, w.fx); got != before {
				t.Fatalf("serial %d, was %d", got, before)
			}
			if n := eventsOf(t, w.fx.st, "shop", "domain-capabilities"); n != 0 {
				t.Fatalf("%d domain-capabilities rows, want none", n)
			}
		})
	}
}

// regionalMuWatch records, at every Get and Put of one key through an
// rdStore, whether the server's regionalMu was held: a TryLock that fails
// means someone holds it (no other request runs in these tests).
type regionalMuWatch struct {
	mu          sync.Mutex
	lastGetHeld bool
	puts        int
	bad         []string
}

func watchRegionalMu(srv *Server, st *rdStore, key string) *regionalMuWatch {
	m := &regionalMuWatch{}
	held := func() bool {
		if srv.regionalMu.TryLock() {
			srv.regionalMu.Unlock()
			return false
		}
		return true
	}
	st.beforeGet = func(k string) {
		if k != key {
			return
		}
		h := held()
		m.mu.Lock()
		m.lastGetHeld = h
		m.mu.Unlock()
	}
	st.beforePut = func(k string) {
		if k != key {
			return
		}
		h := held()
		m.mu.Lock()
		defer m.mu.Unlock()
		m.puts++
		if !h {
			m.bad = append(m.bad, "the write ran without regionalMu")
		}
		if !m.lastGetHeld {
			m.bad = append(m.bad, "the read the write is bound to ran without regionalMu")
		}
	}
	return m
}

// require fails unless exactly one write of the key ran, with regionalMu
// held at it and at the read just before it.
func (m *regionalMuWatch) require(t *testing.T, what string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.puts != 1 {
		t.Fatalf("%s: %d claim writes, want 1", what, m.puts)
	}
	if len(m.bad) > 0 {
		t.Fatalf("%s: %s", what, strings.Join(m.bad, "; "))
	}
}

// catchallClaim is host attached to shop at rdIE with both capabilities on.
func (w *regionalWorld) catchallClaim(t *testing.T, host string) {
	t.Helper()
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", host, rdIE)
	if _, err := domains.SetClaimCapabilities(context.Background(), w.fx.rel, host, w.fx.sqid, "shop", true, true); err != nil {
		t.Fatal(err)
	}
}

// TestAttachConvergeHoldsRegionalMu (T7+T8 R2 P2-2, ruling 8): a re-attach
// that repoints a claim whose catch-all is on, naming no capability, writes
// the claim with the catch-all still on. Its read and its write both run
// under regionalMu.
func TestAttachConvergeHoldsRegionalMu(t *testing.T) {
	w := newRegionalWorld(t, "code-rdrev-convergemu")
	const host = "cat.example.net"
	w.catchallClaim(t, host)
	m := watchRegionalMu(w.fx.srv, w.wrap(), domains.ClaimKey(host))
	code, _, out := rawReq(t, http.MethodPost, domainsURL(w.fx, w.fx.sqid, "shop"), w.token,
		`{"host":"`+host+`","route":"`+rdUK+`"}`)
	if code != http.StatusOK {
		t.Fatalf("repoint = %d %s, want 200", code, out)
	}
	if c := w.claim(t, host); c.Route != rdUK || !c.Wildcard || !c.Catchall {
		t.Fatalf("claim %s = %+v, want route %s with both capabilities kept", host, c, rdUK)
	}
	m.require(t, "the attach converge")
}

// TestPathsDoorHoldsRegionalMu (T7+T8 R2 P2-2, ruling 8): publishing a
// prefix map on a claim whose catch-all is on writes the claim with the
// catch-all still on. Its read and its write both run under regionalMu.
func TestPathsDoorHoldsRegionalMu(t *testing.T) {
	w := newRegionalWorld(t, "code-rdrev-pathsmu")
	const host = "cat.example.net"
	w.catchallClaim(t, host)
	m := watchRegionalMu(w.fx.srv, w.wrap(), domains.ClaimKey(host))
	code, _, out := rawReq(t, http.MethodPut, domainsURL(w.fx, w.fx.sqid, "shop")+"/"+host+"/paths", w.token,
		`{"paths":{"docs":"`+rdUK+`"}}`)
	if code != http.StatusOK {
		t.Fatalf("paths = %d %s, want 200", code, out)
	}
	if c := w.claim(t, host); c.Paths["docs"] != rdUK || !c.Wildcard || !c.Catchall {
		t.Fatalf("claim %s = %+v, want the prefix with both capabilities kept", host, c)
	}
	m.require(t, "the paths door")
}
