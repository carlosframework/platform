package console

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/release"
)

// The console-local keys are the claim packages' keys, for well-formed and
// malformed inputs alike. The hostclaim and hostops halves go when those
// packages are deleted; the literals stay.
func TestOfflineAbsenceKeysAreTheClaimKeys(t *testing.T) {
	for _, want := range []string{"control/hosts-backfill.json", hostops.BackfillKey} {
		if offlineBackfillKey != want {
			t.Fatalf("backfill key = %q, want %q", offlineBackfillKey, want)
		}
	}
	for _, c := range []struct{ acct, app string }{{"bab", "shop"}, {"BAB", "shop"}, {"bab", ""}, {"", "shop"}, {"bab", "../x"}} {
		got, ok := offlineAdmissionKey(c.acct, c.app)
		want, err := hostops.AdmissionKey(c.acct, c.app)
		if ok != (err == nil) || got != want {
			t.Errorf("admission key %q/%q = %q %v; hostops.AdmissionKey = %q %v", c.acct, c.app, got, ok, want, err)
		}
		if ok && got != "apps/"+c.acct+"/"+c.app+"/admission.json" {
			t.Errorf("admission key %q/%q = %q", c.acct, c.app, got)
		}
	}
}

// The local plan type is hostops.BackfillPlan field for field, and the
// local freeze check classifies every plan as hostops.CheckCreateFreeze
// does: nil, begun (ErrPending or ErrIdentity), or the read's own error.
func TestOfflineBackfillPlanReadsTheClaimPlan(t *testing.T) {
	sameShape(t, reflect.TypeOf(offlineBackfillPlan{}), reflect.TypeOf(hostops.BackfillPlan{}))
	fx, _ := instanceFixture(t, "code-offline-backfill")
	signed := func(p hostops.BackfillPlan) []byte {
		t.Helper()
		raw, err := release.SignRootEnvelope(release.RootSigner(fx.priv), p)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	full := hostops.BackfillPlan{V: 1, ID: "plan-1", Phase: "done", DirectoryRevision: 7, CreatedAt: time.Date(2026, 10, 1, 12, 0, 0, 5, time.UTC),
		Reports: map[string]string{"ie-box": "sha"}, Hosts: map[string]hostops.BackfillHost{offlineHost: {Key: "k", ETag: "e", Acquisition: "a", Region: "ie", Box: "ie-box"}}}
	variant := func(f func(*hostops.BackfillPlan)) []byte { p := full; f(&p); return signed(p) }
	cases := map[string][]byte{
		"done, full":      signed(full),
		"done, minimal":   signed(hostops.BackfillPlan{V: 1, ID: "plan-1", Phase: "done"}),
		"collecting":      variant(func(p *hostops.BackfillPlan) { p.Phase = "collecting" }),
		"adopting":        variant(func(p *hostops.BackfillPlan) { p.Phase = "adopting" }),
		"version 2":       variant(func(p *hostops.BackfillPlan) { p.V = 2 }),
		"no id":           variant(func(p *hostops.BackfillPlan) { p.ID = "" }),
		"not an envelope": []byte("not an envelope"),
	}
	ctx := context.Background()
	for name, raw := range cases {
		offlinePut(t, fx.rel, offlineBackfillKey, raw)
		local := offlineBackfillFreeze(ctx, fx.rel, fx.srv.cfg.ReleasePub)
		claim := hostops.CheckCreateFreeze(ctx, fx.rel, fx.srv.cfg.ReleasePub)
		begun := errors.Is(claim, hostops.ErrPending) || errors.Is(claim, hostops.ErrIdentity)
		if (local == nil) != (claim == nil) || errors.Is(local, errOfflineBackfillBegun) != begun {
			t.Errorf("%s: local %v, hostops %v", name, local, claim)
		}
	}
	if err := fx.rel.Delete(ctx, offlineBackfillKey); err != nil {
		t.Fatal(err)
	}
	if err := offlineBackfillFreeze(ctx, fx.rel, fx.srv.cfg.ReleasePub); err != nil {
		t.Fatalf("no plan = %v", err)
	}
	boom := errors.New("boom")
	if err := offlineBackfillFreeze(ctx, offlineFaultStore{fx.rel, offlineBackfillKey, boom}, fx.srv.cfg.ReleasePub); !errors.Is(err, boom) || errors.Is(err, errOfflineBackfillBegun) {
		t.Fatalf("unreadable plan = %v", err)
	}
}

func sameShape(t *testing.T, a, b reflect.Type) {
	t.Helper()
	if a.Kind() != b.Kind() {
		t.Fatalf("%v is a %v, %v a %v", a, a.Kind(), b, b.Kind())
	}
	switch a.Kind() {
	case reflect.Struct:
		if a.NumField() != b.NumField() {
			t.Fatalf("%v has %d fields, %v %d", a, a.NumField(), b, b.NumField())
		}
		for i := 0; i < a.NumField(); i++ {
			fa, fb := a.Field(i), b.Field(i)
			if fa.Name != fb.Name || fa.Tag != fb.Tag {
				t.Fatalf("%v field %d = %s %q, %v's = %s %q", a, i, fa.Name, fa.Tag, b, fb.Name, fb.Tag)
			}
			sameShape(t, fa.Type, fb.Type)
		}
	case reflect.Map:
		sameShape(t, a.Key(), b.Key())
		sameShape(t, a.Elem(), b.Elem())
	default:
		if a != b {
			t.Fatalf("%v != %v", a, b)
		}
	}
}

// offlineFaultStore fails every Get of one key.
type offlineFaultStore struct {
	release.Store
	key string
	err error
}

func (s offlineFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", s.err
	}
	return s.Store.Get(ctx, key)
}

// A claim object that is present but does not decode and validate as a
// claim is a 502, as it was before claims cleanup R1 (a valid one is a 409:
// TestOfflineStartRefusals); any failed read of the three objects is a 502
// and never an absence. Nothing is written either way.
func TestOfflineDoorAbsenceChecksRefuseAndFail(t *testing.T) {
	const body = `{"region":"uk"}`
	claimKey, err := hostclaim.Key(offlineHost)
	if err != nil {
		t.Fatal(err)
	}
	w := newOfflineWorld(t, oneEach...)
	for _, raw := range []string{"not json", `{}`, `{"v":1,"host":"other.example.com"}`} {
		offlinePut(t, w.fx.rel, claimKey, []byte(raw))
		w.refused(http.MethodPost, "", body, http.StatusBadGateway, "could not read the host claim")
		w.refused(http.MethodPost, "/stage", body, http.StatusBadGateway, "could not read the host claim")
	}
	if err := w.fx.rel.Delete(context.Background(), claimKey); err != nil {
		t.Fatal(err)
	}
	admission, _ := offlineAdmissionKey("bab", "shop")
	real := w.fx.srv.cfg.Releases
	for _, key := range []string{claimKey, admission, offlineBackfillKey} {
		w.fx.srv.cfg.Releases = offlineFaultStore{real, key, errors.New("boom")}
		w.refused(http.MethodPost, "", body, http.StatusBadGateway, "could not read the host claim")
		w.refused(http.MethodPost, "/stage", body, http.StatusBadGateway, "could not read the host claim")
	}
	w.fx.srv.cfg.Releases = real
	w.start()
}
