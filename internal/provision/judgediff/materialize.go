package judgediff

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Backend is the store as judgediff sees it. Each test package builds it
// from a fresh bucket-shaped release.DirStore (Put from DirStore.Put with no
// ETag, SetGetHook setting DirStore.GetHook), so this package never names
// internal/release (the code-health release-importers ratchet).
type Backend struct {
	Put        func(key string, body []byte) error
	SetGetHook func(func(key string) error)
}

// ErrInjected is the error a failed slot GET returns.
var ErrInjected = errors.New("judgediff: injected slot read failure")

// World is one materialized copy of a Spec.
type World struct {
	Spec     Spec
	Backend  Backend
	Registry *registry.Registry

	mu        sync.Mutex
	fail      map[string]bool
	slotReads map[string]bool
	reads     []string
	onGet     func(key string)
}

const slotPrefix, slotSuffix = "control/host-incarnations/", ".json"

// Materialize writes sp through b and reg (reg may be nil for a reader with
// no registry) and installs the world's read hook, then fails sp.FailSlots.
// Every body is written with the Spec's fixed clock. Call it once per run,
// each time with a fresh backend and registry.
func Materialize(t testing.TB, sp Spec, b Backend, reg *registry.Registry) *World {
	t.Helper()
	w := &World{Spec: sp, Backend: b, Registry: reg, fail: map[string]bool{}, slotReads: map[string]bool{}}
	put := func(key string, v any) {
		t.Helper()
		var body []byte
		switch v := v.(type) {
		case []byte:
			body = v
		default:
			var err error
			if body, err = json.Marshal(v); err != nil {
				t.Fatalf("judgediff: encode %s: %v", key, err)
			}
		}
		if err := b.Put(key, body); err != nil {
			t.Fatalf("judgediff: put %s: %v", key, err)
		}
	}
	for _, a := range sp.Accounts {
		put(domains.AccountManifestKey(a.Sqid), domains.AccountManifest{ID: a.ID, Sqid: a.Sqid, Name: "judgediff", CreatedAt: sp.Now})
	}
	for _, r := range sp.Records {
		switch r.Body {
		case BodyUndecodable:
			put(r.Key(), []byte("{not a record"))
		case BodyWrongPath:
			rec := r.Record(sp.Now)
			rec.Host = "elsewhere-" + r.Host
			put(r.Key(), rec)
		default:
			put(r.Key(), r.Record(sp.Now))
		}
	}
	for _, s := range sp.Slots {
		key := provision.HostIncarnationKey(s.Host)
		if key == "" {
			continue
		}
		put(key, provision.HostIncarnation{Incarnation: s.Incarnation, State: s.State, Account: s.Account, App: s.App})
	}
	if reg != nil {
		seen := map[string]bool{}
		for _, r := range sp.Routes {
			if seen[r.Host] {
				continue
			}
			seen[r.Host] = true
			if err := reg.Upsert(registry.Route{Host: r.Host, Kind: "instance", App: r.App, Account: r.Account}); err != nil {
				t.Fatalf("judgediff: route %s: %v", r.Host, err)
			}
		}
	}
	b.SetGetHook(w.hook)
	w.FailSlots(sp.FailSlots)
	return w
}

func (w *World) hook(key string) error {
	w.mu.Lock()
	onGet := w.onGet
	w.mu.Unlock()
	if onGet != nil {
		onGet(key) // outside the lock: it may read or write the store
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reads = append(w.reads, key)
	host, ok := strings.CutPrefix(key, slotPrefix)
	if !ok {
		return nil
	}
	host, ok = strings.CutSuffix(host, slotSuffix)
	if !ok {
		return nil
	}
	w.slotReads[host] = true
	if w.fail[host] {
		return ErrInjected
	}
	return nil
}

// OnGet runs f with the key of every later GET, before the GET reads it (a
// witness that changes the store between two reads of one pass). nil stops.
// f may run concurrently with itself.
func (w *World) OnGet(f func(key string)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onGet = f
}

// FailSlots makes every later slot GET of hosts fail with ErrInjected, in
// addition to any already failing.
func (w *World) FailSlots(hosts map[string]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for h := range hosts {
		w.fail[h] = true
	}
}

// SlotReads is the set of hosts whose slot was read (or attempted) since
// Materialize.
func (w *World) SlotReads() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]bool, len(w.slotReads))
	for h := range w.slotReads {
		out[h] = true
	}
	return out
}

// Reads is every key read since Materialize, in order.
func (w *World) Reads() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.reads...)
}

// ResetReads forgets the reads so far (Materialize's own reads, a warm-up).
func (w *World) ResetReads() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reads = nil
	w.slotReads = map[string]bool{}
}
