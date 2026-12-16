package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// Task 16 review: the fleet seed hold in one place (P1-1), and the sweep's
// two halves (P2-1, P3-1).

const holdHost = "woodstar.app"

// holdWorld is titogo (bab) with lifetimes on or off, a first-route claim on
// woodstar.app (the claim `domains attach` makes), and a fleet file seed's
// record at the same host, created through the seed doors' own create and
// aborted with FS-30 held in the replica: the hostname its box has not yet
// proved free.
func holdWorld(t *testing.T, on bool) (*consoleFixture, string, func(*testing.T) context.Context) {
	t.Helper()
	clock := useLifetimesClock(t)
	fx, member := instanceFixture(t, "code-hold")
	if on {
		turnLifetimesOn(t, fx.srv, clock)
	}
	ctxOf := func(t *testing.T) context.Context {
		if on {
			return onCtx(t, fx.srv)
		}
		return context.Background()
	}
	if _, _, err := domains.AttachClaim(context.Background(), fx.rel, domains.Claim{
		Host: holdHost, Account: "bab", App: "titogo", CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	life, err := fx.st.AppLife(OpsAccountID, "titogo")
	if err != nil || life == nil {
		t.Fatalf("app life: %v %v", life, err)
	}
	now := time.Now().UTC()
	rec := provision.Record{Schema: 1, Host: holdHost, Slug: "woodstar", App: "titogo", Account: "bab", Channel: "edge",
		Region: "fleet/pi", CreatedAt: now,
		Seed: &provision.SeedSource{ID: newSeedID(t), Kind: seeds.KindFile, State: seeds.StateReady,
			SHA256: strings.Repeat("a", 64), Bytes: 4, By: "alice@keymail.dev", At: now}}
	if err := fx.srv.createSeedRecord(ctxOf(t), testSigninHold(fx.srv), seedCreate{lifetime: life.Lifetime}, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordSeed(ctxOf(t), fx.rel, "bab", "titogo", holdHost,
		provision.SeedFail(rec.Seed.ID, fileSeedCopyInStorageCopy, provision.SeedHeldReplica)); err != nil {
		t.Fatal(err)
	}
	return fx, member, ctxOf
}

func holdRecord(t *testing.T, fx *consoleFixture) []byte {
	t.Helper()
	raw, _, err := fx.rel.Get(context.Background(), provision.RecordKey("bab", "titogo", holdHost))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return raw
}

func TestDomainDetachRefusesHeldFleetFileSeed(t *testing.T) {
	held := fleetSeedHeldSentence(holdHost, &provision.SeedSource{Reason: fileSeedCopyInStorageCopy, Held: provision.SeedHeldReplica})
	for _, on := range []bool{false, true} {
		mode := map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on]
		t.Run(mode+", the CLI door", func(t *testing.T) {
			fx, member, _ := holdWorld(t, on)
			// Detach is the owner's at the CLI door too (security hunt H4-M7).
			makeOwner(t, fx, "alice@keymail.dev")
			code, _, out := rawReq(t, http.MethodDelete, domainsURL(fx, "bab", "titogo")+"/"+holdHost, member, "")
			if code != http.StatusConflict || errorOf(t, out) != held {
				t.Fatalf("detach = %d %s, want 409 %q", code, out, held)
			}
			if holdRecord(t, fx) == nil {
				t.Fatal("the detach retired the held seed's record")
			}
			if _, err := domains.GetClaim(context.Background(), fx.rel, holdHost); err != nil {
				t.Fatalf("the claim went: %v", err)
			}
		})
		t.Run(mode+", the browser door", func(t *testing.T) {
			fx, _, _ := holdWorld(t, on)
			// The owner: instanceFixture's cliToken left alice signed in.
			fx.setUser("paul@keymail.dev")
			c := newBrowser(t)
			signUp(t, fx, c, "code-paul-detach")
			csrf := sessionToken(t, fx, c)
			status, _, body := postForm(t, c, fx.ts.URL+"/a/bab/apps/titogo/domains/detach",
				url.Values{"csrf": {csrf}, "host": {holdHost}, "confirm": {holdHost}})
			if status != http.StatusConflict || !strings.Contains(body, "woodstar.app keeps its hostname") {
				t.Fatalf("detach = %d, want 409 with the held sentence:\n%s", status, body)
			}
			if holdRecord(t, fx) == nil {
				t.Fatal("the detach retired the held seed's record")
			}
			if _, err := domains.GetClaim(context.Background(), fx.rel, holdHost); err != nil {
				t.Fatalf("the claim went: %v", err)
			}
		})
	}
}

// The primitive itself: retiring a held fleet file seed refuses, whoever
// asks; once the seeds door has moved it to rolled-back (after the box's
// proof), the finish retires it.
func TestRetireRefusesHeldFleetFileSeed(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on], func(t *testing.T) {
			fx, _, ctxOf := holdWorld(t, on)
			var held *fleetSeedHoldError
			err := fx.srv.retireInstanceRecord(ctxOf(t), testSigninHold(fx.srv), "bab", "titogo", holdHost, "test", "", retireAny)
			if !errors.As(err, &held) || held.Host != holdHost {
				t.Fatalf("retireInstanceRecord = %v, want the hold", err)
			}
			if on {
				err := fx.srv.retireRecordWithLifetime(ctxOf(t), testSigninHold(fx.srv), "bab", "titogo", holdHost, retireAny)
				if !errors.As(err, &held) {
					t.Fatalf("retireRecordWithLifetime = %v, want the hold", err)
				}
			}
			if holdRecord(t, fx) == nil {
				t.Fatal("a refused retirement removed the record")
			}
			rec, _, err := fx.srv.readRecord(ctxOf(t), "bab", "titogo", holdHost)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := provision.SetRecordSeed(ctxOf(t), fx.rel, "bab", "titogo", holdHost, provision.SeedRolledBack(rec.Seed.ID)); err != nil {
				t.Fatal(err)
			}
			if err := fx.srv.finishSeed(ctxOf(t), testSigninHold(fx.srv), "bab", "titogo", holdHost, rec.Seed.ID); err != nil {
				t.Fatal(err)
			}
			if holdRecord(t, fx) != nil {
				t.Fatal("the finish did not retire the rolled-back seed")
			}
		})
	}
}

