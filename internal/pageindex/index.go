// Package pageindex is the edge's page index: the only code that makes a
// cached page servable, removes one, or answers a lookup for one.
//
// Page bytes live in an assetcache.Store. Each attempt to publish a page
// writes its own physical store object, whose key's Gen begins
// assetcache.PageGenPrefix and carries the scope's epoch and a random
// attempt id, so no two attempts ever share an object. The index maps each
// logical page (host, path, query) of a scope to the one physical object it
// published.
//
// Every scope (one app instance) has its own lock. Clear, Reset, Lookup and
// the indexing step of Finish run under it, so they are totally ordered
// within the scope. A render takes a Ticket when it begins; its Finish is
// indexed only if no clear since that ticket could have matched it. Store
// calls that may delete files are made after the scope lock is released.
package pageindex

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
)

// Scope is one app instance's pages.
type Scope struct{ Account, App, Instance string }

// Key is one logical page within a scope.
type Key struct{ Host, Path, RawQuery string }

// TargetKind says what a Target matches.
type TargetKind int

const (
	// TargetHost matches every key on the clear's hosts.
	TargetHost TargetKind = iota
	// TargetPath matches the path with any query.
	TargetPath
	// TargetURL matches the exact path and raw query.
	TargetURL
)

// Target is one thing a Clear removes.
type Target struct {
	Kind           TargetKind
	Path, RawQuery string
}

// Clear names the pages of a scope to remove.
type Clear struct {
	Hosts   []string // nil = every host of the scope
	Targets []Target // nil = everything on Hosts
}

// Ticket is what a render takes when it begins: the scope's epoch and
// sequence at that moment, and the inputs it renders from.
type Ticket struct {
	Scope      Scope
	Epoch, Seq uint64
	Inputs     string
}

// Info is what the index keeps beside each published page.
type Info struct {
	ValidAt uint64   // the scope's sequence when the page was indexed
	Ignore  []string // cookie names a request may carry and still be served
	Inputs  string   // the inputs the page was rendered from
}

// Miss says why Lookup found nothing to serve.
type Miss int

const (
	// MissNone is a hit.
	MissNone Miss = iota
	// MissAbsent means no page is indexed, or the store no longer has it.
	MissAbsent
	// MissCookies means the request carries a cookie the page does not ignore.
	MissCookies
	// MissInputs means the page was rendered from other inputs.
	MissInputs
)

// Config configures an Index.
type Config struct {
	Store       *assetcache.Store
	MarkDir     string // where opt-in marks are kept; created 0700
	Now         func() time.Time
	LogMax      int           // 0 means 256
	LogAge      time.Duration // 0 means 10 * time.Minute
	afterCommit func()        // test seam: runs between Commit and the scope lock
	// test seam: runs in MarkOptInFor after the epoch check, before the write
	beforeMarkWrite func()
}

// MaxBody is the largest page body the index stores.
const MaxBody = 8 << 20

const (
	defaultLogMax = 256
	defaultLogAge = 10 * time.Minute
)

// Index is the page index over one store.
type Index struct {
	cfg Config

	mu     sync.Mutex // guards scopes only
	scopes map[Scope]*scopeState
	// epochs is the last epoch drawn (nextEpoch). Epochs count up from a
	// random start, so no two scope states of this process ever share one:
	// a ticket from a retired scope's state cannot match the state made for
	// the same scope later (ResetAndClearOptIn).
	epochs atomic.Uint64
}

// scopeState is one scope's state. Every field but the mark fields is
// guarded by mu.
type scopeState struct {
	mu      sync.Mutex
	epoch   uint64
	seq     uint64     // the sequence of the last clear on this epoch
	floor   uint64     // log holds every clear with a sequence in (floor, seq]
	log     []logEntry // oldest first
	records map[Key]record

	markMu sync.Mutex  // serializes this scope's mark file changes; taken before mu
	marked atomic.Bool // the mark file is durably present
}

// record is one published page: its physical store key and its Info.
type record struct {
	phys assetcache.Key
	info Info
}

// logEntry is one clear in a scope's log.
type logEntry struct {
	seq uint64
	at  time.Time
	c   Clear
}

