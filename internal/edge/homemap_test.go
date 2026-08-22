package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// putJSON writes a control-plane object body verbatim, replacing whatever is
// there. release.Store.Put with an empty ifMatch is create-only, so a test
// that rewrites a key (the last-good and stale-file cases below) has to carry
// the etag — the same putReplacing shape certsync.go uses in production.
func putJSON(t *testing.T, s release.Store, key, body string) {
	t.Helper()
	_, etag, err := s.Get(context.Background(), key)
	switch {
	case errors.Is(err, os.ErrNotExist):
		etag = ""
	case err != nil:
		t.Fatalf("get %s: %v", key, err)
	}
	if _, err := s.Put(context.Background(), key, []byte(body), etag); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func refreshHomeMap(t *testing.T, m *homeMap) {
	t.Helper()
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatalf("refresh: %v", err)
	}
}

func TestHomeMapFoldsAndExcludesOwnBox(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"a.test":{"role":"home"}}}`)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)
	if eip, box, ok := m.Home("b.test"); !ok || eip != "2.2.2.2" || box != "betty" {
		t.Fatalf("b.test home = %s/%s/%v", eip, box, ok)
	}
	if _, _, ok := m.Home("a.test"); ok {
		t.Fatal("own-box hosts must not offer a backhaul target")
	}
}

// Task 1's writer publishes registry row hosts VERBATIM, catch-all rows
// included, so the reader owes lookupUpstream's one-label wildcard rule: an
// exact match wins, then "*.<parent>" — and only ONE label, so a two-label
// host misses exactly as it does locally.
func TestHomeMapAppliesOneLabelWildcardRule(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/betty.json",
		`{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"*.apps.test":{"role":"home"},"exact.apps.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)

	// Exact form.
	if eip, _, ok := m.Home("exact.apps.test"); !ok || eip != "2.2.2.2" {
		t.Fatalf("exact host = %s/%v, want the home edge", eip, ok)
	}
	// Wildcard form: one label under the catch-all parent.
	if eip, box, ok := m.Home("paul.apps.test"); !ok || eip != "2.2.2.2" || box != "betty" {
		t.Fatalf("one-label wildcard host = %s/%s/%v", eip, box, ok)
	}
	// Two labels: a miss here exactly as in lookupUpstream, which composes
	// "*.b.apps.test" and finds nothing.
	if _, _, ok := m.Home("a.b.apps.test"); ok {
		t.Fatal("a two-label host must not match a one-label wildcard")
	}
	// The wildcard key itself is not a request host and must not resolve as
	// one via the fallback ("*.apps.test" composes "*.apps.test" again).
	if _, _, ok := m.Home("apps.test"); ok {
		t.Fatal("the catch-all parent must not match its own wildcard")
	}
}

