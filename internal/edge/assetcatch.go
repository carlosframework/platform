package edge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The catch decision, the cache key and the fill coalescer (edge asset cache
// design §5.1, §5.3, §5.4).

const (
	// assetMaxWaiters is how many requests may wait on one fill (§5.3).
	assetMaxWaiters = 32
)

// assetWaitTimeout is how long one request waits on someone else's fill
// (§5.3). A variable only so a test can shorten it.
var assetWaitTimeout = 10 * time.Second

// canonicalAssetPath reports whether u's path is already canonical (§5.1):
// the decoder preserved no percent-encoding (RawPath is empty) and the path
// equals its own path.Clean with any trailing slash restored. A path that is
// not canonical is never normalised into one: the key and the upstream
// request would then describe a different URL from the one the client asked
// for.
func canonicalAssetPath(u *url.URL) bool {
	if u == nil || u.RawPath != "" || u.Path == "" || u.Path[0] != '/' {
		return false
	}
	c := path.Clean(u.Path)
	if strings.HasSuffix(u.Path, "/") && !strings.HasSuffix(c, "/") {
		c += "/"
	}
	return c == u.Path
}

// assetPrefixMatch reports whether p starts with any declared prefix. The
// match is byte-wise, as the declaration grammar is (release.ValidAssetPaths:
// every prefix starts and ends with "/"); an empty prefix matches nothing.
func assetPrefixMatch(paths []string, p string) bool {
	for _, q := range paths {
		if q != "" && strings.HasPrefix(p, q) {
			return true
		}
	}
	return false
}

// assetKey is the cache key (§5.4): the owner and generation the host's
// asset answer published, the request host, and the request's path and raw
// query exactly as received. The caller has checked canonicalAssetPath, so
// nothing here is cleaned.
func assetKey(a HostAssets, host string, u *url.URL) assetcache.Key {
	return assetcache.Key{
		Account:  a.Account,
		App:      a.App,
		Gen:      a.Gen,
		Host:     host,
		Path:     u.Path,
		RawQuery: u.RawQuery,
	}
}

// assetFlight coalesces concurrent fills of one key (§5.3). The first join
// for an id leads: it makes the request and calls done with what it stored.
// Every later join waits for that, and what it waits for is an admitted
// entry, never a response, so a refused response reaches nobody but the
// client it was made for: when the leader finishes with no entry, each
// waiter's wait reports false and the waiter makes its own request.
//
// The zero value is ready to use.
type assetFlight = flight[assetcache.Entry]

// flight is assetFlight for any kind of result; the image handler's
// (imageserve.go) is its outcome for one variant.
type flight[T any] struct {
	mu sync.Mutex
	m  map[string]*flightCall[T]
}

type flightCall[T any] struct {
	waiters int // waiter slots held, guarded by flight.mu
	fin     chan struct{}
	result  *T // set before fin closes
	once    sync.Once
}

// join registers interest in id.
//
// A leader (leader true) must call done exactly once when its fill has
// settled, with the admitted entry or nil. done is idempotent. A leader's
// wait returns false at once.
//
// Otherwise the caller is a waiter: it must call wait, which returns the
// leader's entry and true, or false after assetWaitTimeout, when ctx ends,
// or when the leader finishes with no entry. A waiter holds one of the
// assetMaxWaiters slots from join until wait returns. The join over the cap
// gets a wait that returns false at once and holds no slot; its done does
// nothing.
func (f *flight[T]) join(id string) (leader bool, wait func(ctx context.Context) (*T, bool), done func(*T)) {
	// The wait of a leader and of a joiner refused at the cap, and the done
	// of every joiner.
	noWait := func(context.Context) (*T, bool) { return nil, false }
	noDone := func(*T) {}
	f.mu.Lock()
	defer f.mu.Unlock()
	c, open := f.m[id]
	if !open {
		if f.m == nil {
			f.m = make(map[string]*flightCall[T])
		}
		c = &flightCall[T]{fin: make(chan struct{})}
		f.m[id] = c
		return true, noWait, func(v *T) {
			c.once.Do(func() {
				f.mu.Lock()
				if f.m[id] == c {
					delete(f.m, id)
				}
				f.mu.Unlock()
				c.result = v
				close(c.fin)
			})
		}
	}
	if c.waiters >= assetMaxWaiters {
		return false, noWait, noDone
	}
	c.waiters++
	var left sync.Once
	return false, func(ctx context.Context) (*T, bool) {
		defer left.Do(func() {
			f.mu.Lock()
			c.waiters--
			f.mu.Unlock()
		})
		t := time.NewTimer(assetWaitTimeout)
		defer t.Stop()
		select {
		case <-c.fin:
			return c.result, c.result != nil
		case <-ctx.Done():
			return nil, false
		case <-t.C:
			return nil, false
		}
	}, noDone
}

// ---- serving on a box that holds the route (§5.1 to §5.5, §8) --------------

// assetState is a box's armed asset cache: the store, the home's own catch
// (internal/host's settled policy snapshot, plan 3 drift D3), the fill
// coalescer, and the clock admission and Age are judged by. Nil on Edge
// means unarmed: every hook below is then one nil check.
type assetState struct {
	store  *assetcache.Store
	local  LocalAssets
	flight assetFlight
	now    func() time.Time
	// stop ends the sweep loop EnableAssetCache started for this state; nil
	// when none runs (a test that sets the state directly).
	stop func()
}

func (s *assetState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// assetFillDeadline is how long a fill may take from its start to the last
// body byte (§5.3). A variable only so a test can shorten it.
var assetFillDeadline = 60 * time.Second

// assetFillContext starts one fill's deadline: assetFillDeadline from now. A
// variable only so a test can end a fill when it has seen what it waits for,
// rather than racing a short deadline.
var assetFillContext = func(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, assetFillDeadline)
}

var (
	// errAssetUndelivered: the fill wrote nothing to the initiator, which is
	// still owed an answer (a buffered initiator whose fill was abandoned
	// after the headers, or a fill that never got headers at all).
	errAssetUndelivered = errors.New("edge: asset fill delivered nothing to the initiator")
	// errAssetNotStored: the initiator was answered with the response as it
	// came, and nothing was stored.
	errAssetNotStored = errors.New("edge: asset fill stored nothing")
	// errAssetBrokeOff: the upstream's body broke off while it was being
	// streamed to the initiator, which must then see the break, as an
	// uncached response's client would.
	errAssetBrokeOff = errors.New("edge: asset fill's upstream broke off mid-body")
	// errAssetUnstorable joins one of the above when it is the response that
	// cannot be stored (its status and headers, its size, a trailer), not the
	// fill that failed or found no room: asking again gets the same answer. A
	// status that says "not now" (assetPassingStatus) is a failure.
	errAssetUnstorable = errors.New("edge: the app's response is not storable")
)

// assetBuffered reports whether an initiating request waits for the commit
// and is answered from the entry (astra P3-5) rather than being teed the
// body as it fills: a HEAD, or a request with a Range or any precondition
// http.ServeContent evaluates (If-Match, If-None-Match, If-Modified-Since,
// If-Unmodified-Since, If-Range), whose answer the entry has to compute. A
// cold request then gets the answer its warm repeat would, 412 included.
func assetBuffered(r *http.Request) bool {
	if r.Method == http.MethodHead {
		return true
	}
	for _, h := range []string{"Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since", "If-Range"} {
		if _, ok := r.Header[h]; ok {
			return true
		}
	}
	return false
}

// assetPathQuery is the path and raw query an assertion signs
// (assetFillClaims.PathQuery): the request URI as sent, which for a
// canonical path is the path, then "?" and the raw query when there is one.
// The far edge signs with the same function.
func assetPathQuery(u *url.URL) string { return u.RequestURI() }

// assetUpstreamMatches is the upstream rule (astra P4-2, drift D4): the
// policy's decision for a host and the route the edge's own snapshot serves
// it with must name the same primary route, owner and generation. The two
// snapshots reload on their own schedules, so for a moment after an alias
// changes owner they can disagree; a request in that moment is an ordinary
// uncached one, and a far fill gets no acknowledgement.
func assetUpstreamMatches(a HostAssets, up upstream) bool {
	return a.Primary != "" && a.Primary == up.route.Host &&
		a.Account == release.RouteAccount(up.route) && a.App == up.route.App &&
		a.Gen != "" && a.Gen == up.route.AssetGen
}

// localAssetCatch is the catch decision on a box with a local route row
// (§5.1): armed, GET or HEAD, a route the policy could catch for at all,
// and a path under a prefix the policy's snapshot holds for host. The
// canonical-path and upstream checks come later: a request that fails them
// is still under a prefix, and is answered bypass.
//
// A path under the image handler's prefix is never an asset, even for an app
// that declares "/.carlos/" as a folder: on a box that resizes images it is
// the image handler's (imageserve.go), and one that does not must not store
// what another box answers itself.
func (e *Edge) localAssetCatch(r *http.Request, host string, up upstream) (HostAssets, bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return HostAssets{}, false
	}
	a, ok := e.localAssetHost(host, up)
	if !ok || !assetPrefixMatch(a.Paths, r.URL.Path) || strings.HasPrefix(r.URL.Path, imageurl.Prefix) {
		return HostAssets{}, false
	}
	return a, true
}