// Open makes an index over cfg.Store. It deletes every page object the
// store holds, because the epochs they were published under belong to an
// earlier process, and loads the opt-in marks from cfg.MarkDir. A store has
// one Index: a second Open would delete the first one's pages.
func Open(cfg Config) (*Index, error) {
	if cfg.Store == nil {
		return nil, errors.New("pageindex: no store")
	}
	if cfg.MarkDir == "" {
		return nil, errors.New("pageindex: no mark directory")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.LogMax <= 0 {
		cfg.LogMax = defaultLogMax
	}
	if cfg.LogAge <= 0 {
		cfg.LogAge = defaultLogAge
	}
	x := &Index{cfg: cfg, scopes: make(map[Scope]*scopeState)}
	x.epochs.Store(random64())
	cfg.Store.Retain(func(k assetcache.Key) bool { return !assetcache.IsPageKey(k) })
	if err := x.loadMarks(); err != nil {
		return nil, err
	}
	return x, nil
}

// random64 draws a random 64-bit value. crypto/rand.Read does not fail.
func random64() uint64 {
	var b [8]byte
	rand.Read(b[:])
	return binary.BigEndian.Uint64(b[:])
}

// nextEpoch draws an epoch no scope state of this process has had.
func (x *Index) nextEpoch() uint64 { return x.epochs.Add(1) }

// scope returns s's state, making it with a fresh epoch the first time s is
// touched in this process, or since it was retired.
func (x *Index) scope(s Scope) *scopeState {
	x.mu.Lock()
	defer x.mu.Unlock()
	st := x.scopes[s]
	if st == nil {
		st = &scopeState{epoch: x.nextEpoch(), records: make(map[Key]record)}
		x.scopes[s] = st
	}
	return st
}

// retire forgets s's state st, if it is still s's: the scope then holds
// nothing in memory until it is next touched, when it starts on a new
// epoch. The caller holds st.markMu and has reset st, so no render begun
// on st can publish or mark.
func (x *Index) retire(s Scope, st *scopeState) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.scopes[s] == st {
		delete(x.scopes, s)
	}
}

// lookupScope returns s's state, or nil when s has never been touched.
func (x *Index) lookupScope(s Scope) *scopeState {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.scopes[s]
}

// Begin starts a render for s from inputs.
func (x *Index) Begin(s Scope, inputs string) Ticket {
	st := x.scope(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return Ticket{Scope: s, Epoch: st.epoch, Seq: st.seq, Inputs: inputs}
}

// Clear removes the pages of s that c matches, fences every render begun
// before it whose page c matches, and returns the clear's sequence. The
// matching pages' store objects are deleted before it returns.
func (x *Index) Clear(s Scope, c Clear) (seq uint64) {
	c = cloneClear(c)
	st := x.scope(s)
	now := x.cfg.Now()
	st.mu.Lock()
	st.seq++
	seq = st.seq
	st.log = append(st.log, logEntry{seq: seq, at: now, c: c})
	st.trimLocked(now, x.cfg.LogMax, x.cfg.LogAge)
	var gone []assetcache.Key
	for k, rec := range st.records {
		if c.matches(k) {
			gone = append(gone, rec.phys)
			delete(st.records, k)
		}
	}
	st.mu.Unlock()
	x.deleteAll(gone)
	return seq
}

// trimLocked drops the oldest clears while the log is longer than max or
// older than age, raising floor past each. The caller holds st.mu.
func (st *scopeState) trimLocked(now time.Time, logMax int, age time.Duration) {
	n := 0
	for n < len(st.log) && (len(st.log)-n > logMax || now.Sub(st.log[n].at) > age) {
		st.floor = st.log[n].seq
		n++
	}
	if n > 0 {
		st.log = slices.Delete(st.log, 0, n)
	}
}

// Reset drops every page of s, empties its clear log and draws a new epoch,
// so no render begun before it can publish. The pages' store objects are
// deleted before it returns.
func (x *Index) Reset(s Scope) {
	st := x.lookupScope(s)
	if st == nil {
		return
	}
	st.mu.Lock()
	st.epoch = x.nextEpoch()
	st.seq, st.floor, st.log = 0, 0, nil
	gone := make([]assetcache.Key, 0, len(st.records))
	for _, rec := range st.records {
		gone = append(gone, rec.phys)
	}
	st.records = make(map[Key]record)
	st.mu.Unlock()
	x.deleteAll(gone)
}

// Lookup returns the page indexed for k in s, if the request may have it:
// the page was rendered from inputs, and every cookie the request carries is
// on the page's ignore list. A page whose store object is gone (evicted or
// expired) is dropped from the index and reported MissAbsent.
func (x *Index) Lookup(s Scope, k Key, inputs string, cookieNames []string) (*assetcache.Entry, Miss) {
	st := x.lookupScope(s)
	if st == nil {
		return nil, MissAbsent
	}
	st.mu.Lock()
	rec, ok := st.records[k]
	if !ok {
		st.mu.Unlock()
		return nil, MissAbsent
	}
	if rec.info.Inputs != inputs {
		st.mu.Unlock()
		return nil, MissInputs
	}
	for _, name := range cookieNames {
		if !slices.Contains(rec.info.Ignore, name) {
			st.mu.Unlock()
			return nil, MissCookies
		}
	}
	st.mu.Unlock()

	// Get may delete an expired object, so it runs without the scope lock.
	// A clear or reset that removes the record meanwhile also deletes the
	// object before it returns, so a Lookup that begins after it cannot
	// reach this point with the record.
	e, ok := x.cfg.Store.Get(rec.phys)
	if !ok {
		st.dropIfCurrent(k, rec.phys)
		return nil, MissAbsent
	}
	return e, MissNone
}

// dropIfCurrent removes k's record if it still names phys, so a page
// published meanwhile is not dropped for its predecessor's absence.
func (st *scopeState) dropIfCurrent(k Key, phys assetcache.Key) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if rec, ok := st.records[k]; ok && rec.phys == phys {
		delete(st.records, k)
		return true
	}
	return false
}

