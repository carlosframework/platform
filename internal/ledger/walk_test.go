package ledger

// Walk is the one verifying read of a chain: Verify is built on it, the
// console's read door serves it, and every accrual tool dedups against it.
// The properties that matter, in the order they'd hurt if lost: no byte is
// ever returned unchecked (re-hashed against what the CHAIN claims), no key
// the chain supplies is followed outside this ledger's own entries/ prefix,
// and the work one call does is bounded by an explicit limit.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// TestWalkFromHeadPagesBackwards: a zero cursor means "start at HEAD", the
// page comes back newest-first, and the returned cursor names where the
// next page picks up — the entry the last one chains to, with the sha the
// chain claims for it.
func TestWalkFromHeadPagesBackwards(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	chainOf(t, st, 5)

	steps, next, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 {
		t.Fatalf("walked %d steps, want 2", len(steps))
	}
	// Newest first: entry 4 then entry 3, and each step's key is the one the
	// next step chains back FROM.
	if string(steps[0].Entry.Payload) != `{"i":4}` || string(steps[1].Entry.Payload) != `{"i":3}` {
		t.Fatalf("payloads = %s, %s — want newest first ({\"i\":4}, {\"i\":3})",
			steps[0].Entry.Payload, steps[1].Entry.Payload)
	}
	if steps[1].Key != steps[0].Entry.PrevKey || steps[1].SHA256 != steps[0].Entry.PrevSHA256 {
		t.Fatalf("step 1 %+v is not what step 0 chains to (%s/%s)",
			steps[1], steps[0].Entry.PrevKey, steps[0].Entry.PrevSHA256)
	}
	// Every returned sha is the sha of the bytes actually stored.
	for _, s := range steps {
		b, _, err := st.Get(ctx, s.Key)
		if err != nil {
			t.Fatal(err)
		}
		if SHA256Hex(b) != s.SHA256 {
			t.Fatalf("step %s carries sha %s, stored bytes hash to %s", s.Key, s.SHA256, SHA256Hex(b))
		}
	}
	if next.Key != steps[1].Entry.PrevKey || next.SHA256 != steps[1].Entry.PrevSHA256 {
		t.Fatalf("next = %+v, want the entry the last step chains to", next)
	}
}

// TestWalkResumesFromCursor: handing the returned cursor straight back
// continues exactly where the last page stopped — no entry repeated, none
// skipped, and the whole chain seen after three pages of two.
func TestWalkResumesFromCursor(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	chainOf(t, st, 5)

	var seen []string
	cur := Cursor{}
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("walk never reached genesis")
		}
		steps, next, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", cur, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range steps {
			seen = append(seen, string(s.Entry.Payload))
		}
		if next.Key == "" {
			break
		}
		cur = next
	}
	want := []string{`{"i":4}`, `{"i":3}`, `{"i":2}`, `{"i":1}`, `{"i":0}`}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("paged walk saw %v, want %v", seen, want)
	}
}

