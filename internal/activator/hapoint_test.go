package activator

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Task 14 R1 (Astra P1-1, Fable P2-1): after an operator's point
// (carlos ops ha-generations point) at a sibling generation that reached
// the same TXID as the marker with different contents, the marker's own
// box must not keep its local copy: the wake restores the pointed
// generation. DecideKeep alone passes (the marker's TXID, files generation
// and box are its), and so does the take's TXID, so only the generation
// the take read tells them apart.
func TestHAWakeAfterAPointRestoresThePointedGeneration(t *testing.T) {
	generationsBox(t, "on")
	s, e := haServiceEntry(t, "shop.example.com")
	s.insertRows(t, 0, 5)
	s.stopForTest(e)
	v := s.lockView(t)
	m := v.Lock.Release
	if m == nil || !m.Clean || !m.Gen || m.TXID == 0 {
		t.Fatalf("want a clean generations marker: %+v", v.Lock)
	}
	if h, _ := s.head(t); h.Generation != replicagen.Name(v.Lock.Generation) {
		t.Fatalf("fixture: head names %s, the marker's holder wrote %s", h.Generation, replicagen.Name(v.Lock.Generation))
	}

	// A sibling generation in head.json's history, reaching exactly the
	// marker's TXID with other rows.
	sib := replicagen.Name(40)
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, int(m.TXID))
	p, err := dbdoor.PlanFrom(context.Background(), lsfile.NewReplicaClient(dir), time.Time{})
	if err != nil || p.TXID != m.TXID {
		t.Fatalf("fixture: the sibling reaches %d (%v), want the marker's %d", p.TXID, err, m.TXID)
	}
	putFileReplica(t, s, replicagen.Prefix(s.loc(), sib), dir)
	h, _ := s.head(t)
	h.History = append(h.History, lease.HeadHistory{Generation: sib, CreatedAt: h.CreatedBy.At.Add(-2 * time.Hour), EndedAt: h.CreatedBy.At.Add(-time.Hour)})
	body, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	s.fx.PutObject(s.headKey(), body)

	verifyDir := t.TempDir()
	res, err := lease.PointGeneration(context.Background(), lease.PointRequest{Bucket: s.fx.Bucket, Loc: s.loc(),
		Generation: sib, TXID: m.TXID, Write: true,
		Verify: func(ctx context.Context, gen string) (uint64, error) {
			return lease.VerifyGeneration(ctx, s.fx.Bucket, s.loc(), "", gen, verifyDir)
		}})
	if err != nil || !res.HeadWritten || !res.LockWritten {
		t.Fatalf("point %+v: %v", res, err)
	}
	if got := s.lockView(t).Lock.Release; got == nil || got.TXID != m.TXID || got.Box != m.Box || !got.Clean {
		t.Fatalf("the point changed the marker's keep fields: %+v", got)
	}

	e, err = s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n, want := countRows(t, s.b.pathsFor(s.rt).dbPath), int(m.TXID)*dbdoortest.Rows; n != want {
		t.Fatalf("the wake serves %d rows, want the pointed generation's %d (5 is the kept local copy)", n, want)
	}
	if h, _ := s.head(t); h.Predecessor != sib {
		t.Fatalf("head after the wake %+v, want a take from %s", h, sib)
	}
	s.stopForTest(e)
}

// putFileReplica copies a litestream file replica (dir/ltx/<level>/<file>)
// under prefix in the S3 client's layout.
func putFileReplica(t *testing.T, s *haSvc, prefix, dir string) {
	t.Helper()
	levels, err := os.ReadDir(filepath.Join(dir, "ltx"))
	if err != nil {
		t.Fatal(err)
	}
	for _, lv := range levels {
		level, err := strconv.Atoi(lv.Name())
		if err != nil {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, "ltx", lv.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			body, err := os.ReadFile(filepath.Join(dir, "ltx", lv.Name(), f.Name()))
			if err != nil {
				t.Fatal(err)
			}
			s.fx.PutObject(fmt.Sprintf("%s%04x/%s", prefix, level, f.Name()), body)
		}
	}
}
