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

func (e *Edge) backhaulAttempt(w http.ResponseWriter, r *http.Request, host, dial, box string, key []byte, owner backhaulOwner, retry bool) {
	var nextDial, nextRef, nextReason string
	// Only connection failures disprove a hint. A canceled client or an
	// error after connecting says nothing about which box holds the lease.
	var connectFailed, connected atomic.Bool
	original := r
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		ConnectDone: func(_, _ string, err error) {
			if err != nil {
				connectFailed.Store(true)
			}
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err != nil {
				connectFailed.Store(true)
			}
		},
	}))
	tr := backhaulHolderTransport{RoundTripper: e.backhaulTransport(dial), response: func(resp *http.Response) error {
		if resp.StatusCode != http.StatusServiceUnavailable {
			return nil
		}
		ref := resp.Header.Get(holderHeader)
		if ref != box {
			e.dropBackhaulHolder(host, box, "holder refusal", owner)
		}
		if ref == "" || ref == "none" || ref == box {
			return nil
		}
		now := time.Now()
		addr, ok := e.homes.Load().boxInRegionView(ref, box, now)
		if !ok {
			return nil
		}
		if e.backhaulHolders.remember(host, ref, owner, now) {
			e.logThrottled("backhaul-holder-learn "+ref, fmt.Sprintf("backhaul holder learned for %s: %s", host, ref))
		}
		// HTTP/2 supplies a body object even when the request has no body.
		noBody := r.ContentLength == 0 && len(r.TransferEncoding) == 0
		if retry && noBody && (r.Method == http.MethodGet || r.Method == http.MethodHead || isUpgradeRequest(r)) {
			nextDial, nextRef, nextReason = addr, ref, "holder"
			return errBackhaulHolder
		}
		return nil
	}}
	onError := func(w http.ResponseWriter, _ *http.Request, err error) {
		if errors.Is(err, errBackhaulHolder) {
			return
		}
		var dialErr *forwardConnectError
		if !connected.Load() && (connectFailed.Load() || errors.As(err, &dialErr)) && r.Context().Err() == nil {
			e.dropBackhaulHolder(host, box, "connect failure", owner)
			m := e.homes.Load()
			now := time.Now()
			m.markBackhaulSuspect(box, now)
			if retry {
				if addr, ref, ok := m.backhaulAlternative(host, box, owner, now); ok {
					nextDial, nextRef, nextReason = addr, ref, "connect fallback"
					return
				}
			}
		}
		e.logThrottled("backhaul-error "+box, fmt.Sprintf("backhaul %s to %s (%s): %v", host, box, dial, err))
		w.WriteHeader(http.StatusBadGateway)
	}
	e.hopTo(w, r, host, dial, box, key, "backhaul", tr, onError, nil)
	// The refused hop releases its capacity slot before the holder starts a
	// response that may stream or remain upgraded indefinitely.
	if nextRef != "" {
		e.logThrottled("backhaul-retry "+nextRef, fmt.Sprintf("backhaul %s for %s: %s to %s", nextReason, host, box, nextRef))
		// First attempt plus one retry, at most two attempts total. A connect
		// fallback and a §6.5 holder follow spend the same retry budget.
		// Start with the original context so trace callbacks cannot accumulate.
		e.backhaulAttempt(w, original, host, nextDial, nextRef, key, owner, false)
	}
}