// TestWalkStopsAtGenesis: a limit past the end of the chain returns what
// there is and a ZERO cursor — the signal a caller uses to stop, which must
// not be confused with "there is more, ask again".
func TestWalkStopsAtGenesis(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	chainOf(t, st, 3)

	steps, next, err := Walk(context.Background(), StoreGetter(st), "bab", "platform", "carbon", Cursor{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 3 {
		t.Fatalf("walked %d steps, want the whole 3-entry chain", len(steps))
	}
	if next != (Cursor{}) {
		t.Fatalf("next = %+v at genesis, want the zero cursor", next)
	}
}

// TestWalkRejectsForeignPrefix is Verify's own graft defence, now living
// here: prev_key is bytes the CHAIN supplies, so a chain that points its
// walk at another ledger's entries must fail rather than quietly borrow
// that history. Every hash agrees; the prefix is what does not.
func TestWalkRejectsForeignPrefix(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	if _, err := Append(ctx, st, "bab", "platform", "iron", "w",
		json.RawMessage(`{"i":0}`), fixedNow); err != nil {
		t.Fatal(err)
	}
	ib, _, err := st.Get(ctx, HeadKey("bab", "platform", "iron"))
	if err != nil {
		t.Fatal(err)
	}
	var ih Head
	if err := json.Unmarshal(ib, &ih); err != nil {
		t.Fatal(err)
	}

	e := Entry{Schema: Schema, Ledger: "carbon", Writer: "w", TS: "2026-08-03T21:00:00Z",
		Payload: json.RawMessage(`{"i":1}`), PrevKey: ih.HeadKey, PrevSHA256: ih.HeadSHA256}
	eb, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	sha := SHA256Hex(eb)
	key := EntryKey("bab", "platform", "carbon", e.TS, sha)
	if _, err := st.Put(ctx, key, eb, ""); err != nil {
		t.Fatal(err)
	}

	_, _, err = Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{Key: key, SHA256: sha}, 10)
	if err == nil {
		t.Fatal("a walk into another ledger's entries succeeded")
	}
	if !strings.Contains(err.Error(), "carbon") || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("error = %v, want it to name the ledger the walk left and the prefix it left", err)
	}
}

// TestWalkRejectsForeignLedgerName: an entry stored under this ledger's
// prefix but naming another ledger is refused. The prefix pin and the name
// check are different defences — a key can be moved into the right prefix,
// but the name is inside the hashed bytes.
func TestWalkRejectsForeignLedgerName(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())

	e := Entry{Schema: Schema, Ledger: "iron", Writer: "w", TS: "2026-08-03T21:00:00Z",
		Payload: json.RawMessage(`{"i":0}`)}
	eb, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	sha := SHA256Hex(eb)
	key := EntryKey("bab", "platform", "carbon", e.TS, sha)
	if _, err := st.Put(ctx, key, eb, ""); err != nil {
		t.Fatal(err)
	}

	_, _, err = Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{Key: key, SHA256: sha}, 10)
	if err == nil {
		t.Fatal("an entry naming another ledger walked clean")
	}
	if !strings.Contains(err.Error(), `"iron"`) || !strings.Contains(err.Error(), `"carbon"`) {
		t.Fatalf("error = %v, want it to name both the entry's ledger and the one being walked", err)
	}
}

// TestWalkDetectsTamperedBytes: the whole point — a byte changed behind the
// store's back is caught, and no step is returned. A read door built on
// Walk can therefore never hand a caller bytes it did not re-hash.
func TestWalkDetectsTamperedBytes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := release.NewDirStore(dir)
	chainOf(t, st, 3)

	keys, err := st.List(ctx, Prefix("bab", "platform", "carbon")+"entries/")
	if err != nil || len(keys) != 3 {
		t.Fatalf("entries: %v %v", keys, err)
	}
	p := filepath.Join(dir, filepath.FromSlash(keys[2]))
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-2] ^= 1
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}

	steps, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, 10)
	if err == nil {
		t.Fatal("tampered head entry walked clean")
	}
	if !strings.Contains(err.Error(), "altered") {
		t.Fatalf("error = %v, want it to say the bytes were altered", err)
	}
	if len(steps) != 0 {
		t.Fatalf("walk returned %d steps alongside an integrity error — unchecked bytes must never escape", len(steps))
	}
}

