package console

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// witnessImageKeys is the image key witness (edge image resize plan 1,
// Task 6), installed in every console fixture beside
// witnessRecordWritesLocked. Over the console's own writes of instance
// records (a test's direct write is not checked) it holds three rules:
//
//   - keyless creation: no write changes a record's image_keys, a create
//     carrying keys included, except from inside applyImageKeysLocked.
//     Every other writer carries the field as read.
//   - an apply after every create: each record a console write created
//     (and that still stands when the test ends) saw applyImageKeysLocked
//     run for it afterwards, on a console over this bucket. This holds
//     whether or not the app has key state, so a path that never calls the
//     apply fails every test that drives it. The first apply after a create
//     must be the publishing path's own, not a later fan-out's
//     (imageKeysFanOut) reaching the record: a rotation that repairs a
//     record its create left bare does not hide the missing call.
//   - current state only: each apply leaves exactly the app's key state as
//     the bucket holds it at that moment, never a retired key.
//
// When the test ends, every created record also holds its app's state,
// unless the test declared a key write would fail (laxImageKeyWitness).
// imageKeyWitnessLog is the rules' bookkeeping, tested on its own by
// TestImageKeyWitnessCatchesASkippedApplyAndAStrayWrite.
func witnessImageKeys(t *testing.T, rel release.Store) {
	t.Helper()
	ds, ok := rel.(*deletableStore)
	if !ok {
		return
	}
	installImageKeysAppliedHook()
	wl := &imageKeyWitnessLog{state: func(acct, app string) (string, error) { return witnessStateKeys(ds.Store, acct, app) }}
	imageKeyWitnesses.Store(ds, wl)
	prev := ds.putWitness.Load()
	w := func(key string, body, before []byte) {
		if prev != nil && *prev != nil {
			(*prev)(key, body, before)
		}
		if _, _, ok := recordOwnerOfKey(key); !ok || !strings.Contains(key, "/instances/") {
			return
		}
		caller, console := consoleCaller()
		if !console {
			return
		}
		wl.put(key, body, before, caller, stackHasConsoleFunc("setRecordImageKeys"))
	}
	ds.putWitness.Store(&w)
	t.Cleanup(func() {
		imageKeyWitnesses.Delete(ds)
		_, lax := imageKeyWitnessLax.LoadAndDelete(t)
		for _, v := range wl.finish(func(key string) ([]byte, error) {
			raw, _, err := ds.Store.Get(context.Background(), key)
			return raw, err
		}, lax || t.Failed()) {
			t.Errorf("image key witness: %s", v)
		}
	})
}

// imageKeyWitnesses maps each fixture bucket to its witness, for the
// package-wide applied hook.
var imageKeyWitnesses sync.Map // *deletableStore -> *imageKeyWitnessLog

var installAppliedHookOnce sync.Once

// installImageKeysAppliedHook routes every applyImageKeysLocked to the
// witness of each bucket whose consoles include the one that ran it
// (witnessServers: the fixture's own and any restart over the bucket).
func installImageKeysAppliedHook() {
	installAppliedHookOnce.Do(func() {
		h := func(s *Server, acct, app, host, keys string) {
			fanOut := stackHasConsoleFunc("imageKeysFanOut")
			imageKeyWitnesses.Range(func(k, v any) bool {
				if witnessHasServer(k.(*deletableStore), s) {
					v.(*imageKeyWitnessLog).applied(provision.RecordKey(acct, app, host), acct, app, keys, fanOut)
				}
				return true
			})
		}
		imageKeysAppliedHook.Store(&h)
	})
}

func witnessHasServer(ds *deletableStore, s *Server) bool {
	witnessServersMu.Lock()
	defer witnessServersMu.Unlock()
	v, ok := witnessServers.Load(ds)
	return ok && slices.Contains(*v.(*[]*Server), s)
}

// imageKeyWitnessLax holds the tests that make a key write fail on purpose:
// their created records may end without an apply or the state's keys. The
// witness's own cleanup removes the entry, after it has read it.
var imageKeyWitnessLax sync.Map // *testing.T -> struct{}

func laxImageKeyWitness(t *testing.T) { imageKeyWitnessLax.Store(t, struct{}{}) }