// localAssetHost is localAssetCatch's half that does not look at the request:
// the policy's answer for host on an armed box, when up is a route it could
// catch for. The image handler asks it too, about a source path.
func (e *Edge) localAssetHost(host string, up upstream) (HostAssets, bool) {
	st := e.assets.Load()
	if st == nil || st.store == nil || st.local == nil {
		return HostAssets{}, false
	}
	// The policy refuses these routes outright; the route snapshot is
	// checked too, so a policy that lags a gate or an import never serves a
	// stored body past it. A forward row is refused too (fleet public routes
	// spec §4.8): its gate is on the fleet edge, out of this box's sight, so
	// nothing here may answer for it from storage. The hop fill
	// (serveAssetFillForHop) goes through this check as well.
	if up.route.Kind == "status" || up.route.Gated() || up.route.ImportGate != "" || up.route.IsForward() {
		return HostAssets{}, false
	}
	return st.local.For(host)
}

// serveAssetLocal is the local catch (§5.1), called after the upgrade branch
// and before the gzip wrapper and the shared cache, so caught responses
// write their own representation and never read or fill the shared LRU. It
// reports whether it answered; false leaves the request to the ordinary
// path exactly as before.
//
// Every caught delivery, a hit included, first passes the account throttle
// with its refusal metering (drift D8), here rather than at the ordinary
// call so that an uncaught request is judged exactly once. Every upstream
// fill and uncached fallback then passes the per-instance rate limit, which
// still never limits a hit (D7).
func (e *Edge) serveAssetLocal(w http.ResponseWriter, r *http.Request, host string, up upstream) bool {
	// A request that arrived carrying carlos_hold=1 is never an asset
	// request (edge-held streams spec §3.8): passed through untouched. Nor
	// is door traffic (doorOriginated, one-platform P15): it goes on to the
	// app by the ordinary path, never read from or filled into the store.
	if lruBypassed(r) {
		return false
	}
	a, ok := e.localAssetCatch(r, host, up)
	if !ok {
		return false
	}
	if !e.planThrottleAdmit(w, r, up) {
		return true
	}
	if !canonicalAssetPath(r.URL) || !assetUpstreamMatches(a, up) {
		e.assetForward(w, r, up, nil)
		return true
	}
	st := e.assets.Load()
	k := assetKey(a, host, r.URL)
	if ent, ok := st.store.Get(k); ok && serveAssetEntry(w, r, ent, st.clock(), "hit") == nil {
		return true
	}
	leader, wait, done := st.flight.join(k.ID())
	if !leader {
		if ent, ok := wait(r.Context()); ok && serveAssetEntry(w, r, ent, st.clock(), "hit") == nil {
			return true
		}
		e.assetForward(w, r, up, nil)
		return true
	}
	release, admitted := e.rateAdmit(w, r, up)
	if !admitted {
		done(nil)
		return true
	}
	e.leadAssetFill(w, r, release, nil, done, func(ctx context.Context, onHeader func(assetVerdict, http.Header)) (*assetcache.Entry, error) {
		return e.fillFromApp(ctx, w, r, up, k, onHeader)
	}, nil, func() { e.assetForward(w, r, up, nil) })
	return true
}

// serveAssetFillForHop is the home side of a far edge's fill (§5.3). It
// handles a verified hop carrying X-Carlos-Asset-Fill when the assertion
// verifies for the owner and generation this box's policy holds for host,
// the policy catches the path, and the upstream rule holds; on any failure
// it returns false and the request continues as an ordinary hop, metered
// as one, with no acknowledgement. The assertion is deleted from the
// request either way, so the app never sees it.
//
// A handled fill is answered from the store, or filled from the app,
// never from or into the shared LRU. Its response carries the home's own
// X-Carlos-Asset-Expires (the entry's expiry, or 0 when the response is not
// storable) and X-Carlos-Asset-Fill-Ack, signed with the key the assertion
// verified under; the app's own values of both are deleted first. The
// request is marked unbilled: the far edge meters what it delivers. Only
// billing is skipped (drift D9); the other observers see the response.
//
// A fill that verifies first passes the account throttle; its 429 is an
// ordinary, unacknowledged and metered answer.
//
// A far fill is a plain GET (Task 6 sends nothing else); any other shape is
// an ordinary hop.
func (e *Edge) serveAssetFillForHop(w http.ResponseWriter, r *http.Request, host string, up upstream) bool {
	assertion := r.Header.Get(assetFillHeader)
	if assertion == "" {
		return false
	}
	r.Header.Del(assetFillHeader)
	// A marked request (edge-held streams spec §3.8) is never filled from
	// here: it goes on to this edge's classification. Nor is door traffic
	// (doorOriginated, one-platform P15): no far edge asks a fill for one.
	if lruBypassed(r) {
		return false
	}
	if !hopVerified(r.Context()) || r.Method != http.MethodGet || assetBuffered(r) || isUpgradeRequest(r) {
		return false
	}
	a, ok := e.localAssetCatch(r, host, up)
	if !ok || !canonicalAssetPath(r.URL) || !assetUpstreamMatches(a, up) {
		return false
	}
	current, next := e.homes.Load().meshKeys()
	key, ok := verifyAssetFill(current, next, assetFillClaims{
		Host: host, PathQuery: assetPathQuery(r.URL), Account: a.Account, App: a.App, Gen: a.Gen,
	}, assertion, time.Now())
	if !ok {
		return false
	}
	// The account throttle, which the ordinary path would apply to this hop
	// (plans 4c), before anything is answered from the store or the app: a
	// refusal is this home's ordinary answer, unacknowledged and metered here
	// as a hop, as for an uncaught request (final review F2). A lapse's
	// disabled page came earlier, in ServeHTTP (planDisabledAdmit, before the
	// meter), which never let a turned-off host's fill reach this hook.
	if !e.planThrottleAdmit(w, r, up) {
		return true
	}
	markUnbilled(r)
	// Acknowledged from here on, so the far edge counts it (noteBurst).
	if o := outcomeFrom(r); o != nil {
		o.assetFill = true
	}
	ack := func(h http.Header, expires int64) {
		h.Del(assetAckHeader)
		h.Del(assetExpiresHeader)
		h.Set(assetExpiresHeader, strconv.FormatInt(expires, 10))
		h.Set(assetAckHeader, signAssetAck(key, assertion, expires))
	}
	unack := func(h http.Header) {
		h.Del(assetAckHeader)
		h.Del(assetExpiresHeader)
	}
	st := e.assets.Load()
	k := assetKey(a, host, r.URL)
	serveHit := func(ent *assetcache.Entry) bool {
		ack(w.Header(), ent.Meta.Expires.Unix())
		if serveAssetEntry(w, r, ent, st.clock(), "hit") == nil {
			return true
		}
		unack(w.Header())
		return false
	}
	if ent, ok := st.store.Get(k); ok && serveHit(ent) {
		return true
	}
	unstorable := func(h http.Header) { ack(h, 0) }
	leader, wait, done := st.flight.join(k.ID())
	if !leader {
		if ent, ok := wait(r.Context()); ok && serveHit(ent) {
			return true
		}
		e.assetForward(w, r, up, unstorable)
		return true
	}
	// A rate-limit refusal is this home's answer to the fill, so it is
	// acknowledged as unstorable and the far edge meters it.
	unstorable(w.Header())
	release, admitted := e.rateAdmit(w, r, up)
	if !admitted {
		done(nil)
		return true
	}
	unack(w.Header())
	e.leadAssetFill(w, r, release, nil, done, func(ctx context.Context, onHeader func(assetVerdict, http.Header)) (*assetcache.Entry, error) {
		return e.fillFromApp(ctx, w, r, up, k, onHeader)
	}, func(v assetVerdict, h http.Header) {
		// The expiry is the header-time storability verdict (§5.3), not a
		// claim that this home's own commit will succeed: the far edge stores
		// under its own admission, size, trailer and reservation checks.
		var exp int64
		if v.Store {
			exp = v.Expires.Unix()
		}
		ack(h, exp)
	}, func() { e.assetForward(w, r, up, unstorable) })
	return true
}

