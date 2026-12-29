package lease_test

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// loseUploads drops generation gen's L0 files, or those past keep: what a box
// lost after its snapshot was stored and before its uploads were leaves.
func (fx *genFixture) loseUploads(t *testing.T, gen string, keep uint64) {
	t.Helper()
	p := replicagen.Prefix(fx.loc, gen) + "0000/"
	for _, k := range fx.current(t, p) {
		_, hi, err := ltx.ParseFilename(filepath.Base(k))
		if err != nil {
			t.Fatal(err)
		}
		if uint64(hi) <= keep {
			continue
		}
		vs, err := fx.m.ListVersions(ctx, fx.bucket, k)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range vs {
			if err := fx.m.DeleteVersion(ctx, fx.bucket, k, v.VersionID); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// takeOver is a take on box b of whatever head.json names, restored into a
// new file.
func (fx *genFixture) takeOver(t *testing.T) (*lease.Held, *lease.Take, string) {
	t.Helper()
	h := fx.acquire(t, time.Minute)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L1"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "taken.db")
	if ok, err := lease.RestoreTake(ctx, path, tk); err != nil || !ok {
		t.Fatalf("restore: %v, %v", ok, err)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	return h, tk, path
}

// settle marks the release the lock holds settled, so that the next box may
// take it at once.
func (fx *genFixture) settle(t *testing.T) {
	t.Helper()
	v := fx.lockView(t)
	m := *v.Lock.Release
	m.Settled = true
	body, err := hafresh.MarkerBody(v.Lock.Generation, m)
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Put(fx.bucket, fx.loc+"/lock.json", body)
}

// lostAfterSnapshot is a holder whose box went away with everything it wrote in one
// snapshot, and only uploads to keep in the store: rows written and
// stored, then an unclean release. It returns its generation and the
// snapshot's end.
func (fx *genFixture) lostAfterSnapshot(t *testing.T, h *lease.Held, tk *lease.Take, path string, rows int, keep uint64) (string, uint64) {
	t.Helper()
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		witnessExec(t, path, fmt.Sprintf(`INSERT INTO t (body) VALUES ('row-%d')`, i))
		if err := r.SyncAndWait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	end, snapErr, err := r.FinishSnapshot(ctx)
	if err != nil || snapErr != nil {
		t.Fatalf("finish: %v, %v", snapErr, err)
	}
	if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", At: time.Now().UTC().Truncate(time.Second)}); err != nil {
		t.Fatal(err)
	}
	fx.settle(t)
	fx.loseUploads(t, tk.Generation, keep)
	return tk.Generation, end
}

func (fx *genFixture) firstWake(t *testing.T) (*lease.Held, *lease.Take, string) {
	t.Helper()
	h := fx.acquire(t, time.Minute)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{First: true, Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "first.db")
	witnessExec(t, path, `PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`)
	return h, tk, path
}

// A box lost right after a snapshot was stored, before any upload was: the
// next start has every row the snapshot holds and replicates on from it. The
// same again on that generation, whose own start is a copied snapshot alone,
// and the rows of both are there.
func TestAStartFromASnapshotAlone(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	h, tk, path := fx.firstWake(t)
	g1, end := fx.lostAfterSnapshot(t, h, tk, path, 5, 0)

	h, tk, path = fx.takeOver(t)
	if got := rowsIn(t, path); got != 5 || tk.StartTXID != end {
		t.Fatalf("%d rows at %d from the snapshot, want 5 at %d", got, tk.StartTXID, end)
	}
	head, _, _ := fx.head(t)
	if head.CreatedBy.Writer != lease.WriterOneMoment || head.StartTXID != end {
		t.Fatalf("head.json %+v", head)
	}
	if !head.StartSnapshot {
		t.Fatalf("head.json does not say the start was a snapshot alone: %+v", head)
	}
	if head.History[0].Generation != g1 || head.History[0].Writer != lease.WriterOneMoment {
		t.Fatalf("history %+v", head.History[0])
	}
	_, end2 := fx.lostAfterSnapshot(t, h, tk, path, 3, 0)
	if end2 <= end {
		t.Fatalf("the second run ended at %d, the first at %d", end2, end)
	}

	h, tk, path = fx.takeOver(t)
	if got := rowsIn(t, path); got != 8 || tk.StartTXID != end2 {
		t.Fatalf("%d rows at %d, want 8 at %d", got, tk.StartTXID, end2)
	}
	// And a start that lost nothing goes on from there on uploads.
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	witnessExec(t, path, `INSERT INTO t (body) VALUES ('last')`)
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	fx.settle(t)
	if _, _, path = fx.takeOver(t); rowsIn(t, path) != 9 {
		t.Fatalf("%d rows, want 9", rowsIn(t, path))
	}
}

// The start died after its take, before it stored anything: its generation
// is the copied snapshot alone, and the next start still has it.
func TestAStartAfterOneThatStoredNothing(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	h, tk, path := fx.firstWake(t)
	_, end := fx.lostAfterSnapshot(t, h, tk, path, 5, 0)
	h, _, _ = fx.takeOver(t)
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, tk, path = fx.takeOver(t); rowsIn(t, path) != 5 || tk.StartTXID != end {
		t.Fatalf("%d rows at %d, want 5 at %d", rowsIn(t, path), tk.StartTXID, end)
	}
}

// list, verify and point end a generation where a start does, and a start
// from the point has what the operator accepted.
func TestTheOperatorSeesWhereAStartWouldEnd(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	h, tk, path := fx.firstWake(t)
	g1, end := fx.lostAfterSnapshot(t, h, tk, path, 5, 2)
	if end <= 2 {
		t.Fatalf("fixture: the snapshot ends at %d", end)
	}
	check := func(gen string) {
		t.Helper()
		got, err := lease.ListGenerations(ctx, fx.bucket, fx.loc, fx.region)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, g := range got.Generations {
			if g.Name == gen {
				if found = true; g.End != end {
					t.Fatalf("list says %s ends at %d, want %d", gen, g.End, end)
				}
			}
		}
		if !found {
			t.Fatalf("list lacks %s: %+v", gen, got.Generations)
		}
		if txid, err := fx.pointVerify(t)(ctx, gen); err != nil || txid != end {
			t.Fatalf("verify %s: %d, %v; want %d", gen, txid, err, end)
		}
	}
	check(g1)
	if _, err := fx.point(t, g1, 2, false); err == nil {
		t.Fatal("a point below the snapshot was accepted")
	}
	res, err := fx.point(t, g1, end, true)
	if err != nil || !res.LockWritten || res.OldReached != end {
		t.Fatalf("point: %+v, %v", res, err)
	}
	check(res.NewGeneration)
	// Pointing at the point, now with the first point in its history.
	if res, err = fx.point(t, res.NewGeneration, end, true); err != nil {
		t.Fatal(err)
	}
	if res, err = fx.point(t, res.Generation, end, true); err != nil {
		t.Fatalf("a point at a point in history: %v", err)
	}
	if _, tk, path = fx.takeOver(t); rowsIn(t, path) != 5 || tk.StartTXID != end {
		t.Fatalf("%d rows at %d, want 5 at %d", rowsIn(t, path), tk.StartTXID, end)
	}
}