// TestWalkRejectsCursorSHAMismatch: the cursor's sha is not decoration, it
// is what the returned bytes are checked against. A cursor naming a real
// key with the wrong sha is refused, and half a cursor — a key with no sha
// — is refused before any read, because bytes with nothing to check them
// against are exactly what this package never returns.
func TestWalkRejectsCursorSHAMismatch(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	chainOf(t, st, 2)

	hb, _, err := st.Get(ctx, HeadKey("bab", "platform", "carbon"))
	if err != nil {
		t.Fatal(err)
	}
	var h Head
	if err := json.Unmarshal(hb, &h); err != nil {
		t.Fatal(err)
	}

	wrong := strings.Repeat("a", 64)
	if _, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon",
		Cursor{Key: h.HeadKey, SHA256: wrong}, 10); err == nil {
		t.Fatal("a cursor with the wrong sha walked clean")
	}

	if _, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon",
		Cursor{Key: h.HeadKey}, 10); err == nil {
		t.Fatal("a cursor with a key and no sha walked clean")
	}
	if _, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon",
		Cursor{SHA256: h.HeadSHA256}, 10); err == nil {
		t.Fatal("a cursor with a sha and no key walked clean")
	}
}

// TestWalkRejectsBadLimit: the bound is the contract. A caller that asks
// for zero, a negative page, or more than MaxWalk is refused rather than
// silently given something else — a read door forwarding a client's number
// must be able to trust what it gets back.
func TestWalkRejectsBadLimit(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	chainOf(t, st, 2)

	for _, limit := range []int{0, -1, MaxWalk + 1} {
		if _, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, limit); err == nil {
			t.Fatalf("limit %d was accepted, want a refusal naming the 1..%d range", limit, MaxWalk)
		}
	}
	if _, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, MaxWalk); err != nil {
		t.Fatalf("limit %d (the cap itself) = %v, want it accepted", MaxWalk, err)
	}
}

// ---- the byte budget ----------------------------------------------------
//
// MaxWalk entries of MaxPayload each is ~12.8 MiB: a response body no reader
// asked for. These pin the second bound — that a page stops at a SIZE too,
// and that stopping is an ordinary short page the existing resume contract
// already covers.

// fatChain appends n entries whose payloads are `pad` bytes of filler, so a
// handful of entries crosses MaxWalkBytes. The index goes in the payload so
// a resumed walk can be checked for gaps and repeats.
func fatChain(t *testing.T, st release.Store, n, pad int) {
	t.Helper()
	filler := strings.Repeat("x", pad)
	for i := range n {
		at := func() time.Time { return fixedNow().Add(time.Duration(i) * time.Minute) }
		p := json.RawMessage(fmt.Sprintf(`{"i":%d,"pad":%q}`, i, filler))
		if _, err := Append(context.Background(), st, "bab", "platform", "carbon", "w", p, at); err != nil {
			t.Fatal(err)
		}
	}
}

// storedBytes is how many bytes a page actually costs a client: the stored
// entry objects the walk read, which is exactly what the budget counts.
func storedBytes(t *testing.T, st release.Store, steps []Step) int {
	t.Helper()
	total := 0
	for _, s := range steps {
		b, _, err := st.Get(context.Background(), s.Key)
		if err != nil {
			t.Fatal(err)
		}
		total += len(b)
	}
	return total
}

func TestWalkStopsAtByteBudget(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	fatChain(t, st, 40, 60000)

	steps, next, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, MaxWalk)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 || len(steps) >= 40 {
		t.Fatalf("walked %d of 40 entries, want a short page — the limit alone would have returned all 40", len(steps))
	}
	if next == (Cursor{}) {
		t.Fatal("next = zero cursor, but the walk stopped short of genesis — a client would believe it had the whole chain")
	}
	total := storedBytes(t, st, steps)
	if total < MaxWalkBytes {
		t.Fatalf("page is %d bytes, under the %d budget — it stopped before it had to", total, MaxWalkBytes)
	}
	withoutLast := total - storedBytes(t, st, steps[len(steps)-1:])
	if withoutLast >= MaxWalkBytes {
		t.Fatalf("page without its last entry is already %d bytes ≥ %d — the budget is checked before the append, not after",
			withoutLast, MaxWalkBytes)
	}
}