// imageKeyWitnessLog is the witness's record of one bucket's writes and
// applies, in order.
type imageKeyWitnessLog struct {
	state func(acct, app string) (string, error) // the app's state keys now

	mu         sync.Mutex
	done       bool
	seq        int
	created    map[string]int  // record key -> seq of its (latest) create
	appliedAt  map[string]int  // record key -> seq of its latest apply
	awaiting   map[string]bool // record key -> created, and no apply yet
	repaired   []string        // created records whose first apply was a fan-out's; not reported when lax
	violations []string
}

func (wl *imageKeyWitnessLog) put(key string, body, before []byte, caller string, inApply bool) {
	next, nextRetired := witnessRecordKeys(body)
	was, wasRetired := witnessRecordKeys(before)
	wl.mu.Lock()
	defer wl.mu.Unlock()
	if wl.done {
		return
	}
	wl.seq++
	if wl.created == nil {
		wl.created, wl.awaiting = map[string]int{}, map[string]bool{}
	}
	if (before == nil || wasRetired) && !nextRetired {
		wl.created[key], wl.awaiting[key] = wl.seq, true
	}
	if !nextRetired && next != was && !inApply {
		wl.violations = append(wl.violations, key+" image_keys changed from "+witnessQuote(was)+" to "+witnessQuote(next)+" by "+caller+", not applyImageKeysLocked")
	}
}

func (wl *imageKeyWitnessLog) applied(key, acct, app, keys string, fanOut bool) {
	want, err := wl.state(acct, app)
	wl.mu.Lock()
	defer wl.mu.Unlock()
	if wl.done {
		return
	}
	wl.seq++
	if wl.appliedAt == nil {
		wl.appliedAt = map[string]int{}
	}
	wl.appliedAt[key] = wl.seq
	if wl.awaiting[key] && fanOut {
		wl.repaired = append(wl.repaired, key+" was created and a later fan-out, not its create, gave it the state")
	}
	delete(wl.awaiting, key)
	switch {
	case err != nil:
		wl.violations = append(wl.violations, key+": an apply ran but the key state does not read: "+err.Error())
	case keys != want:
		wl.violations = append(wl.violations, key+": an apply left "+witnessQuote(keys)+" while the state held "+witnessQuote(want))
	}
}

// finish closes the log and returns every violation: the ones seen, then,
// unless lax, each created record still standing that no apply followed
// or that does not hold its app's state. read reads a record key; a record
// confirmed absent or retired is fine, any other read fault is reported.
func (wl *imageKeyWitnessLog) finish(read func(key string) ([]byte, error), lax bool) []string {
	wl.mu.Lock()
	wl.done = true
	out := append([]string(nil), wl.violations...)
	type created struct {
		key         string
		at, applied int
	}
	var keys []created
	for k, at := range wl.created {
		keys = append(keys, created{k, at, wl.appliedAt[k]})
	}
	wl.mu.Unlock()
	if lax {
		return out
	}
	out = append(out, wl.repaired...)
	sort.Slice(keys, func(i, j int) bool { return keys[i].key < keys[j].key })
	for _, c := range keys {
		raw, err := read(c.key)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			out = append(out, c.key+": the record does not read: "+err.Error())
			continue
		}
		have, retired := witnessRecordKeys(raw)
		if retired {
			continue
		}
		if c.applied < c.at {
			out = append(out, c.key+" was created and no applyImageKeysLocked followed it")
			continue
		}
		acct, app, _ := recordOwnerOfKey(c.key)
		want, err := wl.state(acct, app)
		if err != nil {
			out = append(out, c.key+": the key state does not read: "+err.Error())
			continue
		}
		if have != want {
			out = append(out, c.key+" was created and holds image keys "+witnessQuote(have)+", not its app's state "+witnessQuote(want))
		}
	}
	return out
}

// witnessStateKeys is the app's key state in EncodeImageKeys' text.
func witnessStateKeys(s release.Store, acct, app string) (string, error) {
	st, _, err := readImageKeyState(context.Background(), s, acct, app)
	if err != nil {
		return "", err
	}
	return provision.EncodeImageKeys(st.recordKeys()), nil
}