// The role object is read-local anticipation (Task 1). Only "home" routes;
// anything else is a role this build does not implement, and an unknown role
// must neither route nor fail the poll.
func TestHomeMapIgnoresUnknownRoles(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/betty.json",
		`{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"read.test":{"role":"read"},"home.test":{"role":"home"},"blank.test":{}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m) // an unknown role is not an error
	if _, _, ok := m.Home("read.test"); ok {
		t.Fatal("role:\"read\" is not a home — it must not offer a backhaul target")
	}
	if _, _, ok := m.Home("blank.test"); ok {
		t.Fatal("an absent role is not a home")
	}
	if _, _, ok := m.Home("home.test"); !ok {
		t.Fatal("role:\"home\" must still route alongside roles this build ignores")
	}
}

// A box with no discoverable public IP publishes its hosts list with eip:""
// (Task 1's DR-runbook case). There is nothing to dial, so it must never be
// offered as a target — a "" EIP would otherwise become a dial to port 443 of
// nothing.
func TestHomeMapSkipsBoxesWithNoEIP(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)
	if _, _, ok := m.Home("b.test"); ok {
		t.Fatal("a box with no EIP has no dial address and must not be a backhaul target")
	}
}

// Two boxes claiming the same host is a placement bug, but every edge must
// still pick the SAME one — a coin flip per box would split traffic across a
// move instead of converging on it.
func TestHomeMapPicksTheSameHomeOnADuplicateClaim(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	putJSON(t, s, "control/edges/carol.json", `{"v":1,"box":"carol","eip":"3.3.3.3","hosts":{"b.test":{"role":"home"}}}`)
	for i := 0; i < 5; i++ {
		m := newHomeMap(s, "annie")
		refreshHomeMap(t, m)
		if _, box, _ := m.Home("b.test"); box != "betty" {
			t.Fatalf("duplicate claim resolved to %q, want the deterministic first (betty)", box)
		}
	}
}

// A box that is retired (its file deleted) must LEAVE the map — the fold is a
// full rebuild from each list, never a merge into the previous one.
func TestHomeMapForgetsADeletedEdgesFile(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)
	if _, _, ok := m.Home("b.test"); !ok {
		t.Fatal("precondition: b.test should be homed on betty")
	}
	if err := s.Delete(context.Background(), "control/edges/betty.json"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	refreshHomeMap(t, m)
	if _, _, ok := m.Home("b.test"); ok {
		t.Fatal("a retired box's hosts must leave the map on the next poll")
	}
}

// One unreadable object is not a bad poll: the previous copy of that box's
// file carries forward and every other box's file still lands, exactly as the
// cert mirror does it.
func TestHomeMapCarriesForwardOneUnreadableFile(t *testing.T) {
	inner := meshTestStore(t)
	s := &oneKeyFailingStore{Store: inner}
	putJSON(t, inner, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)

	// betty's file goes unreadable; carol appears in the same poll.
	putJSON(t, inner, "control/edges/carol.json", `{"v":1,"box":"carol","eip":"3.3.3.3","hosts":{"c.test":{"role":"home"}}}`)
	s.failKey("control/edges/betty.json")
	refreshHomeMap(t, m)

	if eip, _, ok := m.Home("b.test"); !ok || eip != "2.2.2.2" {
		t.Fatalf("b.test = %s/%v — the previous copy of an unreadable file must carry forward", eip, ok)
	}
	if _, _, ok := m.Home("c.test"); !ok {
		t.Fatal("one bad object must not discard the rest of the rebuild")
	}
}

// A corrupt body is the same class of fault as an unreadable one: carry the
// last good parse forward rather than dropping the box off the map.
func TestHomeMapCarriesForwardACorruptFile(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty",`)
	refreshHomeMap(t, m)
	if eip, _, ok := m.Home("b.test"); !ok || eip != "2.2.2.2" {
		t.Fatalf("b.test = %s/%v — a corrupt file must leave the last good parse standing", eip, ok)
	}
}

// A failed List is a bucket fault: last-good stands and the error is returned
// for the loop to log. An empty map here would silently stop every backhaul
// in the deployment on one blip.
func TestHomeMapKeepsLastGoodWhenTheBucketIsDown(t *testing.T) {
	inner := meshTestStore(t)
	s := &listFailingStore{Store: inner}
	putJSON(t, inner, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)

	s.setFail(true)
	if err := m.Refresh(context.Background()); err == nil {
		t.Fatal("a failed List must be reported, not swallowed")
	}
	if _, _, ok := m.Home("b.test"); !ok {
		t.Fatal("last-good must stand through a bucket blip")
	}
}

// An edge with no box identity of its own cannot exclude itself, so it must
// never offer a target at all — fail closed rather than backhaul to itself.
func TestHomeMapWithoutASelfLabelNeverOffersATarget(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "")
	refreshHomeMap(t, m)
	if _, _, ok := m.Home("b.test"); ok {
		t.Fatal("an edge that does not know its own box label must not backhaul")
	}
}