// TestWalkReturnsOneOversizeEntryRatherThanNone: the budget is checked AFTER
// an entry is appended, so an entry bigger than the whole budget still comes
// back — alone. A page that could return nothing would be a walk that cannot
// make progress, and Verify's own no-progress guard would turn it into a
// permanent failure on a chain that is otherwise perfectly readable.
func TestWalkReturnsOneOversizeEntryRatherThanNone(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())

	e := Entry{Schema: Schema, Ledger: "carbon", Writer: "w", TS: "2026-08-03T21:00:00Z",
		Payload: json.RawMessage(fmt.Sprintf(`{"pad":%q}`, strings.Repeat("x", MaxWalkBytes+1)))}
	eb, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	sha := SHA256Hex(eb)
	key := EntryKey("bab", "platform", "carbon", e.TS, sha)
	if _, err := st.Put(ctx, key, eb, ""); err != nil {
		t.Fatal(err)
	}
	hb, err := json.Marshal(Head{Schema: Schema, UpdatedAt: e.TS, HeadKey: key, HeadSHA256: sha, Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(ctx, HeadKey("bab", "platform", "carbon"), hb, ""); err != nil {
		t.Fatal(err)
	}

	steps, next, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, MaxWalk)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 {
		t.Fatalf("walked %d steps, want the one oversize entry — a page that returns nothing cannot make progress", len(steps))
	}
	if next != (Cursor{}) {
		t.Fatalf("next = %+v, want the zero cursor (that entry is genesis)", next)
	}
}

// TestWalkByteBudgetCursorResumesWithoutGaps: a page cut short by the budget
// resumes exactly like a page cut short by the limit — no entry repeated,
// none skipped, genesis reached.
func TestWalkByteBudgetCursorResumesWithoutGaps(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	fatChain(t, st, 40, 60000)

	var seen []int
	cur := Cursor{}
	for pages := 0; ; pages++ {
		if pages > 40 {
			t.Fatal("walk never reached genesis")
		}
		steps, next, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", cur, MaxWalk)
		if err != nil {
			t.Fatal(err)
		}
		if len(steps) == 0 {
			t.Fatal("a page came back empty before genesis — the walk cannot make progress")
		}
		for _, s := range steps {
			var p struct {
				I int `json:"i"`
			}
			if err := json.Unmarshal(s.Entry.Payload, &p); err != nil {
				t.Fatal(err)
			}
			seen = append(seen, p.I)
		}
		if next == (Cursor{}) {
			break
		}
		cur = next
	}
	if len(seen) != 40 {
		t.Fatalf("saw %d entries across the paged walk, want all 40: %v", len(seen), seen)
	}
	for i, got := range seen {
		if want := 39 - i; got != want {
			t.Fatalf("entry %d of the paged walk is i=%d, want i=%d — newest first, no gaps, no repeats: %v", i, got, want, seen)
		}
	}
}

// ---- ErrChain -----------------------------------------------------------

