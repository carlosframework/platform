package hostops

import (
	"encoding/json"
	"errors"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/release"
	"testing"
)

func TestWakeRetryResetFinishRevokesGrantAndCannotFinishOtherKinds(t *testing.T) {
	for _, kind := range []string{RegistrationWakeRetryReset, "create"} {
		t.Run(kind, func(t *testing.T) {
			w, raw, clock := testWriter(t)
			seedAdmission(t, raw, "bab", "demo", openAdmission("app"))
			h, err := w.RegisterStart(t.Context(), "bab", "demo", "app", "reset", Registration{Kind: kind, Host: "x.example", Owner: testOwner, AppID: "app", Epoch: 1, Claim: SavedClaim{Absent: true}}, clock())
			if err != nil {
				t.Fatal(err)
			}
			err = h.FinishWakeRetryReset(t.Context())
			if kind != RegistrationWakeRetryReset {
				if !errors.Is(err, ErrPending) {
					t.Fatalf("finished %s with reset handle: %v", kind, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			grants := h.Lifecycle(t.Context()).Value(lifecycleGrantKey{}).([]lifecycleGrant)
			if live, err := grantLive(t.Context(), raw, grants[0]); err != nil || live {
				t.Fatalf("finished grant still live: %v %v", live, err)
			}
			if err := h.Renew(t.Context(), clock()); !errors.Is(err, ErrPending) {
				t.Fatalf("finished registration renewed: %v", err)
			}
			if err := w.SettleRegistration(t.Context(), "bab", "demo", "app", h.ID(), clock()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPurgeDrainsFailedWakeResetWithoutChangingServingClaim(t *testing.T) {
	w, raw, clock := testWriter(t)
	ctx := t.Context()
	seedAdmission(t, raw, "bab", "demo", openAdmission("app"))
	host := "x.example"
	nh := hostclaim.NewHolder{Family: "instance", Key: "apps/bab/demo/instances/x.example.json", Account: "bab", App: "demo", Host: host, Region: "ie", RecordRegion: "ie", CreatedAt: clock()}
	record := []byte(`{"schema":1,"host":"x.example","account":"bab","app":"demo","region":"ie","created_at":"2026-10-07T12:00:00Z"}`)
	o, err := hostclaim.Read(ctx, raw, host)
	if err != nil {
		t.Fatal(err)
	}
	o, err = hostclaim.Update(ctx, raw, o, hostclaim.BeginCreate(nh, record, "create", "console", clock()))
	if err != nil {
		t.Fatal(err)
	}
	o, err = hostclaim.Update(ctx, raw, o, hostclaim.CompleteCreate("create", "box"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := w.RegisterStart(ctx, "bab", "demo", "app", "reset", Registration{Kind: RegistrationWakeRetryReset, Host: host, Owner: testOwner, AppID: "app", Epoch: 1, Claim: SavedObservation(o), Incarnation: o.Claim.Holder.Incarnation, CreatedAt: clock()}, clock())
	if err != nil {
		t.Fatal(err)
	}
	tombstone := release.AppTombstoneKey("bab", "demo")
	tag, err := raw.Put(ctx, tombstone, []byte(`{}`), "")
	if err != nil {
		t.Fatal(err)
	}
	j := PurgeJournal{V: 1, Purge: Purge{ID: "purge", Phase: "reserved"}, AppID: "app", Account: "bab", App: "demo", Hosts: map[string]PurgeHost{}, Tombstone: PurgeObject{Key: tombstone, ETag: tag, Body: json.RawMessage(`{}`)}}
	if _, err := w.ReservePurge(ctx, j, testOwner, clock()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.BeginPurge(ctx, "bab", "demo", "app", "purge", testOwner); err != nil {
		t.Fatal(err)
	}
	if err := w.DrainPurgeRegistrations(ctx, "bab", "demo", "app", "purge", clock(), nil); !errors.Is(err, ErrPending) {
		t.Fatalf("live reset drained by purge: %v", err)
	}
	if err := h.FinishWakeRetryReset(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.DrainPurgeRegistrations(ctx, "bab", "demo", "app", "purge", clock(), nil); err != nil {
		t.Fatalf("failed reset blocked purge: %v", err)
	}
	fresh, err := hostclaim.Read(ctx, raw, host)
	if err != nil || fresh.ETag != o.ETag {
		t.Fatalf("draining reset mutated serving claim: %v", err)
	}
	j, _, err = ReadPurgeJournal(ctx, raw, "bab", "demo", "purge", "app")
	if err != nil || len(j.Hosts[host].Registrations["reset"]) == 0 || j.Hosts[host].FenceState != "" {
		t.Fatalf("registration was not journaled without a claim fence: %+v %v", j.Hosts[host], err)
	}
	adm, err := ReadAdmission(ctx, raw, "bab", "demo", "app")
	if err != nil || len(adm.Value.Registrations) != 0 {
		t.Fatalf("drained registration remains: %+v %v", adm.Value.Registrations, err)
	}
}