// Sweep drops the records whose physical object the store no longer has,
// and returns how many it dropped. It reads the store's keys through Retain,
// keeping every entry, so it neither deletes anything nor changes any
// entry's recency.
func (x *Index) Sweep() int {
	type held struct {
		st   *scopeState
		k    Key
		phys assetcache.Key
	}
	// The records first: each was indexed after its object was committed,
	// so an object missing from the store's later listing is truly gone.
	var all []held
	for _, st := range x.allScopes() {
		st.mu.Lock()
		for k, rec := range st.records {
			all = append(all, held{st, k, rec.phys})
		}
		st.mu.Unlock()
	}
	present := make(map[assetcache.Key]bool)
	x.cfg.Store.Retain(func(k assetcache.Key) bool {
		if assetcache.IsPageKey(k) {
			present[k] = true
		}
		return true
	})
	n := 0
	for _, h := range all {
		if !present[h.phys] && h.st.dropIfCurrent(h.k, h.phys) {
			n++
		}
	}
	return n
}

// allScopes returns every scope state the index holds.
func (x *Index) allScopes() []*scopeState {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]*scopeState, 0, len(x.scopes))
	for _, st := range x.scopes {
		out = append(out, st)
	}
	return out
}

// Scopes lists every scope the index holds state for: those touched in this
// process and those with an opt-in mark, less those retired since
// (ResetAndClearOptIn). They are sorted.
func (x *Index) Scopes() []Scope {
	x.mu.Lock()
	out := make([]Scope, 0, len(x.scopes))
	for s := range x.scopes {
		out = append(out, s)
	}
	x.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Account != b.Account {
			return a.Account < b.Account
		}
		if a.App != b.App {
			return a.App < b.App
		}
		return a.Instance < b.Instance
	})
	return out
}

// deleteAll deletes store objects. It is called without any scope lock.
func (x *Index) deleteAll(keys []assetcache.Key) {
	for _, k := range keys {
		x.cfg.Store.Delete(k)
	}
}

// matches reports whether c removes k.
func (c Clear) matches(k Key) bool {
	if c.Hosts != nil && !slices.Contains(c.Hosts, k.Host) {
		return false
	}
	if c.Targets == nil {
		return true
	}
	for _, t := range c.Targets {
		switch t.Kind {
		case TargetPath:
			if t.Path == k.Path {
				return true
			}
		case TargetURL:
			if t.Path == k.Path && t.RawQuery == k.RawQuery {
				return true
			}
		default: // TargetHost, and any kind not known here, errs towards clearing
			return true
		}
	}
	return false
}

// cloneClear copies c's slices, keeping nil as nil, so a caller reusing
// them cannot change the log.
func cloneClear(c Clear) Clear {
	if c.Hosts != nil {
		c.Hosts = append(make([]string, 0, len(c.Hosts)), c.Hosts...)
	}
	if c.Targets != nil {
		c.Targets = append(make([]Target, 0, len(c.Targets)), c.Targets...)
	}
	return c
}