// markUnbilled marks r's outcome so ServeHTTP's observer defer skips the
// usage meter for it, and nothing else.
func markUnbilled(r *http.Request) {
	if o, ok := r.Context().Value(answeredKey{}).(*outcome); ok {
		o.unbilled = true
	}
}

// assetForward is the uncached fallback: the request forwarded exactly as
// today, through the rate limit (D7), answered Carlos-Cache: bypass. onHeader,
// when set, edits the response headers at the first final status, and is
// applied before admission too, so a 429 the rate limit writes carries the
// same edits: on a home fill that is the acknowledgement, without which a
// refusal the home does not bill would be billed by nobody.
func (e *Edge) assetForward(w http.ResponseWriter, r *http.Request, up upstream, onHeader func(http.Header)) {
	if onHeader != nil {
		onHeader(w.Header())
	}
	release, ok := e.rateAdmit(w, r, up)
	if !ok {
		return
	}
	if release != nil {
		defer release()
		w = &slotWriter{ResponseWriter: w, release: release}
	}
	w = &assetResultWriter{ResponseWriter: w, result: "bypass", onHeader: onHeader}
	if up.hibernating && e.act.ServeHTTP(w, r, up.route, up.proxy) {
		return
	}
	up.proxy.ServeHTTP(w, r)
}

// assetResultWriter sets Carlos-Cache at the first final status, after the
// proxy has copied the upstream's headers in (and after any 1xx block, which
// the proxy clears the header map behind).
type assetResultWriter struct {
	http.ResponseWriter
	result   string
	onHeader func(http.Header)
	wrote    bool
}

