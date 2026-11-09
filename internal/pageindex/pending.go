package pageindex

import (
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/carlosframework/platform/internal/assetcache"
)

// Pending is one attempt to publish a page: a store fill under a physical
// key no other attempt shares. Write the body into it, then Finish or Abort.
type Pending struct {
	x    *Index
	t    Ticket
	key  Key
	phys assetcache.Key
	fill *assetcache.Fill

	mu        sync.Mutex
	done      bool // finished or aborted: Finish may not run
	finishing bool // a Finish is running: Abort leaves the fill to it
}

// Reserve starts an attempt to publish k for the render that took t.
// contentLength is the length the app announced; negative means unknown,
// and the reservation is then MaxBody. A length past MaxBody is refused with
// assetcache.ErrTooLarge, as is any write that takes the body past it.
func (x *Index) Reserve(t Ticket, k Key, contentLength int64) (*Pending, error) {
	if contentLength > MaxBody {
		return nil, assetcache.ErrTooLarge
	}
	n := contentLength
	if n < 0 {
		n = MaxBody
	}
	phys := assetcache.Key{
		Account:  t.Scope.Account,
		App:      t.Scope.App,
		Gen:      fmt.Sprintf("%s%s:%016x:%016x", assetcache.PageGenPrefix, t.Scope.Instance, t.Epoch, random64()),
		Host:     k.Host,
		Path:     k.Path,
		RawQuery: k.RawQuery,
	}
	f, err := x.cfg.Store.Reserve(phys, n)
	if err != nil {
		return nil, err
	}
	return &Pending{x: x, t: t, key: k, phys: phys, fill: f}, nil
}

// Write appends to the page body.
func (p *Pending) Write(b []byte) (int, error) {
	return p.fill.Write(b)
}

// Abort gives up the attempt and removes what it wrote. It may be called
// any number of times, before or after Finish: when the store could not
// remove a temporary, each call retries, until the files are gone and their
// reservation released. After a Finish that committed it changes nothing.
// While a Finish is running it does nothing, so it never interrupts one.
func (p *Pending) Abort() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finishing {
		return
	}
	p.done = true
	p.fill.Abort()
}

// Finish commits the body and, if no clear or reset since the ticket could
// have matched the page, indexes it, replacing the page the key had. It
// sets m.Key itself; the caller supplies Header, Lifetime and Expires.
// ignore lists the cookie names a request may carry and still be served.
//
// The commit happens first, without the scope lock. Under the lock the page
// is indexed only if the ticket's epoch is the scope's, its sequence is no
// later than the scope's, the clear log covers every sequence after it, and
// no clear among those matches the key. Otherwise Finish deletes its own
// object, and only that, and returns false. Finish after Finish or Abort
// returns os.ErrClosed. If its commit fails and the store could not remove
// every temporary, Abort retries the removal.
func (p *Pending) Finish(m assetcache.Meta, ignore []string) (published bool, err error) {
	p.mu.Lock()
	if p.done || p.finishing {
		p.mu.Unlock()
		return false, os.ErrClosed
	}
	p.finishing = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.finishing, p.done = false, true
		p.mu.Unlock()
	}()

	x := p.x
	m.Key = p.phys
	if err := p.fill.Commit(m, true); err != nil {
		// Commit undoes itself on most failures, but one after its meta
		// rename leaves the object stored. The key is this attempt's own.
		x.cfg.Store.Delete(p.phys)
		return false, err
	}
	if x.cfg.afterCommit != nil {
		x.cfg.afterCommit()
	}

	// A scope with no state was retired since the ticket was taken (or
	// never had one): nothing of it may be published.
	st := x.lookupScope(p.t.Scope)
	if st == nil {
		x.cfg.Store.Delete(p.phys)
		return false, nil
	}
	st.mu.Lock()
	admit := st.admitsLocked(p.t, p.key)
	var prev record
	var hadPrev bool
	if admit {
		prev, hadPrev = st.records[p.key]
		st.records[p.key] = record{
			phys: p.phys,
			info: Info{ValidAt: st.seq, Ignore: slices.Clone(ignore), Inputs: p.t.Inputs},
		}
	}
	st.mu.Unlock()

	if !admit {
		x.cfg.Store.Delete(p.phys)
		return false, nil
	}
	if hadPrev && prev.phys != p.phys {
		x.cfg.Store.Delete(prev.phys)
	}
	return true, nil
}

// admitsLocked reports whether a page for k rendered under t may be indexed
// now: t is on the current epoch, no later than the current sequence, the
// log still holds every clear after t, and none of those matches k. The
// caller holds st.mu.
func (st *scopeState) admitsLocked(t Ticket, k Key) bool {
	if t.Epoch != st.epoch || t.Seq > st.seq || t.Seq < st.floor {
		return false
	}
	for _, e := range st.log {
		if e.seq > t.Seq && e.c.matches(k) {
			return false
		}
	}
	return true
}
