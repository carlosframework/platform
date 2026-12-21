package edge

import (
	"container/list"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
)

const backhaulHolderTTL = 10 * time.Minute
const backhaulHolderLimit = 50_000

// backhaulOwner is the identity ResolveNameAuthority requires for a substitute.
// Stamps and serving sequences choose a replica within that identity.
type backhaulOwner struct {
	name                     string
	class                    edgesfile.NameClass
	account, app, targetHost string
}

func backhaulOwnerOf(c edgesfile.NameClaim) backhaulOwner {
	return backhaulOwner{c.Name, c.Class, c.Account, c.App, c.TargetHost}
}

func (o backhaulOwner) matches(other backhaulOwner) bool {
	return o.account != "" && o.app != "" && o == other
}

type backhaulHolderEntry struct {
	host, ref string
	owner     backhaulOwner
	until     time.Time
}

type backhaulHolderCache struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
	// drained is every ref whose drained publication this edge has folded
	// (dropRef) and no later publication has cleared (allowRef): nothing
	// naming it is remembered or followed (branch review r1, Astra B1.2).
	drained map[string]bool
}

func (c *backhaulHolderCache) get(host string, owner backhaulOwner, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.entries[host]
	if el == nil {
		return ""
	}
	entry := el.Value.(backhaulHolderEntry)
	if !now.Before(entry.until) {
		delete(c.entries, host)
		c.order.Remove(el)
		return ""
	}
	if !owner.matches(entry.owner) {
		return ""
	}
	return entry.ref
}

func (c *backhaulHolderCache) remember(host, ref string, owner backhaulOwner, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drained[ref] {
		return false
	}
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	entry := backhaulHolderEntry{host: host, ref: ref, owner: owner, until: now.Add(backhaulHolderTTL)}
	if el := c.entries[host]; el != nil {
		old := el.Value.(backhaulHolderEntry)
		changed := old.ref != ref || old.owner != owner
		el.Value = entry
		c.order.MoveToBack(el)
		return changed
	}
	if len(c.entries) >= backhaulHolderLimit {
		el := c.order.Front()
		delete(c.entries, el.Value.(backhaulHolderEntry).host)
		c.order.Remove(el)
	}
	c.entries[host] = c.order.PushBack(entry)
	return true
}

func (c *backhaulHolderCache) drop(host, ref string, owner backhaulOwner) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.entries[host]; el != nil && el.Value.(backhaulHolderEntry).ref == ref && el.Value.(backhaulHolderEntry).owner == owner {
		delete(c.entries, host)
		c.order.Remove(el)
		return true
	}
	return false
}

// isDrained is whether ref is refused as a holder: its drained
// publication is folded here and not cleared since.
func (c *backhaulHolderCache) isDrained(ref string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.drained[ref]
}

// allowRef ends dropRef's refusal of ref.
func (c *backhaulHolderCache) allowRef(ref string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.drained, ref)
}