func (a *assetResultWriter) WriteHeader(code int) {
	if code < 200 {
		// An informational response reaches the client past every response
		// hook (the proxy writes it from its trace callback), so the asset
		// vocabulary comes off it here.
		stripAssetResponseHeaders(a.Header())
	}
	if code >= 200 && !a.wrote {
		a.wrote = true
		h := a.Header()
		h.Set(assetCacheHeader, a.result)
		if a.onHeader != nil {
			a.onHeader(h)
		}
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *assetResultWriter) Write(p []byte) (int, error) {
	if !a.wrote {
		a.WriteHeader(http.StatusOK)
	}
	return a.ResponseWriter.Write(p)
}

func (a *assetResultWriter) Flush() {
	if !a.wrote {
		a.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(a.ResponseWriter).Flush()
}

func (a *assetResultWriter) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// assetFillFunc runs one fill for a flight's leader: fillFromApp on a box
// that holds the route, fillFromHome on a far edge. onHeader is called before
// the first body byte with the verdict and the header map about to be written
// to the initiator.
type assetFillFunc func(ctx context.Context, onHeader func(assetVerdict, http.Header)) (*assetcache.Entry, error)

// leadAssetFill runs the fill a flight's leader owes and answers r from it.
// release is the rate-limit slot the caller was admitted with (nil for none):
// it goes back at the upstream's first final response, as slotWriter gives
// it back on the ordinary path. done settles the flight: at once when the
// verdict refuses, at the deadline when the fill is abandoned (so waiters
// are forwarded then, not when the stream ends), and with the entry when
// it commits. onHeader, when set, edits the initiator's headers at header
// time. forward is the uncached fallback that answers the initiator when the
// fill could not. farOwner is the far catch's owner route, nil for a home's
// own fill.
//
// A buffered initiator is answered from the entry it waited for ("miss"),
// or, when nothing was stored and nothing was written to it, forwarded
// again as an ordinary request; it is metered once, for the one delivery.
// A far one is answered from the entry only while its owner may still be
// (deferredDeliveryAllowed, #1689 R3 I1), and is forwarded otherwise. A
// streamed initiator has had its answer already.
func (e *Edge) leadAssetFill(w http.ResponseWriter, r *http.Request, release func(), farOwner *registry.Route, done func(*assetcache.Entry),
	fill assetFillFunc, onHeader func(assetVerdict, http.Header), forward func()) {
	defer done(nil)
	if release != nil {
		defer release()
	}
	ent, err := runFlightFill(r, release, done, fill, onHeader)
	switch {
	case ent != nil && assetBuffered(r):
		if (farOwner == nil || e.deferredDeliveryAllowed(*farOwner, true)) && serveAssetEntry(w, r, ent, e.assets.Load().clock(), "miss") == nil {
			return
		}
		forward()
	case ent == nil && errors.Is(err, errAssetUndelivered):
		forward()
	case errors.Is(err, errAssetBrokeOff):
		// As httputil.ReverseProxy does for a body that breaks off: abort
		// the client's response so it is not taken for a complete one.
		if r.Context().Value(http.ServerContextKey) != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

// runFlightFill is leadAssetFill up to the answer: the fill under its
// deadline, with release and done called as soon as they can be. The caller
// defers both as well, for a fill that never reached its headers or panicked.
func runFlightFill(r *http.Request, release func(), done func(*assetcache.Entry), fill assetFillFunc, onHeader func(assetVerdict, http.Header)) (*assetcache.Entry, error) {
	ctx, cancel := assetFillContext(context.WithoutCancel(r.Context()))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { done(nil) })
	defer stop()
	ent, err := fill(ctx, func(v assetVerdict, h http.Header) {
		if release != nil {
			release()
		}
		if !v.Store {
			done(nil)
		}
		if onHeader != nil {
			onHeader(v, h)
		}
	})
	stop()
	done(ent)
	return ent, err
}

// fillFromApp fills k from the app (§5.2, §5.3). It sends the allow-listed
// request (Host, User-Agent, Accept, Sec-Fetch-Mode, Accept-Encoding:
// identity; GET even for a HEAD; no cookie, no credentials, no visitor geo)
// through the activator for a hibernating route or up.proxy otherwise, and
// judges the response with assetAdmit when its headers arrive (declared by
// the build that answered: the generation's X-Carlos-Version on a
// generation-managed route, the route's Version otherwise, asked of the
// policy with the request hostname).
// The rest is runAssetFill.
func (e *Edge) fillFromApp(ctx context.Context, w http.ResponseWriter, r *http.Request, up upstream, k assetcache.Key, onHeader func(v assetVerdict, h http.Header)) (*assetcache.Entry, error) {
	st := e.assets.Load()
	judge := func(code int, snap http.Header, reqTime, respTime time.Time) assetVerdict {
		build := up.route.Version
		if up.genManaged {
			build = snap.Get("X-Carlos-Version")
		}
		return assetAdmit(code, snap, reqTime, respTime, st.local.Declared(k.Host, build, r.URL.Path))
	}
	send := func(w http.ResponseWriter, req *http.Request) {
		if up.hibernating && e.act.ServeHTTP(w, req, up.route, up.proxy) {
			return
		}
		up.proxy.ServeHTTP(w, req)
	}
	return e.runAssetFill(ctx, w, r, k, up.route.Host, judge, send, onHeader)
}

// runAssetFill is one fill of k, from the app or from the home box: it sends
// the allow-listed request (assetFillRequest) with send, judges the
// response with judge when its headers arrive, calls onHeader before the
// first body byte with the verdict and the header map about to be written to
// w, and writes the body into a Fill while the verdict says store, hashing it
// with SHA-256. origin names the route in a commit failure's log line.
//
// The initiating request r decides what w gets (assetBuffered): a streamed
// initiator is teed the response as it comes, answered miss when it is being
// stored and bypass when not; a buffered one gets nothing while the fill is
// storing, and the response as it came (bypass) when the verdict or the
// reservation refuses at header time, headers only for a HEAD.
//
// The fill is abandoned (its reservation released at that moment) when ctx
// ends, which is the caller's 60 s deadline, and after the body on a short
// body or a Set-Cookie trailer. Abandoning stops only the caching: a teed
// initiator keeps receiving the upstream's bytes to the end, and nothing is
// replayed onto it. The upstream request outlives the initiator while the
// fill is storing, so a client that disconnects does not cost the waiters
// their entry; it is cancelled once nobody needs its bytes.
//
// On success the stored header gains a strong ETag of the body's hex
// sha256 when the upstream sent none (§5.4), and the fill commits. It returns
// the entry as the store then holds it. A Commit error is returned beside
// whatever Get then shows (drift D5: the entry may be published even so),
// never taken as a rollback. Without an entry the error says whether the
// initiator was answered: errAssetUndelivered when nothing was written to
// it, errAssetBrokeOff when its streamed body broke off, errAssetNotStored
// otherwise.
func (e *Edge) runAssetFill(ctx context.Context, w http.ResponseWriter, r *http.Request, k assetcache.Key, origin string,
	judge func(code int, snap http.Header, reqTime, respTime time.Time) assetVerdict,
	send func(http.ResponseWriter, *http.Request), onHeader func(v assetVerdict, h http.Header)) (*assetcache.Entry, error) {
	st := e.assets.Load()
	upCtx, upCancel := context.WithCancel(context.WithValue(context.WithoutCancel(ctx), geoResultKey{}, geoip.Off()))
	defer upCancel()
	fw := &assetFillWriter{
		e: e, st: st, w: w, r: r, k: k, origin: origin, judge: judge, send: send,
		buffered: assetBuffered(r), head: r.Method == http.MethodHead,
		onHeader: onHeader, cancelUp: upCancel,
		hdr: http.Header{}, hash: sha256.New(), cl: -1, reqTime: st.clock(),
	}
	stopDeadline := context.AfterFunc(ctx, fw.abandon)
	defer stopDeadline()
	stopClient := context.AfterFunc(r.Context(), fw.clientLeft)
	defer stopClient()
	brokeOff := fw.dispatch(assetFillRequest(upCtx, r))
	return fw.finish(brokeOff)
}

// assetFillRequest is the allow-listed upstream request for a fill of r.
func assetFillRequest(ctx context.Context, r *http.Request) *http.Request {
	u := *r.URL
	u.User = nil
	u.Fragment, u.RawFragment = "", ""
	req := &http.Request{
		Method:     http.MethodGet,
		URL:        &u,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{},
		Body:       http.NoBody,
		Host:       r.Host,
		RemoteAddr: r.RemoteAddr,
		RequestURI: u.RequestURI(),
		TLS:        r.TLS,
	}
	// Sec-Fetch-Mode is the browser signal the probe-burst limit reads
	// (noteBurst): carried so a home that serves this fill as an ordinary
	// hop, because the assertion no longer verifies there, judges it as the
	// far edge would. It names how the browser fetches, not who asks.
	for _, name := range []string{"User-Agent", "Accept", "Sec-Fetch-Mode"} {
		if vs := r.Header.Values(name); len(vs) > 0 {
			req.Header[name] = append([]string(nil), vs...)
		}
	}
	req.Header.Set("Accept-Encoding", "identity")
	return req.WithContext(context.WithValue(ctx, assetFillKey{}, true))
}

// assetFillKey marks an asset fill's own request (assetFillRequest), for
// ForwardToLearnedHolder.
type assetFillKey struct{}

// assetFillWriter is the ResponseWriter a fill's upstream writes into. The
// handler runs on the request's own goroutine; abandon and clientLeft run
// on context callbacks, so the state they share is under mu.
type assetFillWriter struct {
	e        *Edge
	st       *assetState
	w        http.ResponseWriter // the initiator's writer
	r        *http.Request       // the initiating request
	k        assetcache.Key
	origin   string // the route a commit failure is logged for
	judge    func(code int, snap http.Header, reqTime, respTime time.Time) assetVerdict
	send     func(http.ResponseWriter, *http.Request)
	buffered bool
	head     bool
	onHeader func(assetVerdict, http.Header)
	cancelUp context.CancelFunc
	reqTime  time.Time

	hdr     http.Header // what the upstream handler writes into
	wrote   bool
	snap    http.Header // hdr as of the final status
	verdict assetVerdict
	// unstorable: the response itself cannot be stored (errAssetUnstorable).
	// The handler's goroutine only.
	unstorable bool
	cl         int64 // the declared Content-Length, -1 when none
	n          int64 // body bytes received
	hash       hash.Hash

	mu         sync.Mutex
	fill       *assetcache.Fill // nil when not storing (refused, abandoned, done)
	headerDone bool
	tee        bool // the initiator is being written the response
	abandoned  bool // the deadline came
	clientGone bool
	cancelled  bool // the upstream was cancelled because nobody needed it
}

func (fw *assetFillWriter) Header() http.Header { return fw.hdr }

// dispatch sends req upstream, reporting whether the handler broke off the
// body (httputil.ReverseProxy's ErrAbortHandler).
func (fw *assetFillWriter) dispatch(req *http.Request) (brokeOff bool) {
	defer func() {
		if p := recover(); p != nil {
			if p != http.ErrAbortHandler {
				panic(p)
			}
			brokeOff = true
		}
	}()
	fw.send(fw, req)
	return false
}

func (fw *assetFillWriter) WriteHeader(code int) {
	// 1xx blocks are not forwarded: the initiator may be buffered, and a
	// stored entry has none to replay.
	if code < 200 || fw.wrote {
		return
	}
	fw.wrote = true
	respTime := fw.st.clock()
	fw.snap = fw.hdr.Clone()
	v := fw.judge(code, fw.snap, fw.reqTime, respTime)
	fw.verdict = v
	fw.unstorable = !v.Store && !assetPassingStatus(code)
	if s := strings.TrimSpace(fw.snap.Get("Content-Length")); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
			fw.cl = n
		}
	}
	var fill *assetcache.Fill
	if v.Store {
		if f, err := fw.st.store.Reserve(fw.k, fw.cl); err == nil {
			fill = f
		}
	}
	fw.mu.Lock()
	if fill != nil && fw.abandoned {
		fill.Abort()
		fill = nil
	}
	fw.fill = fill
	fw.tee = !fw.buffered || fill == nil
	fw.headerDone = true
	tee := fw.tee
	fw.mu.Unlock()

	out := http.Header{}
	if tee {
		out = fw.w.Header()
	}
	for k, vs := range fw.snap {
		out[k] = append([]string(nil), vs...)
	}
	result := "bypass"
	if fill != nil {
		result = "miss"
	}
	out.Set(assetCacheHeader, result)
	if fw.onHeader != nil {
		fw.onHeader(v, out)
	}
	if tee {
		fw.w.WriteHeader(code)
	}
	fw.mu.Lock()
	fw.settleLocked()
	fw.mu.Unlock()
}

// assetPassingStatus reports a status that may be another one next time: the
// server errors, which are also how the edge's own proxy and the activator
// answer for an app they could not reach, and 429.
func assetPassingStatus(code int) bool {
	return code >= 500 || code == http.StatusTooManyRequests
}

func (fw *assetFillWriter) Write(p []byte) (int, error) {
	if !fw.wrote {
		fw.WriteHeader(http.StatusOK)
	}
	fw.n += int64(len(p))
	fw.mu.Lock()
	if fw.fill != nil {
		fw.hash.Write(p)
		if _, err := fw.fill.Write(p); err != nil {
			fw.unstorable = errors.Is(err, assetcache.ErrTooLarge)
			// Past the reservation or the body cap, or a disk error: the
			// rest is streamed and discarded.
			fw.fill.Abort()
			fw.fill = nil
		}
	}
	teeBody := fw.tee && !fw.head && !fw.clientGone
	fw.mu.Unlock()
	if teeBody {
		if _, err := fw.w.Write(p); err != nil {
			fw.clientLeft()
		}
	}
	fw.mu.Lock()
	fw.settleLocked()
	fw.mu.Unlock()
	return len(p), nil
}

func (fw *assetFillWriter) Flush() {
	fw.mu.Lock()
	live := fw.headerDone && fw.tee && !fw.head && !fw.clientGone
	fw.mu.Unlock()
	if live {
		_ = http.NewResponseController(fw.w).Flush()
	}
}

// abandon is the deadline: the fill stops caching and its reservation goes
// back now.
func (fw *assetFillWriter) abandon() {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.abandoned = true
	if fw.fill != nil {
		fw.fill.Abort()
		fw.fill = nil
	}
	fw.settleLocked()
}

// clientLeft is the initiator going away.
func (fw *assetFillWriter) clientLeft() {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.clientGone = true
	fw.settleLocked()
}

// settleLocked cancels the upstream request once nobody needs its bytes:
// no fill is storing them and no initiator is being, or could still be,
// teed them. Before the headers it waits unless the fill is abandoned and
// the initiator gone, because the verdict is not known yet. The caller
// holds mu.
func (fw *assetFillWriter) settleLocked() {
	if fw.cancelled {
		return
	}
	var needed bool
	if !fw.headerDone {
		needed = !fw.abandoned || !fw.clientGone
	} else {
		needed = fw.fill != nil || (fw.tee && !fw.head && !fw.clientGone)
	}
	if !needed {
		fw.cancelled = true
		fw.cancelUp()
	}
}

// finish runs once the upstream handler has returned: it hands any
// trailers to a teed initiator and commits or abandons the fill.
func (fw *assetFillWriter) finish(brokeOff bool) (*assetcache.Entry, error) {
	if !fw.wrote {
		if brokeOff {
			fw.mu.Lock()
			fw.headerDone = true
			fw.mu.Unlock()
			return nil, errAssetUndelivered
		}
		fw.WriteHeader(http.StatusOK)
	}
	trailers := assetTrailers(fw.snap, fw.hdr)

	fw.mu.Lock()
	defer fw.mu.Unlock()
	teeBody := fw.tee && !fw.head && !fw.clientGone
	if teeBody && len(trailers) > 0 {
		h := fw.w.Header()
		for k, vs := range trailers {
			if vs != nil && !isAppScrubVocabulary(strings.TrimPrefix(k, http.TrailerPrefix)) {
				h[k] = vs
			}
		}
	}
	notStored := func(cause error) (*assetcache.Entry, error) {
		if fw.unstorable {
			cause = errors.Join(cause, errAssetUnstorable)
		}
		switch {
		case !fw.tee:
			return nil, errors.Join(errAssetUndelivered, cause)
		case brokeOff && !fw.cancelled:
			return nil, errors.Join(errAssetBrokeOff, cause)
		case cause != nil:
			return nil, errors.Join(errAssetNotStored, cause)
		}
		return nil, errAssetNotStored
	}
	fill := fw.fill
	fw.fill = nil
	if fill == nil {
		return notStored(nil)
	}
	if vetoed := assetTrailerVeto(trailers); vetoed || brokeOff || (fw.cl >= 0 && fw.n != fw.cl) {
		fw.unstorable = vetoed
		fill.Abort()
		return notStored(nil)
	}
	hdr := assetStoredHeader(fw.snap)
	if hdr.Get("ETag") == "" {
		hdr.Set("ETag", `"`+hex.EncodeToString(fw.hash.Sum(nil))+`"`)
	}
	cerr := fill.Commit(assetcache.Meta{Header: hdr, Lifetime: fw.verdict.Lifetime, Expires: fw.verdict.Expires}, fw.verdict.Gzip)
	if cerr != nil {
		fw.unstorable = errors.Is(cerr, assetcache.ErrTooLarge) // its headers
		fill.Abort()                                            // a no-op once Commit has settled the fill; never a rollback
		fw.e.logThrottled("asset-commit "+fw.origin, fmt.Sprintf(
			"asset cache: storing %s%s for %s failed: %v", fw.k.Host, fw.k.Path, fw.origin, cerr))
	}
	ent, ok := fw.st.store.Get(fw.k)
	if !ok {
		return notStored(cerr)
	}
	return ent, cerr
}

// assetTrailers collects a response's trailers from the handler's header
// map once it has returned: every name the final headers announced in
// Trailer (present whether or not a value came) and every unannounced one
// under http.TrailerPrefix, the shapes assetTrailerVeto reads.
func assetTrailers(snap, final http.Header) http.Header {
	t := http.Header{}
	for _, v := range snap.Values("Trailer") {
		for _, name := range strings.Split(v, ",") {
			if name = http.CanonicalHeaderKey(strings.TrimSpace(name)); name != "" {
				t[name] = final[name]
			}
		}
	}
	for k, vs := range final {
		if strings.HasPrefix(k, http.TrailerPrefix) {
			t[k] = vs
		}
	}
	return t
}

// clientScrubVocabulary is the client boundary's one header list: names the
// platform sets or reads, never the app's to send a visitor. The asset
// cache's fill, acknowledgement and expiry headers and Carlos-Cache (§5.3),
// and the page cache's marker, Carlos-Page-Cache (page cache design §4.1),
// which this edge reads (takePageMark) and never passes on. Every scrub
// iterates this list or appScrubVocabulary, keeping only what an explicit
// keep set names (stripVocabularyExcept); none keeps a list of its own. A new
// entry is scrubbed everywhere at once, and scrub_guard_test.go fails on a
// scrub that names one by itself.
var clientScrubVocabulary = []string{assetFillHeader, assetAckHeader, assetExpiresHeader, assetCacheHeader, pageCacheHeader}

// appScrubVocabulary is what an app may never say: the list above and
// Carlos-Image, which a home edge sets on the images it resizes and a far
// edge passes on (edge image resize spec §6). So the final headers of a
// backhauled response are the one place that keeps to the shorter list
// (scrubBackhaulResponse). An edge never says Carlos-Image in a trailer or a
// 1xx, so it comes off those everywhere.
var appScrubVocabulary = append(slices.Clone(clientScrubVocabulary), imageHeader)

// isAppScrubVocabulary reports whether name is one of appScrubVocabulary.
func isAppScrubVocabulary(name string) bool {
	for _, v := range appScrubVocabulary {
		if strings.EqualFold(strings.TrimSpace(name), v) {
			return true
		}
	}
	return false
}

// stripVocabularyExcept deletes every entry of vocabulary, one of the two
// lists above, from h except those keep names.
func stripVocabularyExcept(h http.Header, vocabulary []string, keep map[string]bool) {
	for _, v := range vocabulary {
		if !keep[v] {
			h.Del(v)
		}
	}
}

// backhaulFillKeep is what a far edge's own fill keeps on the home's
// response for fillFromHome: the acknowledgement and the expiry.
var backhaulFillKeep = map[string]bool{assetAckHeader: true, assetExpiresHeader: true}

// fillVocabularyKeep is what stripAssetFillVocabulary keeps: Carlos-Cache,
// which this edge set.
var fillVocabularyKeep = map[string]bool{assetCacheHeader: true}

// stripAssetResponseHeaders deletes the app scrub vocabulary from an app's
// response headers, or from any 1xx.
func stripAssetResponseHeaders(h http.Header) {
	stripVocabularyExcept(h, appScrubVocabulary, nil)
}

// stripAssetTrailers keeps the app scrub vocabulary out of a response's
// trailers, announced or not. A ModifyResponse hook sees only the announced
// names (keys of resp.Trailer without values), from which
// httputil.ReverseProxy builds the Trailer header it sends on; the values,
// and any unannounced trailer, land in resp.Trailer at EOF, and the proxy
// copies them out after closing the body. So the names go now and the
// values when the body closes. A 101 keeps its body untouched: httputil
// needs it to be the raw connection.
func stripAssetTrailers(resp *http.Response) {
	stripVocabularyExcept(resp.Trailer, appScrubVocabulary, nil)
	if resp.StatusCode == http.StatusSwitchingProtocols || resp.Body == nil {
		return
	}
	resp.Body = &trailerCookieBody{ReadCloser: resp.Body, close: func() {
		stripVocabularyExcept(resp.Trailer, appScrubVocabulary, nil)
	}}
}

// ---- serving on a box without the route (§5.1, §5.3, §8) -------------------

// farAssetCatch is the catch decision on a box with no local route row for
// host (§5.1): armed, GET or HEAD and not an upgrade, neither a verified hop
// nor a door caller (both keep their own paths), the home map's published
// answer for host (AssetsFor: an exact key, the first hosts read done, and
// the authority time within the hour and at most five minutes ahead, drift
// D2 and D13), a path under one of its prefixes, the exact home the answer
// came from, and a mirrored mesh key to sign with. The canonical-path check
// comes later: a request that fails it is still under a prefix, and is
// answered bypass.
func (e *Edge) farAssetCatch(r *http.Request, host string) (a HostAssets, eip, box string, key []byte, ok bool) {
	st := e.assets.Load()
	if st == nil || st.store == nil {
		return HostAssets{}, "", "", nil, false
	}
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || isUpgradeRequest(r) {
		return HostAssets{}, "", "", nil, false
	}
	// Door traffic (doorOriginated: this box's door, a verified hop door or
	// the arrival mark, one-platform P15) and every verified hop are
	// backhauled plainly, never caught.
	if doorOriginated(r) || hopVerified(r.Context()) {
		return HostAssets{}, "", "", nil, false
	}
	// The visitor's country (geoanswer.go) is the home's answer, made from
	// this edge's lookup carried on the hop, and never an asset, whatever
	// prefix the app declared: a fill would drop the answer (runAssetFill
	// sends geo off) and a stored copy would serve one visitor's country to
	// the next.
	if isGeoPath(r.URL.Path) {
		return HostAssets{}, "", "", nil, false
	}
	// Image resizing is the home's too: only it knows whether a request is
	// allowed, and its refusals must reach the visitor as they are.
	if strings.HasPrefix(r.URL.Path, imageurl.Prefix) {
		return HostAssets{}, "", "", nil, false
	}
	m := e.homes.Load()
	a, ok = m.AssetsFor(host, st.clock())
	if !ok || !assetPrefixMatch(a.Paths, r.URL.Path) {
		return HostAssets{}, "", "", nil, false
	}
	if eip, box, ok = m.ExactHome(host); !ok {
		return HostAssets{}, "", "", nil, false
	}
	if key = signingKey(m.meshKeys()); len(key) == 0 {
		return HostAssets{}, "", "", nil, false
	}
	return a, eip, box, key, true
}

// AssetOwners is the (account, app) of every host this edge's far asset
// catch can serve: the published asset blocks in the home map, one route per
// app (its first host), carrying Host, Account, App and Kind "instance" as
// the catch's synthetic route does. The home map holds only other boxes'
// hosts, so these are apps this edge serves without a local route. The
// host's telemetry pass resolves their settings beside its routes', so an
// edge serving only an app's declared assets knows its record-only switch.
// Nil while the cache is not armed, when the catch serves nothing.
//
// Freshness is not checked: a block that is stale now may be fresh again
// after the next publish, and the switch should already be there when it is.
//
// The edge-rules pass covers them too (#1689): on an armed edge the catch
// serves an owner from its store only once the registry holds that app's
// app_edge_rules row, keyed (release.RouteAccount(route), route.App) as a
// routed app's is, and only while that row is confirmed and empty
// (deferredDeliveryAllowed);
// otherwise it forwards to the home.
func (e *Edge) AssetOwners() []registry.Route {
	if st := e.assets.Load(); st == nil || st.store == nil {
		return nil
	}
	m := e.homes.Load()
	if m == nil || m.self == "" {
		return nil
	}
	snap := m.snapshot()
	hosts := make([]string, 0, len(snap.hosts))
	for h := range snap.hosts {
		hosts = append(hosts, h)
	}
	slices.Sort(hosts)
	var out []registry.Route
	seen := map[string]bool{}
	for _, host := range hosts {
		h := snap.hosts[host]
		if !h.dial || h.account == "" || h.app == "" || h.assets == nil || h.assets.Gen == "" || len(h.assets.Paths) == 0 {
			continue
		}
		key := h.account + "/" + h.app
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, registry.Route{Host: host, Account: h.account, App: h.app, Kind: "instance"})
	}
	return out
}

