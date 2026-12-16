package provision

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The index and view mechanics the password-gate precondition rests on
// (#852 spec §4.2; plan Task 10): a gate write whose bump was lost stays
// invisible to an armed box's view until the confirmed, clock-floored bump,
// and that bump passes a view that applied a counter of an earlier
// incarnation of the index, which an ordinary +1 bump does not.

const signinEvidenceHash = "$2a$10$abcdefghijklmnopqrstuuJ3ad0K1x2x3x4x5x6x7x8x9x0x1x2x3x4" // shape only

// gateWithoutBump puts a password on rec's record with no change-index
// bump: the store has no index hook, as when a bump failed.
func gateWithoutBump(t *testing.T, s release.Store, rec Record) {
	t.Helper()
	cur, etag, err := GetRecordETag(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	cur.Gate = signinEvidenceHash
	if err := UpdateRecord(ctx, s, *cur, etag); err != nil {
		t.Fatal(err)
	}
}

// viewGate is rec's gate as the view's next complete snapshot has it.
func viewGate(t *testing.T, s release.Store, v *RecordView, rec Record) string {
	t.Helper()
	got, err := GetRecord(ctx, completeSnapshot(t, v).Store(s), rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	return got.Gate
}

// TestSigninMissedBump: a gated write whose bump was lost leaves the view
// (staleView) on the ungated record; the confirmed bump makes it re-read.
func TestSigninMissedBump(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	v := staleView(t, s)
	gateWithoutBump(t, s, rec)
	if g := viewGate(t, s, v, rec); g != "" {
		t.Fatal("fixture: the view saw a write that was never bumped")
	}
	floor := uint64(time.Now().UnixNano())
	g, err := release.BumpChangeIndexPast(ctx, s, RecordKey(rec.Account, rec.App, rec.Host), floor)
	if err != nil || g < floor {
		t.Fatalf("BumpChangeIndexPast = %d, %v; want at least %d", g, err, floor)
	}
	if viewGate(t, s, v, rec) != signinEvidenceHash {
		t.Fatal("the view kept the ungated record after the confirmed bump")
	}
}

// TestSigninRecreatedIndexBoxAhead: a view that applied an earlier touch's
// floored generation, over an index since recreated from 0, ignores the
// recreated index's +1 bump of the gate write and keeps the ungated record;
// the next touch's bump, floored at a later clock, passes it.
func TestSigninRecreatedIndexBoxAhead(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	key := RecordKey(rec.Account, rec.App, rec.Host)
	t0 := uint64(time.Now().UnixNano())
	if _, err := release.BumpChangeIndexPast(ctx, s, key, t0); err != nil {
		t.Fatal(err)
	}
	v := staleView(t, s) // the box applied t0 for the app's scope
	if err := s.Delete(ctx, release.ChangeIndexKey); err != nil {
		t.Fatal(err)
	}
	gateWithoutBump(t, s, rec)
	if err := release.BumpChangeIndex(ctx, s, key); err != nil { // the recreated index: scope 1
		t.Fatal(err)
	}
	if viewGate(t, s, v, rec) != "" {
		t.Fatal("fixture: a +1 bump of a recreated index passed the view's applied generation")
	}
	t1 := uint64(time.Now().UnixNano())
	if t1 <= t0 {
		t1 = t0 + 1
	}
	g, err := release.BumpChangeIndexPast(ctx, s, key, t1)
	if err != nil || g < t1 || g <= t0 {
		t.Fatalf("BumpChangeIndexPast = %d, %v; want at least %d", g, err, t1)
	}
	if viewGate(t, s, v, rec) != signinEvidenceHash {
		t.Fatal("the view kept the ungated record after the floored bump")
	}
}
