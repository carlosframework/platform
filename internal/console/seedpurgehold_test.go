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

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// Every retirement entrance waits for a fleet file seed's box (plan R1-1):
// the Trash page's purge (lifetimes on and off), the expiry pass's early
// purge and the trash sweep. The fleet's box is offline throughout, and its
// replica objects (in the fleet's own bucket, which the console never sees)
// are left: only the box's rolledback report frees the app.

const fleetHeldHost = "held.shop.example.com"

// purgeHoldWorld is shop (bab) with lifetimes on or off, a fleet-placed
// file seed at fleetHeldHost in state, and shop trashed at trashedAt.
func purgeHoldWorld(t *testing.T, on bool, state string, trashedAt time.Time) lifetimesFx {
	t.Helper()
	var l lifetimesFx
	if on {
		l = newLtOn(t).lifetimesFx
	} else {
		l = newLifetimesFx(t)
	}
	rec := provision.Record{Schema: 1, Host: fleetHeldHost, Slug: "held", App: ltApp, Account: "bab", Channel: "stable",
		Region: "fleet/pi", CreatedAt: time.Now().UTC(),
		Seed: &provision.SeedSource{ID: newSeedID(t), Kind: seeds.KindFile, State: state, Reason: fileSeedCopyInStorageCopy,
			Held: provision.SeedHeldReplica, SHA256: strings.Repeat("a", 64), Bytes: 4, By: "alice@keymail.dev", At: time.Now().UTC()}}
	if state != seeds.StateAborted {
		rec.Seed.Reason, rec.Seed.Held = "", ""
	}
	if err := provision.CreateRecord(context.Background(), l.fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	if err := release.TrashApp(context.Background(), l.fx.rel, "bab", ltApp, "paul@keymail.dev", trashedAt); err != nil {
		t.Fatal(err)
	}
	if err := l.fx.st.TrashAppRow(OpsAccountID, ltApp, trashedAt); err != nil {
		t.Fatal(err)
	}
	return l
}

func heldRecordStands(t *testing.T, l lifetimesFx) bool {
	t.Helper()
	_, _, err := l.fx.rel.Get(context.Background(), provision.RecordKey("bab", ltApp, fleetHeldHost))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func shopMarkerStands(t *testing.T, l lifetimesFx) bool {
	t.Helper()
	tomb, err := release.ReadAppTombstone(context.Background(), l.fx.rel, "bab", ltApp)
	if err != nil {
		t.Fatal(err)
	}
	return tomb != nil
}

// browserPurge runs the Trash page's "Delete now" for shop through its
// passkey step-up, and answers the flash it set ("kind|message").
func browserPurge(t *testing.T, l lifetimesFx, code string) string {
	t.Helper()
	c := newBrowser(t)
	signUp(t, l.fx, c, code)
	csrf := sessionToken(t, l.fx, c)
	status, loc, _ := postForm(t, c, l.fx.u("/trash/delete"), urlValues("csrf", csrf, "app", ltApp, "confirm", ltApp))
	if status != http.StatusSeeOther {
		t.Fatalf("purge = %d", status)
	}
	if status, _, body := completeStepUp(t, l.fx, c, loc); status != http.StatusSeeOther {
		t.Fatalf("resumed purge = %d %s", status, body)
	}
	u, _ := url.Parse(l.fx.ts.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == flashCookie {
			v, err := url.QueryUnescape(ck.Value)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
	}
	return ""
}

func TestPurgeAppRefusesHeldFleetFileSeed(t *testing.T) {
	for _, on := range []bool{false, true} {
		name := map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on]
		t.Run(name, func(t *testing.T) {
			for _, state := range []string{seeds.StateReserving, seeds.StateReady, seeds.StateAborted} {
				l := purgeHoldWorld(t, on, state, time.Now())
				want := "err|shop can’t be deleted permanently until its fleet box has cleaned up " + fleetHeldHost + "."
				if got := browserPurge(t, l, "code-held-"+state); got != want {
					t.Fatalf("%s: flash = %q, want %q", state, got, want)
				}
				if !heldRecordStands(t, l) || !shopMarkerStands(t, l) {
					t.Fatalf("%s: the purge removed something: record %v, marker %v", state, heldRecordStands(t, l), shopMarkerStands(t, l))
				}
				if life, _ := l.fx.st.AppLife(OpsAccountID, ltApp); life == nil {
					t.Fatalf("%s: the app row went", state)
				}
			}
		})
	}
}

func TestPurgeAppProceedsAfterRolledBack(t *testing.T) {
	for _, on := range []bool{false, true} {
		name := map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on]
		t.Run(name, func(t *testing.T) {
			for _, state := range []string{seeds.StateRolledBack, seeds.StatePlaced} {
				l := purgeHoldWorld(t, on, state, time.Now())
				if got := browserPurge(t, l, "code-proceeds-"+state); !strings.HasPrefix(got, "ok|") {
					t.Fatalf("%s: flash = %q, want the purge done", state, got)
				}
				if heldRecordStands(t, l) || shopMarkerStands(t, l) {
					t.Fatalf("%s: the purge left the record (%v) or the marker (%v)", state, heldRecordStands(t, l), shopMarkerStands(t, l))
				}
			}
		})
	}
}

func TestTrashExpirySkipsAppWithHeldFleetFileSeed(t *testing.T) {
	ctx := context.Background()
	for _, on := range []bool{false, true} {
		name := map[bool]string{false: "lifetimes off", true: "lifetimes on"}[on]
		t.Run(name+", the expiry pass's early purge", func(t *testing.T) {
			l := purgeHoldWorld(t, on, seeds.StateAborted, time.Now())
			tomb, _ := release.ReadAppTombstone(ctx, l.fx.rel, "bab", ltApp)
			if _, err := l.fx.st.db.Exec(`UPDATE apps SET purge_for = ?, purge_after = ? WHERE app = ?`, tomb.DeletedAt.Unix(), tomb.DeletedAt.Unix()+1, ltApp); err != nil {
				t.Fatal(err)
			}
			now := tomb.DeletedAt.Add(time.Hour)
			if !l.fx.srv.lifetimesIteration(ctx, "expiry pass", true, false, func(ctx context.Context) { l.fx.srv.expiryPass(ctx, now) }) {
				t.Fatal("the expiry pass did not run")
			}
			if !heldRecordStands(t, l) || !shopMarkerStands(t, l) {
				t.Fatal("the early purge removed something")
			}
			if life, _ := l.fx.st.AppLife(OpsAccountID, ltApp); life == nil {
				t.Fatal("the early purge released the name")
			}
		})
		t.Run(name+", the trash sweep", func(t *testing.T) {
			old := time.Now().Add(-31 * 24 * time.Hour)
			l := purgeHoldWorld(t, on, seeds.StateAborted, old)
			if err := l.fx.st.PurgeAppRow(OpsAccountID, ltApp); err != nil {
				t.Fatal(err)
			}
			if !l.fx.srv.lifetimesIteration(ctx, "expiry pass", true, false, func(ctx context.Context) { l.fx.srv.expiryPass(ctx, time.Now()) }) {
				t.Fatal("the expiry pass did not run")
			}
			if !heldRecordStands(t, l) || !shopMarkerStands(t, l) {
				t.Fatal("the trash sweep removed something")
			}
		})
	}
}