// serveAssetFar is the far catch (§5.1, §5.3): called on both forwarding
// paths, the exact-remote precedence branch and the lookup-miss branch, just
// before the backhaul each would make. It reports whether it answered; false
// leaves the request to that backhaul exactly as before.
//
// A hit is answered from this box's store. A miss leads or joins a flight;
// the leader asks the home box for a signed fill over the backhaul
// (fillFromHome) under a backhaul slot (backhaulAcquire with the initiating
// client's fair-share key, drift D10), and answers its client from that fill
// by Task 5's initiating-request rule. A waiter whose flight stored nothing,
// a non-canonical path and an initiator the fill could not answer are
// forwarded as an ordinary backhaul and answered bypass.
//
// Usage (§8): this edge meters what it delivers itself (hits, and every
// response carrying a valid acknowledgement of its own assertion, storable
// or not) once, under the published owner. A response the home did not
// acknowledge was metered by the home, and is not metered here. The rate
// limit applies at the home, which the fill reaches as a hop (D7); the
// owner's account throttle applies here, to every delivery this edge answers
// itself, with a synthetic instance route (D8).
//
// Protection (edge request protection, internal/edgeguard): every request
// this catch keeps first meets the hard and probe checks under this box's
// mode, before the store is read, exactly as a request the home serves meets
// them in ServeHTTP. A block is answered with the block page; a match it
// answers itself is recorded as a Match under the synthetic route.
func (e *Edge) serveAssetFar(w http.ResponseWriter, r *http.Request, host string) bool {
	// A marked request (edge-held streams spec §3.8) is not an asset
	// request: it goes on to the backhaul and the home edge's
	// classification, marker and all.
	if markedRequest(r) {
		return false
	}
	a, eip, box, key, ok := e.farAssetCatch(r, host)
	if !ok {
		return false
	}
	rt := registry.Route{Host: host, Account: a.Account, App: a.App, Kind: "instance"}
	// The edge-rules invariant (#1689 R3 I1), the first step for an owner:
	// only an owner with confirmed, empty rules is served here. Any other
	// goes on to the home, which enforces them, as an ordinary backhaul: no
	// guard, no metering, no store read and no Range handling on this box.
	// A stored entry outlives a rules change (its key's generation does not
	// move), so every delivery after a wait asks again: a joined waiter,
	// and a buffered fill leader (leadAssetFill's farOwner).
	if !e.deferredDeliveryAllowed(rt, true) {
		return false
	}
	// The regional test hook (regional.go): the far catch has taken the
	// request, so a fill or a forward to the home may follow.
	observeRegional("asset-fill", host)
	forward := func() { e.farForward(w, r, host) }
	if !canonicalAssetPath(r.URL) {
		forward()
		return true
	}
	st := e.assets.Load()
	// The instance the per-instance usage family counts this delivery
	// under (instance usage spec §4): the block's primary only when it is
	// the request host itself. An alias, or a block from an older publisher
	// with no primary, is the app's but no one instance's: the block is up
	// to an hour old, and a domain moved within that hour must not be
	// charged to the instance it left. The old rows still key by host.
	var instance string
	if a.Primary == host {
		instance = host
	}
	var n int64
	cw := &countingWriter{ResponseWriter: w, n: &n}
	var billed, acked, reforwarded bool
	var out *outcome
	// reached is set once a hop for this request (a fill, a forward) has
	// written its headers to the home: from then on the home has the request
	// to judge and record. Set from the transport (httptrace), which may run
	// on another goroutine.
	var reached atomic.Bool
	// hopped is set once an ordinary hop for this request (a forward, not a
	// fill) has written its headers to the home. That hop carries the
	// visitor's own headers, so the home counts the request toward the
	// probe-burst limit, and this edge does not.
	var hopped atomic.Bool
	defer func() {
		if billed || (acked && !reforwarded) {
			if m := e.usageMeter.Load(); m != nil {
				m.Record(rt, instance, 1, n, false)
			}
		}
		// Every answer this edge wrote itself is recorded here when a rule
		// matched it, as ServeHTTP's observer defer records a matched
		// request it serves: a hit, the block page, a throttle refusal, and
		// any answer written without reaching the home (a backhaul refusal,
		// the no-key 503, a failed dial's 502). A request a hop delivered
		// to the home is the home's to judge and record, as for any
		// backhauled request (ordinary-backhaul parity). The protection count
		// follows the same rule, matched or not: one for every request this
		// edge answered itself, none for one the home has to count.
		if out != nil && out.guard != nil && (billed || !reached.Load()) {
			if out.guard.verdict != nil {
				e.observeRecords(rt, false, r, cw, out)
			}
			e.observeGuardCount(rt, out)
		}
		// The probe-burst count has its own owner rule, which follows the
		// acknowledgement as metering does. This edge counts every request
		// it guarded that reached the home only as an acknowledged fill, or
		// not at all: the home skips exactly the fills it acknowledges, and
		// a fill rebuilt the headers it would judge. A fill the home did not
		// acknowledge (an assertion that no longer verifies there, say after
		// a generation change) went on as an ordinary hop the home counted,
		// and so did any ordinary hop. Each visitor response counts once.
		// Counting never refuses here.
		if out != nil && out.guard != nil && !hopped.Load() && (!reached.Load() || acked) {
			e.noteBurst(rt, r, cw.status, out)
		}
	}()
	// The hard and probe checks, as ServeHTTP runs them for a request this
	// box is the first to see, before anything is answered from the store or
	// filled: a stored body is never served to a probe the home would refuse.
	// farAssetCatch has already excluded door callers and verified hops. A
	// block is billed and recorded like any answer.
	if e.guard != guardOff && !fromTunnel(r.Context()) {
		r, out = withOutcome(r)
		// The owner's record-only switch reaches this edge through
		// AssetOwners, since it has no route for the app.
		out.guard = e.newGuardState(rt)
		if hit, matched := edgeguard.Check(r.URL.Path, r.URL.RawQuery); matched && guardDecide(cw, r, hit) {
			billed = true
			return true
		}
		// Every hop below inherits r's context (a fill's request keeps its
		// values), so this sees the first one that reaches the home.
		r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
			WroteHeaders: func() { reached.Store(true) },
		}))
	}
	// From here on a forward writes through cw, so a refusal it writes
	// itself is recorded with its status; it bills nothing (billed is not
	// set on a forward).
	forward = func() {
		fr := r
		if out != nil && out.guard != nil {
			fr = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
				WroteHeaders: func() { hopped.Store(true) },
			}))
		}
		e.farForward(cw, fr, host)
	}
	var judged, admitted bool
	throttle := func() bool {
		if !judged {
			judged = true
			admitted = e.planThrottleAdmit(cw, r, upstream{route: rt})
			billed = !admitted
		}
		return admitted
	}
	hit := func(ent *assetcache.Entry) bool {
		if !throttle() {
			return true
		}
		if serveAssetEntry(cw, r, ent, st.clock(), "hit") == nil {
			billed = true
			return true
		}
		return false
	}
	k := assetKey(a, host, r.URL)
	if ent, ok := st.store.Get(k); ok && hit(ent) {
		return true
	}
	leader, wait, done := st.flight.join(k.ID())
	if !leader {
		// The invariant again, as at the start (#1689 R3 I1): rules
		// published while this request waited send it to the home, never
		// to the entry the leader stored.
		if ent, ok := wait(r.Context()); ok && e.deferredDeliveryAllowed(rt, true) && hit(ent) {
			return true
		}
		forward()
		return true
	}
	if !throttle() {
		done(nil)
		return true
	}
	assertion := signAssetFill(key, assetFillClaims{
		Host: host, PathQuery: assetPathQuery(r.URL), Account: a.Account, App: a.App, Gen: a.Gen,
	}, time.Now())
	if assertion == "" {
		done(nil)
		forward()
		return true
	}
	releaseSlot, ok := e.backhaulAdmit(cw, r, eip, box)
	if !ok {
		done(nil)
		return true
	}
	e.leadAssetFill(cw, r, nil, &rt, done, func(ctx context.Context, onHeader func(assetVerdict, http.Header)) (*assetcache.Entry, error) {
		// The slot is held for the fill's whole exchange with the home, and
		// given back before any re-forward takes its own.
		defer releaseSlot()
		return e.fillFromHome(ctx, cw, r, k, host, eip, box, key, assertion, &acked, onHeader)
	}, func(_ assetVerdict, h http.Header) { stripAssetFillVocabulary(h) }, func() {
		reforwarded = true
		forward()
	})
	return true
}