// failingFleetList is the deployment store with a fleet listing that fails.
type failingFleetList struct{ release.Store }

func (failingFleetList) ListMod(context.Context, string) ([]release.KeyMod, error) {
	return nil, errors.New("listing unavailable")
}

// jobCtx is a context whose jobFailed calls are collected.
func jobCtx() (context.Context, *jobRun) {
	run := &jobRun{}
	return context.WithValue(context.Background(), jobRunKey{}, run), run
}

// P2-1: a fleet listing that fails costs only the fleet half.
func TestSeedsPassRegionHalfSurvivesFleetListingFailure(t *testing.T) {
	f := newFleetFileFixture(t)
	f.fx.srv.cfg.Releases = failingFleetList{Store: f.fx.srv.cfg.Releases}
	fleetID := f.fleetSeedRecord(t, fileHost, seeds.StateAborted, "", "", time.Now())
	// A region seed of another app at another host, aborted, with its
	// snapshot in the data bucket.
	regionID := newSeedID(t)
	const regionHost = "region.other.example.com"
	if err := provision.CreateRecord(context.Background(), f.fx.rel, provision.Record{Schema: 1, Host: regionHost, Slug: "region",
		App: "other", Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC(),
		Seed: &provision.SeedSource{ID: regionID, Kind: seeds.KindFile, State: seeds.StateAborted, By: "bob@example.com", At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	regionKey := seeds.SnapshotKey(regionHost, regionID)
	if _, err := f.data.Put(context.Background(), regionKey, []byte("snap"), ""); err != nil {
		t.Fatal(err)
	}
	ctx, run := jobCtx()
	f.fx.srv.seedsPass(ctx, time.Now())
	if _, _, err := f.data.Get(context.Background(), regionKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the region snapshot: %v, want it swept", err)
	}
	if !f.hasKey(t, fleetSnapshotOf(fileHost, fleetID)) {
		t.Fatal("a fleet snapshot was deleted with its listing failed")
	}
	if run.err == nil || !strings.Contains(run.err.Error(), "fleet seed snapshots") {
		t.Fatalf("job error = %v, want the fleet listing's", run.err)
	}
}

// P3-1: a console with no data bucket leaves region seeds alone in steps 4
// and 6, rather than failing on them every pass.
func TestSeedsPassWithoutSeedDataLeavesRegionSeeds(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	f.fx.srv.cfg.SeedData = nil
	now := time.Now()
	put := func(host, state string, at time.Time) {
		t.Helper()
		if err := provision.CreateRecord(context.Background(), f.fx.rel, provision.Record{Schema: 1, Host: host, Slug: "r",
			App: "other", Account: "bab", Channel: "stable", CreatedAt: now.UTC(),
			Seed: &provision.SeedSource{ID: newSeedID(t), Kind: seeds.KindFile, State: state, By: "bob@example.com", At: at}}); err != nil {
			t.Fatal(err)
		}
	}
	put("stuck.other.example.com", seeds.StateReserving, now.Add(-seedFileReserveTTL-time.Minute))
	put("back.other.example.com", seeds.StateRolledBack, now)
	ctx, run := jobCtx()
	f.fx.srv.seedsPass(ctx, now)
	if run.err != nil {
		t.Fatalf("job error = %v, want none", run.err)
	}
	for host, want := range map[string]string{"stuck.other.example.com": seeds.StateReserving, "back.other.example.com": seeds.StateRolledBack} {
		rec, err := provision.GetRecord(context.Background(), f.fx.rel, "bab", "other", host)
		if err != nil || rec.Seed.State != want {
			t.Fatalf("%s = %+v %v, want %s", host, rec.Seed, err, want)
		}
	}
}

// readThenWrite is the deployment store with one write slipped in just
// after the first Get of key: a record written between the legacy
// retire's read and its delete.
type readThenWrite struct {
	release.Store
	key   string
	write func(ctx context.Context, s release.Store)
	done  bool
}

func (r *readThenWrite) Get(ctx context.Context, key string) ([]byte, string, error) {
	raw, etag, err := r.Store.Get(ctx, key)
	if key == r.key && !r.done {
		r.done = true
		r.write(ctx, r.Store)
	}
	return raw, etag, err
}

func (r *readThenWrite) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, r.Store, key, etag)
}

// Round 2 P2-A: with lifetimes off the retire's delete is bound to the read
// the hold was asked of. A record written in between survives, and the
// detach answers "try again".
func TestLegacyRetireBindsDeleteToItsRead(t *testing.T) {
	fx, member := firstRouteFixture(t, "code-legacy-race")
	key := provision.RecordKey("bab", "titogo", holdHost)
	var written []byte
	fx.srv.cfg.Releases = &readThenWrite{Store: fx.rel, key: key, write: func(ctx context.Context, s release.Store) {
		raw, etag, err := s.Get(ctx, key)
		if err != nil {
			t.Error(err)
			return
		}
		written = []byte(strings.Replace(string(raw), `"channel":"edge"`, `"channel":"stable"`, 1))
		if _, err := s.Put(ctx, key, written, etag); err != nil {
			t.Error(err)
		}
	}}
	code, _, out := rawReq(t, http.MethodDelete, domainsURL(fx, "bab", "titogo")+"/"+holdHost, member, "")
	if code != http.StatusBadGateway || errorOf(t, out) != "could not detach the hostname — try again" {
		t.Fatalf("detach = %d %s, want 502 try again", code, out)
	}
	raw, _, err := fx.rel.Get(context.Background(), key)
	if err != nil || written == nil || string(raw) != string(written) {
		t.Fatalf("record = %s, %v; want the one written between the read and the delete", raw, err)
	}
	if _, err := domains.GetClaim(context.Background(), fx.rel, holdHost); err != nil {
		t.Fatalf("the claim went: %v", err)
	}
	// The primitive answers the conflict itself.
	fx.srv.cfg.Releases = &readThenWrite{Store: fx.rel, key: key, write: func(ctx context.Context, s release.Store) {
		_, etag, _ := s.Get(ctx, key)
		changed := []byte(strings.Replace(string(raw), `"channel":"stable"`, `"channel":"edge"`, 1))
		if _, err := s.Put(ctx, key, changed, etag); err != nil {
			t.Error(err)
		}
	}}
	if err := fx.srv.retireInstanceRecord(context.Background(), testSigninHold(fx.srv), "bab", "titogo", holdHost, "test", "", retireAny); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("retireInstanceRecord = %v, want ErrCASConflict", err)
	}
	// Absent is done.
	fx.srv.cfg.Releases = fx.rel
	if err := fx.srv.retireInstanceRecord(context.Background(), testSigninHold(fx.srv), "bab", "titogo", "absent.example.com", "test", "", retireAny); err != nil {
		t.Fatalf("an absent record = %v, want nil", err)
	}
}
