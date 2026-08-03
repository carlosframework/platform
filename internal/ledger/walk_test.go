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
	"os"
	"path/filepath"
	"strings"
	"testing"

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