// fillFromHome is a far edge's fill of k from the home box at eip (§5.3): the
// allow-listed request (assetFillRequest, so no cookie and no credentials)
// sent over the backhaul as a signed hop carrying X-Carlos-Asset-Fill. The
// response is storable only when it carries a valid acknowledgement of that
// assertion with a non-zero X-Carlos-Asset-Expires, and passes this edge's
// own header-time admission too; the entry then expires at the home's
// absolute expiry, unchanged (never recomputed from this edge's clock), so a
// copy of a nearly expired home entry expires when the home's does. acked is
// set when the acknowledgement verifies, storable or not: the caller meters
// exactly those responses. The rest (body size, reservation, trailer veto,
// fallback ETag, the initiating-request rule) is runAssetFill's, as for a
// fill from the app.
func (e *Edge) fillFromHome(ctx context.Context, w http.ResponseWriter, r *http.Request, k assetcache.Key, host, eip, box string,
	key []byte, assertion string, acked *bool, onHeader func(assetVerdict, http.Header)) (*assetcache.Entry, error) {
	judge := func(code int, snap http.Header, reqTime, respTime time.Time) assetVerdict {
		exp, ok := assetAcknowledged(snap, key, assertion)
		if !ok {
			return assetRefuse("unacknowledged")
		}
		*acked = true
		if exp == 0 {
			return assetRefuse("home-refused")
		}
		v := assetAdmit(code, snap, reqTime, respTime, true)
		if !v.Store {
			return v
		}
		v.Expires = time.Unix(exp, 0)
		// Already expired here, or further out than the lifetime the
		// response itself declares (plus the hop's clock window): served,
		// not stored.
		if !v.Expires.After(respTime) || v.Expires.After(respTime.Add(v.Lifetime+hopSkew)) {
			return assetRefuse("expiry")
		}
		return v
	}
	send := func(w http.ResponseWriter, req *http.Request) {
		req.Header.Set(assetFillHeader, assertion)
		backhaulProxy(host, eip, box, signHop(key, host, time.Now()), "", true, e.backhaulTransport(eip), e.logThrottled).ServeHTTP(w, req)
	}
	return e.runAssetFill(ctx, w, r, k, host, judge, send, onHeader)
}

