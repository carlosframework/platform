package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// Slice 3's whole-branch review fixes.

// P2-1: an app holding an unfinished fleet file seed is not trashed (its
// box skips a trashed app's records, so the seed could never be rolled
// back and the app never purged). Deleting the instance first, then the
// box's rollback and the finish, lets the trash through.
func TestTrashAppRefusesHeldFleetFileSeed(t *testing.T) {
	f := newFleetFileFixture(t)
	// Trash is the owner's at the CLI door too (security hunt H4-M2).
	makeOwner(t, f.fx, "alice@keymail.dev")
	ctx := context.Background()
	id := f.fleetSeedRecord(t, fileHost, seeds.StateAborted, "", "", time.Now())
	trash := func() (int, string) {
		code, _, out := rawReq(t, http.MethodPost, f.fx.ts.URL+"/api/cli/apps/bab/"+fromApp+"/delete", f.token, "")
		return code, out
	}
	want := fmt.Sprintf(fileSeedTrashHeldCopy, fromApp, fileHost)
	if want != "shop can’t be moved to the trash until its fleet box has cleaned up push.shop.example.com. Delete each with carlos instances delete, then try again." {
		t.Fatalf("FS-39 = %q", want)
	}
	if code, out := trash(); code != http.StatusConflict || errorOf(t, out) != want {
		t.Fatalf("trash = %d %s, want 409 FS-39", code, out)
	}
	if tomb, err := release.ReadAppTombstone(ctx, f.fx.rel, "bab", fromApp); err != nil || tomb != nil {
		t.Fatalf("marker = %+v %v, want none", tomb, err)
	}
	if life, _ := f.fx.st.AppLife(OpsAccountID, fromApp); life == nil || life.Trashed() {
		t.Fatalf("app row = %+v, want it live", life)
	}
	// The expiry pass's trash asks the same.
	if _, err := f.fx.st.db.Exec(`UPDATE apps SET expires_at = ? WHERE app = ?`, time.Now().Add(-time.Hour).Unix(), fromApp); err != nil {
		t.Fatal(err)
	}
	f.fx.srv.expiryPass(ctx, time.Now())
	if tomb, _ := release.ReadAppTombstone(ctx, f.fx.rel, "bab", fromApp); tomb != nil {
		t.Fatal("the expiry pass trashed an app holding a fleet file seed")
	}
	if _, err := f.fx.st.db.Exec(`UPDATE apps SET expires_at = 0 WHERE app = ?`, fromApp); err != nil {
		t.Fatal(err)
	}
	// The box rolls it back (through the seeds door), and the finish frees
	// the host: the trash goes through.
	if _, err := provision.SetRecordSeed(ctx, f.fx.rel, "bab", fromApp, fileHost, provision.SeedRolledBack(id)); err != nil {
		t.Fatal(err)
	}
	if err := f.fx.srv.finishSeed(ctx, testSigninHold(f.fx.srv), "bab", fromApp, fileHost, id); err != nil {
		t.Fatal(err)
	}
	if code, out := trash(); code != http.StatusOK {
		t.Fatalf("trash after the finish = %d %s", code, out)
	}
	if tomb, err := release.ReadAppTombstone(ctx, f.fx.rel, "bab", fromApp); err != nil || tomb == nil {
		t.Fatalf("marker = %+v %v, want it written", tomb, err)
	}
}

// failingDataList is a data bucket whose listing fails.
type failingDataList struct{ release.Store }

func (failingDataList) ListMod(context.Context, string) ([]release.KeyMod, error) {
	return nil, errors.New("listing unavailable")
}