// A nil map (no deployment store, so no mesh at all) answers like an empty
// one rather than panicking on the request path.
func TestNilHomeMapIsInert(t *testing.T) {
	var m *homeMap
	if _, _, ok := m.Home("b.test"); ok {
		t.Fatal("a nil home map must offer nothing")
	}
	if cur, next := m.meshKeys(); cur != nil || next != nil {
		t.Fatal("a nil home map holds no mesh keys")
	}
}

// ---- hop acceptance ---------------------------------------------------------

// forwardEcho is an upstream that reports back exactly the trust-bearing
// headers it was handed, so a test can assert both what survived and what was
// stripped on the way in.
func forwardEcho(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "xff=%s|xfh=%s|hop=%s|auth=%s",
			r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Forwarded-Host"),
			r.Header.Get(hopHeader), r.Header.Get(hopAuthHeader))
	}))
	t.Cleanup(ts.Close)
	return ts
}

// hopEdge builds an edge serving hosts from one echo backend, with a mesh key
// minted and a home map armed over the same store — the receiving box of a
// backhaul hop.
func hopEdge(t *testing.T, self string, hosts ...string) (*Edge, *homeMap, []byte) {
	t.Helper()
	s := meshTestStore(t)
	if err := mintMeshKey(context.Background(), s); err != nil {
		t.Fatalf("mint: %v", err)
	}
	backend := forwardEcho(t)
	reg := openReg(t)
	for _, h := range hosts {
		if err := reg.Upsert(registry.Route{Host: h, Kind: "service", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
			t.Fatalf("upsert %s: %v", h, err)
		}
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(e.probers.Stop)
	m := newHomeMap(s, self)
	refreshHomeMap(t, m)
	e.homes.Store(m)
	key, _ := m.meshKeys()
	if len(key) == 0 {
		t.Fatal("precondition: the mesh key must be mirrored")
	}
	return e, m, key
}

// hopRequest drives one request at the edge with the given headers.
func hopRequest(t *testing.T, e *Edge, host string, headers map[string]string) *http.Response {
	t.Helper()
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	req, err := http.NewRequest("GET", srv.URL+"/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

// A verified hop is served locally, and the chain the sending edge appended
// is the one thing an ordinary client is never trusted for.
func TestVerifiedHopIsServedLocallyAndHonoursTheInboundXFF(t *testing.T) {
	e, _, key := hopEdge(t, "annie", "app.test")
	resp := hopRequest(t, e, "app.test", map[string]string{
		hopHeader:         "1",
		hopAuthHeader:     signHop(key, "app.test", time.Now()),
		"X-Forwarded-For": "203.0.113.9",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body := readBody(t, resp)
	// Verbatim, with NO element appended: the last element must still be the
	// client. internal/console/authcli.go's clientIP takes the last element as
	// the caller and every tenant framework's rightmost-public heuristic does
	// the same, so appending this edge's peer (the sibling edge) would make a
	// backhauled request look as though infrastructure called it.
	if !strings.HasPrefix(body, "xff=203.0.113.9|") {
		t.Fatalf("body = %q — a verified hop's inbound XFF must pass through verbatim, last element still the client", body)
	}
	// The hop's own trust headers are the edge's vocabulary, never the app's.
	if !strings.Contains(body, "|hop=|auth=") {
		t.Fatalf("body = %q — the hop headers must not reach the app", body)
	}
}

// The MAC binds the CONCRETE request host, and a catch-all route serves it
// through lookupUpstream's wildcard fallback — the two halves of carry C1 on
// the receiving side.
func TestVerifiedHopServesAWildcardRoutedHost(t *testing.T) {
	e, _, key := hopEdge(t, "annie", "*.apps.test")
	resp := hopRequest(t, e, "paul.apps.test", map[string]string{
		hopHeader:     "1",
		hopAuthHeader: signHop(key, "paul.apps.test", time.Now()),
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 — a catch-all route serves a hop like any other client", resp.StatusCode)
	}
}

// The stale-map refusal: the sender's map named us for a host we do not
// serve. 503 + Retry-After: 2, and structurally never a re-forward — the home
// map here is POISONED to name another box for exactly that host, so anything
// that consulted it would leave through a dial instead.
func TestVerifiedHopForAnUnservedHostRefusesWithoutForwarding(t *testing.T) {
	e, m, key := hopEdge(t, "annie", "app.test")
	putJSON(t, m.s, "control/edges/betty.json",
		`{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"moved.test":{"role":"home"}}}`)
	refreshHomeMap(t, m)
	if _, _, ok := m.Home("moved.test"); !ok {
		t.Fatal("precondition: the map must name a remote home for moved.test")
	}

	resp := hopRequest(t, e, "moved.test", map[string]string{
		hopHeader:     "1",
		hopAuthHeader: signHop(key, "moved.test", time.Now()),
	})
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 for a verified hop naming a host we do not serve", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want 2", got)
	}
	if body := readBody(t, resp); strings.Contains(body, "moved.test") || strings.Contains(body, "betty") {
		t.Fatalf("body = %q — the refusal must not name the host or where it went", body)
	}
}

// Verification failure is not an error path: it is "you are an ordinary
// client", with every forwarding claim you made discarded.
func TestUnverifiedHopIsServedAsAnOrdinaryClientWithForwardedHeadersStripped(t *testing.T) {
	e, _, key := hopEdge(t, "annie", "app.test")
	tampered := []byte(signHop(key, "app.test", time.Now()))
	tampered[len(tampered)-1] ^= 'f' ^ '0' // flip the last hex nibble

	resp := hopRequest(t, e, "app.test", map[string]string{
		hopHeader:           "1",
		hopAuthHeader:       string(tampered),
		"X-Forwarded-For":   "203.0.113.9",
		"X-Forwarded-Host":  "evil.test",
		"X-Forwarded-Proto": "https",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 — an unverified hop is an ordinary client, not a rejection", resp.StatusCode)
	}
	body := readBody(t, resp)
	if strings.Contains(body, "203.0.113.9") {
		t.Fatalf("body = %q — an unverified sender's X-Forwarded-For must not be honoured", body)
	}
	if strings.Contains(body, "evil.test") {
		t.Fatalf("body = %q — an unverified sender's X-Forwarded-Host must not be honoured", body)
	}
	if !strings.Contains(body, "|hop=|auth=") {
		t.Fatalf("body = %q — the hop headers must be stripped either way", body)
	}
}

// The strip is at the header level, not just a proxy side effect: every route
// class behind the edge (static trees, the status host, the activator) reads
// the same request.
func TestAcceptHopStripsEveryForwardedHeaderOnFailedVerification(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "app.test")
	r := httptest.NewRequest("GET", "http://app.test/", nil)
	r.Header.Set(hopHeader, "1")
	r.Header.Set(hopAuthHeader, "0:deadbeef")
	r.Header.Set("Forwarded", "for=203.0.113.9")
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	r.Header.Set("X-Forwarded-Host", "evil.test")
	r.Header.Set("X-Forwarded-Proto", "https")

	r, verified := e.acceptHop(r, "app.test")
	if verified {
		t.Fatal("a garbage auth header must not verify")
	}
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", hopHeader, hopAuthHeader} {
		if got := r.Header.Get(h); got != "" {
			t.Fatalf("%s survived an unverified hop as %q", h, got)
		}
	}
	if hopVerified(r.Context()) {
		t.Fatal("an unverified request must not carry the hop mark")
	}

	// The half-formed case: a signature with no X-Carlos-Hop beside it. It is
	// not a hop and must not be treated as one — but the header is still this
	// edge's vocabulary, and leaving it on the request would let an app that
	// reflects its request headers launder it back onto the wire (the
	// scrubInboundPurgeHeader precedent, purge_header.go).
	stray := httptest.NewRequest("GET", "http://app.test/", nil)
	stray.Header.Set(hopAuthHeader, "0:deadbeef")
	stray, verified = e.acceptHop(stray, "app.test")
	if verified {
		t.Fatal("an auth header with no hop marker is not a hop")
	}
	if got := stray.Header.Get(hopAuthHeader); got != "" {
		t.Fatalf("%s survived without a hop marker as %q — hop vocabulary must never reach the app", hopAuthHeader, got)
	}
}

// The MAC is over the host, so a signature minted for one hop cannot be
// replayed against another — and the timestamp bounds it in time.
func TestHopVerificationIsBoundToTheHostAndTheClock(t *testing.T) {
	e, _, key := hopEdge(t, "annie", "app.test", "other.test")

	wrongHost := hopRequest(t, e, "app.test", map[string]string{
		hopHeader:         "1",
		hopAuthHeader:     signHop(key, "other.test", time.Now()),
		"X-Forwarded-For": "203.0.113.9",
	})
	if body := readBody(t, wrongHost); strings.Contains(body, "203.0.113.9") {
		t.Fatalf("body = %q — a signature minted for another host must not verify", body)
	}

	stale := hopRequest(t, e, "app.test", map[string]string{
		hopHeader:         "1",
		hopAuthHeader:     signHop(key, "app.test", time.Now().Add(-2*hopSkew)),
		"X-Forwarded-For": "203.0.113.9",
	})
	if body := readBody(t, stale); strings.Contains(body, "203.0.113.9") {
		t.Fatalf("body = %q — a signature outside the skew bound must not verify", body)
	}
}

// Fail closed: with no mesh key mirrored (a brand new deployment, or a box
// whose bucket is unreachable at boot) nothing verifies.
func TestHopWithoutAMirroredMeshKeyIsAnOrdinaryClient(t *testing.T) {
	e, _, key := hopEdge(t, "annie", "app.test")
	e.homes.Store(nil) // no mesh at all — the no-deployment-store case
	resp := hopRequest(t, e, "app.test", map[string]string{
		hopHeader:         "1",
		hopAuthHeader:     signHop(key, "app.test", time.Now()),
		"X-Forwarded-For": "203.0.113.9",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if body := readBody(t, resp); strings.Contains(body, "203.0.113.9") {
		t.Fatalf("body = %q — with no key to verify against, the sender is an ordinary client", body)
	}
}

// An unserved host with NO hop header keeps today's answer exactly: the
// stale-map 503 is reachable only by a party holding the mesh key, so it
// never tells a stranger whether a host exists elsewhere in the deployment.
func TestUnknownHostWithoutAHopIsStillThe404(t *testing.T) {
	e, m, _ := hopEdge(t, "annie", "app.test")
	putJSON(t, m.s, "control/edges/betty.json",
		`{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"moved.test":{"role":"home"}}}`)
	refreshHomeMap(t, m)
	resp := hopRequest(t, e, "moved.test", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want the unchanged 404 for an unauthenticated stranger", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After = %q — a stranger must not be told to come back", got)
	}
}

// Regression pin: an ordinary client's forged X-Forwarded-For is no more
// trusted after this change than before it.
func TestOrdinaryClientForgedXFFIsStillDiscarded(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "app.test")
	resp := hopRequest(t, e, "app.test", map[string]string{"X-Forwarded-For": "203.0.113.9"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if body := readBody(t, resp); strings.Contains(body, "203.0.113.9") {
		t.Fatalf("body = %q — a client-supplied XFF is never honoured", body)
	}
}

// oneKeyFailingStore fails Get for one named key — a single unreadable object
// mid-poll, the case the carry-forward exists for.
type oneKeyFailingStore struct {
	release.Store
	mu  sync.Mutex
	bad string
}

func (o *oneKeyFailingStore) failKey(key string) {
	o.mu.Lock()
	o.bad = key
	o.mu.Unlock()
}

func (o *oneKeyFailingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	o.mu.Lock()
	bad := o.bad
	o.mu.Unlock()
	if key == bad {
		return nil, "", errors.New("bucket down for this object")
	}
	return o.Store.Get(ctx, key)
}