// assetAcknowledged reads a home's acknowledgement of assertion from response
// headers h: exactly one X-Carlos-Asset-Expires, a non-negative decimal, and
// exactly one X-Carlos-Asset-Fill-Ack that verifies under key for both.
func assetAcknowledged(h http.Header, key []byte, assertion string) (expires int64, ok bool) {
	exps, acks := h.Values(assetExpiresHeader), h.Values(assetAckHeader)
	if len(exps) != 1 || len(acks) != 1 {
		return 0, false
	}
	exp, err := strconv.ParseInt(strings.TrimSpace(exps[0]), 10, 64)
	if err != nil || exp < 0 || !verifyAssetAck(key, assertion, exp, strings.TrimSpace(acks[0])) {
		return 0, false
	}
	return exp, true
}

// farForward is the far catch's uncached fallback: the ordinary backhaul,
// answered Carlos-Cache: bypass. The owner and destination are resolved together
// again so a refresh cannot label an old box's holder hint with a new owner.
// If the home or mesh key went away after farAssetCatch read it, the client
// is told to come back shortly rather than given an answer for a host this
// box does not serve. The backhaul itself keeps the asset vocabulary off the response
// (scrubBackhaulResponse, assetInformationalScrub).
func (e *Edge) farForward(w http.ResponseWriter, r *http.Request, host string) {
	if !e.backhaul(&assetResultWriter{ResponseWriter: w, result: "bypass"}, r, host) {
		Unavailable(w, "far-forward-busy", "temporarily busy", 2)
	}
}