// TestWalkIntegrityFailuresAreErrChain: every way the CHAIN can be wrong —
// as opposed to the store being unreachable — is one sentinel a caller can
// match. "The bucket is unreachable" invites a retry; "these bytes are not
// what the chain says they are" never should.
func TestWalkIntegrityFailuresAreErrChain(t *testing.T) {
	ctx := context.Background()

	t.Run("a key outside this ledger", func(t *testing.T) {
		st := release.NewDirStore(t.TempDir())
		if _, err := Append(ctx, st, "bab", "platform", "iron", "w",
			json.RawMessage(`{"i":0}`), fixedNow); err != nil {
			t.Fatal(err)
		}
		ib, _, err := st.Get(ctx, HeadKey("bab", "platform", "iron"))
		if err != nil {
			t.Fatal(err)
		}
		var ih Head
		if err := json.Unmarshal(ib, &ih); err != nil {
			t.Fatal(err)
		}
		_, _, err = Walk(ctx, StoreGetter(st), "bab", "platform", "carbon",
			Cursor{Key: ih.HeadKey, SHA256: ih.HeadSHA256}, 10)
		if !errors.Is(err, ErrChain) {
			t.Fatalf("err = %v, want it to match ErrChain", err)
		}
	})

	t.Run("bytes that do not hash to what the chain claims", func(t *testing.T) {
		dir := t.TempDir()
		st := release.NewDirStore(dir)
		chainOf(t, st, 2)
		keys, err := st.List(ctx, Prefix("bab", "platform", "carbon")+"entries/")
		if err != nil || len(keys) != 2 {
			t.Fatalf("entries: %v %v", keys, err)
		}
		p := filepath.Join(dir, filepath.FromSlash(keys[1]))
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b[len(b)-2] ^= 1
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err = Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, 10)
		if !errors.Is(err, ErrChain) {
			t.Fatalf("err = %v, want it to match ErrChain", err)
		}
	})

	t.Run("an entry that is not JSON", func(t *testing.T) {
		st := release.NewDirStore(t.TempDir())
		junk := []byte("{not an entry")
		sha := SHA256Hex(junk)
		key := EntryKey("bab", "platform", "carbon", "2026-08-03T21:00:00Z", sha)
		if _, err := st.Put(ctx, key, junk, ""); err != nil {
			t.Fatal(err)
		}
		_, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{Key: key, SHA256: sha}, 10)
		if !errors.Is(err, ErrChain) {
			t.Fatalf("err = %v, want it to match ErrChain", err)
		}
	})

	t.Run("an entry naming another ledger", func(t *testing.T) {
		st := release.NewDirStore(t.TempDir())
		e := Entry{Schema: Schema, Ledger: "iron", Writer: "w", TS: "2026-08-03T21:00:00Z",
			Payload: json.RawMessage(`{"i":0}`)}
		eb, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		sha := SHA256Hex(eb)
		key := EntryKey("bab", "platform", "carbon", e.TS, sha)
		if _, err := st.Put(ctx, key, eb, ""); err != nil {
			t.Fatal(err)
		}
		_, _, err = Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{Key: key, SHA256: sha}, 10)
		if !errors.Is(err, ErrChain) {
			t.Fatalf("err = %v, want it to match ErrChain", err)
		}
	})

	t.Run("a HEAD that is not JSON", func(t *testing.T) {
		st := release.NewDirStore(t.TempDir())
		if _, err := st.Put(ctx, HeadKey("bab", "platform", "carbon"), []byte("{not a head"), ""); err != nil {
			t.Fatal(err)
		}
		_, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, 10)
		if !errors.Is(err, ErrChain) {
			t.Fatalf("err = %v, want it to match ErrChain", err)
		}
	})
}

// TestWalkStoreFailureIsNotErrChain is the other half of the sentinel's
// meaning, and the one the console's read door depends on: a missing object
// is still os.ErrNotExist all the way out (the 404), and it is NOT chain
// corruption — a chain nobody has written yet is not a chain that lies.
func TestWalkStoreFailureIsNotErrChain(t *testing.T) {
	ctx := context.Background()

	st := release.NewDirStore(t.TempDir())
	_, _, err := Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", Cursor{}, 10)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing HEAD = %v, want os.ErrNotExist — the read door's 404 depends on it", err)
	}
	if errors.Is(err, ErrChain) {
		t.Fatalf("missing HEAD = %v, want it NOT to match ErrChain", err)
	}

	// A cursor naming an object that isn't there: the get failure path is
	// untouched by the wrapping, so this too stays os.ErrNotExist.
	chainOf(t, st, 1)
	gone := Cursor{Key: Prefix("bab", "platform", "carbon") + "entries/nope.json", SHA256: strings.Repeat("a", 64)}
	_, _, err = Walk(ctx, StoreGetter(st), "bab", "platform", "carbon", gone, 10)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing entry = %v, want os.ErrNotExist", err)
	}
	if errors.Is(err, ErrChain) {
		t.Fatalf("missing entry = %v, want it NOT to match ErrChain", err)
	}
}