// P2-2: a region listing that fails costs only the region half.
func TestSeedsPassFleetHalfSurvivesRegionListingFailure(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	f.fx.srv.cfg.SeedData = failingDataList{Store: f.data}
	fleetID := f.fleetSeedRecord(t, fileHost, seeds.StateAborted, "", "", time.Now())
	now := time.Now()
	// A region reservation long stale: with the region half off it is left.
	if err := provision.CreateRecord(context.Background(), f.fx.rel, provision.Record{Schema: 1, Host: "stuck.other.example.com", Slug: "stuck",
		App: "other", Account: "bab", Channel: "stable", CreatedAt: now.UTC(),
		Seed: &provision.SeedSource{ID: newSeedID(t), Kind: seeds.KindFile, State: seeds.StateReserving, By: "bob@example.com", At: now.Add(-seedFileReserveTTL - time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	ctx, run := jobCtx()
	f.fx.srv.seedsPass(ctx, now)
	if f.hasKey(t, fleetSnapshotOf(fileHost, fleetID)) {
		t.Fatal("the fleet half did not run past a region listing failure")
	}
	if run.err == nil || !strings.Contains(run.err.Error(), "list snapshots") {
		t.Fatalf("job error = %v, want the region listing's", run.err)
	}
	rec, err := provision.GetRecord(context.Background(), f.fx.rel, "bab", "other", "stuck.other.example.com")
	if err != nil || rec.Seed.State != seeds.StateReserving {
		t.Fatalf("region reservation = %+v %v, want it left reserving", rec, err)
	}
}

// P3-2: a placed or aborted fleet file seed's snapshot is deleted by its
// record's own key even when its app is no longer listed on a fleet.
func TestSeedsPassCondemnsFleetSnapshotByRecord(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	ctx := context.Background()
	put := func(host, state string) string {
		t.Helper()
		id := newSeedID(t)
		if err := provision.CreateRecord(ctx, f.fx.rel, provision.Record{Schema: 1, Host: host, Slug: "x", App: "other", Account: "bab",
			Channel: "stable", Region: "fleet/" + seedFleet, CreatedAt: time.Now().UTC(),
			Seed: &provision.SeedSource{ID: id, Kind: seeds.KindFile, State: state, By: "bob@example.com", At: time.Now()}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.fx.rel.Put(ctx, seeds.FleetSnapshotKey("bab", "other", host, id), []byte("snap"), ""); err != nil {
			t.Fatal(err)
		}
		return id
	}
	placed := put("placed.other.example.com", seeds.StatePlaced)
	aborted := put("aborted.other.example.com", seeds.StateAborted)
	ready := put("ready.other.example.com", seeds.StateReady)
	f.fx.srv.seedsPass(ctx, time.Now())
	for host, c := range map[string]struct {
		id   string
		gone bool
	}{"placed.other.example.com": {placed, true}, "aborted.other.example.com": {aborted, true}, "ready.other.example.com": {ready, false}} {
		_, _, err := f.fx.rel.Get(ctx, seeds.FleetSnapshotKey("bab", "other", host, c.id))
		if gone := errors.Is(err, os.ErrNotExist); gone != c.gone {
			t.Errorf("%s: snapshot gone %v, want %v (%v)", host, gone, c.gone, err)
		}
	}
}

// P3-1: the hold is asked of the stored body, so a body the record's own
// decode rejects is still held; one the hold cannot classify while it
// carries a seed is refused, and one with no seed at all is not.
func TestRetireHoldsAnUndecodableSeedRecord(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on], func(t *testing.T) {
			fx, _, ctxOf := holdWorld(t, on)
			key := provision.RecordKey("bab", "titogo", holdHost)
			put := func(body string) {
				t.Helper()
				_, etag, err := fx.rel.Get(context.Background(), key)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				if _, err := fx.rel.Put(context.Background(), key, []byte(body), etag); err != nil {
					t.Fatal(err)
				}
			}
			// A held seed in a body the full decode rejects (schema 0, no
			// account) is still the hold's.
			put(`{"host":"` + holdHost + `","region":"fleet/pi","seed":{"id":"sd_x","kind":"file","state":"aborted"}}`)
			var held *fleetSeedHoldError
			if err := fx.srv.retireInstanceRecord(ctxOf(t), testSigninHold(fx.srv), "bab", "titogo", holdHost, "test", "", retireAny); !errors.As(err, &held) {
				t.Fatalf("an undecodable held seed = %v, want the hold", err)
			}
			// A seed the hold cannot read: refused.
			put(`{"host":"` + holdHost + `","seed":"garbled"}`)
			if err := fx.srv.retireInstanceRecord(ctxOf(t), testSigninHold(fx.srv), "bab", "titogo", holdHost, "test", "", retireAny); !errors.Is(err, errFleetSeedUnclassified) {
				t.Fatalf("an unclassifiable seed = %v, want errFleetSeedUnclassified", err)
			}
			if holdRecord(t, fx) == nil {
				t.Fatal("a refused retirement removed the record")
			}
			// No seed at all: corrupt, and retired as before.
			put(`not json`)
			if err := fx.srv.retireInstanceRecord(ctxOf(t), testSigninHold(fx.srv), "bab", "titogo", holdHost, "test", "", retireAny); err != nil {
				t.Fatalf("a corrupt body with no seed = %v, want it retired", err)
			}
		})
	}
}