// stripAssetFillVocabulary deletes the app scrub vocabulary from a far
// fill's header map about to be written to the client, once fillFromHome
// has read the acknowledgement and expiry (backhaulProxy keeps them on a
// fill's response for exactly that). Carlos-Cache, set by this edge, stays
// (fillVocabularyKeep).
func stripAssetFillVocabulary(h http.Header) {
	stripVocabularyExcept(h, appScrubVocabulary, fillVocabularyKeep)
}

// scrubBackhaulResponse is the client boundary of every backhauled response
// (backhaulProxy's ModifyResponse): the client scrub vocabulary comes off
// its headers and its trailers, announced or not, whatever version the home
// box runs, so an app's own values never reach a client through a hop
// (design §5.3), Carlos-Page-Cache from an older home among them.
// Carlos-Cache goes too: the far edge sets its own on what it catches.
// Carlos-Image stays on the headers: the home took its app's own off, so this
// one is the home's (appScrubVocabulary). A home on a release from before the
// header does not, and passes its app's claim about its own response. A far
// edge's own fill (assetFill) keeps the acknowledgement and expiry headers
// (backhaulFillKeep) for fillFromHome, which verifies and then deletes them.
func scrubBackhaulResponse(resp *http.Response, assetFill bool) {
	var keep map[string]bool
	if assetFill {
		keep = backhaulFillKeep
	}
	stripVocabularyExcept(resp.Header, clientScrubVocabulary, keep)
	stripAssetTrailers(resp)
}

// assetInformationalScrub is the client boundary for a backhaul's 1xx
// responses, which httputil.ReverseProxy writes from its trace callback,
// past ModifyResponse: the asset vocabulary comes off each one. Final
// responses pass untouched (scrubBackhaulResponse has done them). Unwrap
// keeps flushing and an upgrade's hijack working through it.
type assetInformationalScrub struct{ http.ResponseWriter }

func (s assetInformationalScrub) WriteHeader(code int) {
	if code < 200 {
		stripAssetResponseHeaders(s.Header())
		// Nor the platform's answer headers (responseModifier's rule): the
		// platform never sends one on a 1xx.
		dropPlatformAnswerHeaders(s.Header())
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s assetInformationalScrub) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// assetScrubbedProxy is a tenant route's reverse proxy as Reload installs it:
// every writer it is handed is wrapped in assetInformationalScrub, so an
// app's 1xx loses the asset vocabulary on an uncaught local request as on a
// backhaul. httputil.ReverseProxy flushes and hijacks through
// http.ResponseController, which reaches the real writer through Unwrap, so
// streaming and upgrades are unchanged.
type assetScrubbedProxy struct{ proxy *httputil.ReverseProxy }

func (p assetScrubbedProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.proxy.ServeHTTP(assetInformationalScrub{w}, r)
}