// witnessRecordKeys is a record body's image keys in EncodeImageKeys' text,
// and whether it is a tombstone. A body that does not decode reads as no
// keys.
func witnessRecordKeys(body []byte) (string, bool) {
	if body == nil {
		return "", false
	}
	var rec struct {
		ImageKeys []provision.ImageKey `json:"image_keys"`
		Retired   bool                 `json:"retired"`
	}
	if json.Unmarshal(body, &rec) != nil {
		return "", false
	}
	return provision.EncodeImageKeys(rec.ImageKeys), rec.Retired
}

func witnessQuote(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// stackHasConsoleFunc reports whether the calling goroutine is inside the
// console method or function called name.
func stackHasConsoleFunc(name string) bool {
	pcs := make([]uintptr, 128)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, "/internal/console.") && strings.HasSuffix(f.Function, "."+name) {
			return true
		}
		if !more {
			return false
		}
	}
}

// TestImageKeyWitnessCatchesASkippedApplyAndAStrayWrite: the witness's
// rules fire. A create with no apply after it, one only a later fan-out
// repaired, a write giving keys outside
// the apply, an apply that leaves a retired key, and a created record that
// ends without the state are each reported; a create followed by a
// current apply is not.
func TestImageKeyWitnessCatchesASkippedApplyAndAStrayWrite(t *testing.T) {
	const acct, app = "abc", "shop"
	key := func(host string) string { return provision.RecordKey(acct, app, host) }
	cur := `[{"kid":"aaaaaaaa","sealed":"x"}]`
	stale := `[{"kid":"bbbbbbbb","sealed":"y"}]`
	body := func(keys string) []byte {
		if keys == "" {
			return []byte(`{"host":"h"}`)
		}
		return []byte(`{"host":"h","image_keys":` + keys + `}`)
	}
	records := map[string][]byte{}
	wl := &imageKeyWitnessLog{state: func(string, string) (string, error) { return cur, nil }}

	// good: created keyless, then the apply gives it the state.
	wl.put(key("good.example.com"), body(""), nil, "createRecordMarkedLocked", false)
	wl.put(key("good.example.com"), body(cur), body(""), "applyImageKeysLocked", true)
	wl.applied(key("good.example.com"), acct, app, cur, false)
	records[key("good.example.com")] = body(cur)
	// skipped: created, never applied.
	wl.put(key("skipped.example.com"), body(""), nil, "someCreate", false)
	records[key("skipped.example.com")] = body("")
	// stray: created carrying keys, outside the apply.
	wl.put(key("stray.example.com"), body(cur), nil, "strayCreate", false)
	wl.applied(key("stray.example.com"), acct, app, cur, false)
	records[key("stray.example.com")] = body(cur)
	// stale: an apply that leaves a retired key.
	wl.put(key("stale.example.com"), body(""), nil, "someCreate", false)
	wl.applied(key("stale.example.com"), acct, app, stale, false)
	records[key("stale.example.com")] = body(stale)
	// repaired: its create skipped the apply and a rotation's fan-out then
	// gave it the state, so it ends as it should.
	wl.put(key("repaired.example.com"), body(""), nil, "someCreate", false)
	wl.put(key("repaired.example.com"), body(cur), body(""), "applyImageKeysLocked", true)
	wl.applied(key("repaired.example.com"), acct, app, cur, true)
	records[key("repaired.example.com")] = body(cur)
	// A fan-out after the create's own apply is the ordinary rotation.
	wl.applied(key("good.example.com"), acct, app, cur, true)

	got := strings.Join(wl.finish(func(k string) ([]byte, error) {
		if b, ok := records[k]; ok {
			return b, nil
		}
		return nil, os.ErrNotExist
	}, false), "\n")
	for _, want := range []string{
		key("skipped.example.com") + " was created and no applyImageKeysLocked followed it",
		key("stray.example.com") + " image_keys changed from none to " + cur + " by strayCreate",
		key("stale.example.com") + ": an apply left " + stale,
		key("repaired.example.com") + " was created and a later fan-out, not its create, gave it the state",
		key("stale.example.com") + " was created and holds image keys " + stale,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the witness did not report %q; it reported:\n%s", want, got)
		}
	}
	if strings.Contains(got, "good.example.com") {
		t.Errorf("the witness reported the good create:\n%s", got)
	}
}