// dropRef forgets every entry naming ref (it published drained, §25.4
// step 4), refuses ref from now until allowRef, so a delayed holder
// answer naming ref neither installs nor is followed, and reports how many
// entries went.
func (c *backhaulHolderCache) dropRef(ref string) int {
	if ref == "" {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drained == nil {
		c.drained = make(map[string]bool)
	}
	c.drained[ref] = true
	n := 0
	for host, el := range c.entries {
		if el.Value.(backhaulHolderEntry).ref == ref {
			delete(c.entries, host)
			c.order.Remove(el)
			n++
		}
	}
	return n
}

func (e *Edge) dropBackhaulHolder(host, ref, reason string, owner backhaulOwner) {
	if e.backhaulHolders.drop(host, ref, owner) {
		e.logThrottled("backhaul-holder-drop "+ref, fmt.Sprintf("backhaul holder dropped for %s: %s (%s)", host, ref, reason))
	}
}

// backhaulTarget is the initial choice for this request. Every cache hit is
// bound to the checked owner and validated against the destination view.
func (e *Edge) backhaulTarget(host, dial, box string, owner backhaulOwner) (string, string) {
	now := time.Now()
	if ref := e.backhaulHolders.get(host, owner, now); ref != "" {
		if addr, ok := e.homes.Load().boxInRegionView(ref, box, now); ok {
			dial, box = addr, ref
		} else {
			e.dropBackhaulHolder(host, ref, "left region view", owner)
		}
	}
	if m := e.homes.Load(); m.backhaulSuspect(box, now) {
		if addr, ref, ok := m.backhaulAlternative(host, box, owner, now); ok {
			return addr, ref
		}
	}
	return dial, box
}

var errBackhaulHolder = errors.New("backhaul holder follow")

// backhaulHolderTransport consumes a followed refusal before the proxy can
// copy its status, headers or body. The normal proxy still owns every other
// response, including upgrades and the second attempt's refusal.
type backhaulHolderTransport struct {
	http.RoundTripper
	response func(*http.Response) error
}

func (t backhaulHolderTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if err := t.response(resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// backhaulAttempt is one attempt of a backhauled request, and spends one
// of r's attempts (nextForwardAttempt, replay.go): a §6.5 holder follow, a
// connect fallback and a handover follow (§25.5) are the second and last.
// On the first, a bodyless request is marked replayable: there is nothing
// to copy, and a receiver honours the mark only for a host it is moving
// (ruling 2026-11-09: no per-host HA mark crosses regions). A request
// with a body is never copied here, never marked, and streams as it
// always has; it gets today's answer from a draining box (§25.8). whole
// is the (empty) copy on the second attempt.
//
// wireHost is what the hop is signed for and sent as (hopTo); routeHost is
// the route it is for, and keys every holder, alternative and handover
// decision (backhaulRouteTo). They are one name except on a path hop.
func (e *Edge) backhaulAttempt(w http.ResponseWriter, r *http.Request, wireHost, routeHost, dial, box string, key []byte, owner backhaulOwner, whole *wholeBody) {
	n, ok := nextForwardAttempt(r)
	if !ok {
		// I4: never a third attempt.
		e.logThrottled("backhaul-error "+box, fmt.Sprintf("backhaul %s to %s: no attempt left", hopName(wireHost, routeHost), box))
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	var reserved func()
	if n == 1 && !e.queueDisabled && wireHost == routeHost && owner.account != "" && owner.app != "" && queueableRead(r) {
		r, key, reserved, ok = e.admitRead(w, r, routeHost, dial, box, owner, key)
		if !ok {
			return
		}
	}
	retry := n < maxForwardAttempts
	if n == 1 && whole == nil && r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
		// HTTP/2 supplies a body object even when the request has none.
		whole = &wholeBody{}
	}
	original := r
	marked := false
	if whole != nil {
		marked = n == 1
		r = whole.request(original, marked)
	}
	var nextDial, nextRef, nextReason string
	// Only connection failures disprove a hint. A canceled client or an
	// error after connecting says nothing about which box holds the lease.
	// connected follows the last acquisition only: a GET the transport
	// moved off a pooled connection the far end closed, onto a fresh dial
	// that failed, never connected (backhaul_hold.go, withGotConn).
	// nameRefused is a handshake the box answered by refusing this name
	// (tlsNameRefusal): it disproves the hint for this host, but says
	// nothing about the box, which is not marked suspect for it.
	var connectFailed, connected, nameRefused atomic.Bool
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		GetConn: func(string) { connected.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		ConnectDone: func(_, _ string, err error) {
			if err != nil {
				connectFailed.Store(true)
			}
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			switch {
			case err == nil:
			case tlsNameRefusal(err):
				nameRefused.Store(true)
			default:
				connectFailed.Store(true)
			}
		},
	}))
	// The sender hold (backhaul_hold.go): a refused destination is dialled
	// again within this attempt, unless another eligible box could take
	// the request (onError's connect fallback, on a first attempt only).
	hasAlternative := func() bool {
		if !retry {
			return false
		}
		_, _, ok := e.homes.Load().backhaulAlternative(routeHost, box, owner, time.Now())
		return ok
	}
	tr := backhaulHolderTransport{RoundTripper: e.heldBackhaul(dial, e.backhaulTransport(dial), hasAlternative), response: func(resp *http.Response) error {
		// A handover answer is the platform's, to this hop only: never
		// relayed to the client.
		handover := resp.Header.Get(HandoverHeader)
		resp.Header.Del(HandoverHeader)
		if resp.StatusCode != http.StatusServiceUnavailable {
			return nil
		}
		ref := resp.Header.Get(holderHeader)
		if ref != box {
			e.dropBackhaulHolder(routeHost, box, "holder refusal", owner)
		}
		if handover != "" {
			// §25.5: followed only on a marked first attempt (H2, H3), to a
			// ref in the destination's region view with the checked owner's
			// name authority. Anything else is today's answer, with neither
			// the §6.5 follow nor the holder learned from it.
			if !marked || !retry {
				return nil
			}
			hRef, _, ok := ParseHandover(handover)
			if !ok || e.backhaulHolders.isDrained(hRef) {
				return nil
			}
			now := time.Now()
			addr, ok := e.homes.Load().handoverAlternative(routeHost, hRef, box, owner, now)
			if !ok {
				return nil
			}
			if e.backhaulHolders.remember(routeHost, hRef, owner, now) {
				e.logThrottled("backhaul-holder-learn "+hRef, fmt.Sprintf("backhaul holder learned for %s: %s", routeHost, hRef))
			}
			nextDial, nextRef, nextReason = addr, hRef, "handover"
			return errBackhaulHolder
		}
		if ref == "" || ref == "none" || ref == box || e.backhaulHolders.isDrained(ref) {
			return nil
		}
		now := time.Now()
		addr, ok := e.homes.Load().boxInRegionView(ref, box, now)
		if !ok {
			return nil
		}
		if e.backhaulHolders.remember(routeHost, ref, owner, now) {
			e.logThrottled("backhaul-holder-learn "+ref, fmt.Sprintf("backhaul holder learned for %s: %s", routeHost, ref))
		}
		// HTTP/2 supplies a body object even when the request has no body.
		noBody := r.ContentLength == 0 && len(r.TransferEncoding) == 0
		if retry && noBody && (r.Method == http.MethodGet || r.Method == http.MethodHead || isUpgradeRequest(r)) {
			nextDial, nextRef, nextReason = addr, ref, "holder"
			return errBackhaulHolder
		}
		return nil
	}}
	// A streamed body is watched for its end (watchBody, below).
	var streamed *streamedBody
	onError := func(w http.ResponseWriter, _ *http.Request, err error) {
		if errors.Is(err, errBackhaulHolder) {
			return
		}
		var dialErr *forwardConnectError
		boxFailed := connectFailed.Load() || errors.As(err, &dialErr)
		if !connected.Load() && (boxFailed || nameRefused.Load()) && r.Context().Err() == nil {
			e.dropBackhaulHolder(routeHost, box, "connect failure", owner)
			m := e.homes.Load()
			now := time.Now()
			if boxFailed {
				m.markBackhaulSuspect(box, now)
			}
			if retry {
				if addr, ref, ok := m.backhaulAlternative(routeHost, box, owner, now); ok {
					nextDial, nextRef, nextReason = addr, ref, "connect fallback"
					return
				}
			}
		}
		e.logThrottled("backhaul-error "+box, fmt.Sprintf("backhaul %s to %s (%s): %v", hopName(wireHost, routeHost), box, dial, err))
		var unreachable *backhaulUnreachableError
		if !errors.As(err, &unreachable) {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		// The hold gave up (hub HA spec §3.5): a retryable 503. None of a
		// streamed body was read, and the client may never send it, so
		// finishEarlyAnswer, below, flushes the answer and discards the
		// body for at most exitLingerBound before the handler returns.
		if streamed != nil && !streamed.done.Load() {
			if r.ProtoMajor == 1 {
				w.Header().Set("Connection", "close")
			}
			streamed.closing.Store(true)
		}
		Unavailable(w, "backhaul-unreachable", "This service is unavailable. Try again later.", 5)
	}
	// A streamed body is watched for its end: an upstream that answers
	// and closes before it has all gone (a draining box's at-once
	// refusal) also closes the client connection (closeAfterEarlyAnswer).
	var onResponse func(*http.Response)
	if whole == nil {
		r, streamed = watchBody(r)
		if streamed != nil {
			onResponse = func(resp *http.Response) { closeAfterEarlyAnswer(w, r, streamed, resp) }
		}
	}
	e.hopWithSlot(w, r, wireHost, dial, box, key, "backhaul", tr, onError, onResponse, reserved)
	finishEarlyAnswer(w, streamed)
	// The refused hop releases its capacity slot before the holder starts a
	// response that may stream or remain upgraded indefinitely.
	if nextRef != "" {
		e.logThrottled("backhaul-retry "+nextRef, fmt.Sprintf("backhaul %s for %s: %s to %s", nextReason, hopName(wireHost, routeHost), box, nextRef))
		// First attempt plus one retry, at most two attempts total. A connect
		// fallback, a §6.5 holder follow and a handover follow spend the
		// same budget (nextForwardAttempt). Start with the original context
		// so trace callbacks cannot accumulate; a marked bodyless request
		// goes again unmarked.
		e.backhaulAttempt(w, original, wireHost, routeHost, nextDial, nextRef, key, owner, whole)
	}
}
