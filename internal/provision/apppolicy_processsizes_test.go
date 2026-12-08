package provision

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const psCol = "mail-jobs=8g,sidekiq=12g"

func psSizes() map[string]string { return map[string]string{"sidekiq": "12g", "mail-jobs": "8g"} }

// TestPolicyColsProcessSizes: the process_sizes column follows the same
// failure classes as the other policy columns, and the egress and size
// columns of each case are what they were before the column existed.
func TestPolicyColsProcessSizes(t *testing.T) {
	now := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	created := now.Add(-24 * time.Hour)
	rec := Record{Schema: 1, Host: policyHost, App: "shop", Account: "abc", CreatedAt: created}
	pol := &apppolicy.Policy{V: 1, Account: "abc", App: "shop", Revision: 1, SignedAt: now,
		EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large", ProcessSizes: psSizes()}
	exp := now.Add(apppolicy.Lifetime).Unix()

	d := demo.Descriptor{ID: "dm_x", Host: policyHost, Lifetime: "life", ExpiresAt: now.Add(time.Hour).Unix()}
	demoRec := rec
	demoRec.Demo = &d
	demoPol := &apppolicy.Policy{V: 1, Account: "abc", App: "shop", Revision: 1, SignedAt: now,
		Demo: &d, EgressMode: "deny-all", DefaultSize: "small", ProcessSizes: psSizes()}

	for _, c := range []struct {
		name string
		r    policyRead
		rec  Record
		want appPolicyCols
	}{
		{"verified", policyRead{p: pol, state: policyAbsentKnown}, rec,
			appPolicyCols{EgressAllow: "10.0.5.20", Size: "large", ProcessSizes: psCol, ExpiresAt: exp, Known: true}},
		{"verified without", policyRead{p: &apppolicy.Policy{V: 1, Account: "abc", App: "shop", Revision: 1, SignedAt: now,
			EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}, state: policyAbsentKnown}, rec,
			appPolicyCols{EgressAllow: "10.0.5.20", Size: "large", ExpiresAt: exp, Known: true}},
		{"absent", policyRead{state: policyAbsentKnown}, rec, appPolicyCols{Known: true}},
		{"refused", policyRead{state: policyRefused, err: release.ErrRefused}, rec, appPolicyCols{Known: true}},
		{"unverifiable", policyRead{state: policyUnverifiable, err: apppolicy.ErrUnverifiable}, rec, appPolicyCols{Known: true}},
		{"expired", policyRead{state: policyExpired, err: apppolicy.ErrExpired}, rec, appPolicyCols{Known: true}},
		{"transient", policyRead{state: policyTransient, err: errors.New("blip")}, rec, appPolicyCols{}},
		{"demo", policyRead{p: demoPol, state: policyAbsentKnown}, demoRec,
			appPolicyCols{Size: "small", ExpiresAt: exp, Known: true}},
	} {
		if got := policyColsFor(c.r, c.rec); got != c.want {
			t.Errorf("%s: policyColsFor = %+v, want %+v", c.name, got, c.want)
		}
	}

	// policyTransient leaves an existing row's process sizes as they are
	// while its own expiry is ahead, and clears them with the others once
	// it has passed, or when the row carries them with no expiry at all.
	transient := map[[2]string]policyRead{{"abc", "shop"}: {state: policyTransient, err: errors.New("blip")}}
	row := registry.Route{Host: policyHost, ProcessSizes: psCol, PolicyExpiresAt: strconv.FormatInt(exp, 10)}
	if got := newPolicyPass(transient, now).forRow(rec, row); got.Known {
		t.Fatalf("transient read, live row: forRow = %+v, want unknown (kept)", got)
	}
	if got := newPolicyPass(transient, now.Add(apppolicy.Lifetime)).forRow(rec, row); got != (appPolicyCols{Known: true}) {
		t.Fatalf("transient read, row past its expiry: forRow = %+v, want cleared", got)
	}
	row.PolicyExpiresAt = ""
	if got := newPolicyPass(transient, now).forRow(rec, row); got != (appPolicyCols{Known: true}) {
		t.Fatalf("transient read, process sizes with no expiry: forRow = %+v, want cleared", got)
	}
}

// TestConvergeMovesOnProcessSizes: a change of the process_sizes column
// alone is a policy move: one SetPolicy and one PolicyChanged (the agent's
// noteSizeChanged), in both directions. A mint carries the column.
func TestConvergeMovesOnProcessSizes(t *testing.T) {
	fx := newPolicyFixture(t)
	base := apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}
	fx.putPolicy(fx.policy(1, base))
	fx.putRecord(fx.record(policyHost))
	fx.run()
	exp := fx.now.Add(apppolicy.Lifetime).Unix()
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", exp)
	wantProcessSizesCol(t, fx.row(policyHost), "")

	sized := base
	sized.ProcessSizes = psSizes()
	fx.putPolicy(fx.policy(2, sized))
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", exp)
	wantProcessSizesCol(t, fx.row(policyHost), psCol)
	if got := fx.changedHosts(); !slices.Equal(got, []string{policyHost}) {
		t.Fatalf("PolicyChanged = %v, want [%s] once", got, policyHost)
	}

	// The same policy again: nothing moves.
	fx.run()
	if got := fx.changedHosts(); len(got) != 1 {
		t.Fatalf("PolicyChanged on an unchanged pass: %v", got)
	}

	// A dry run reports and writes nothing.
	fx.putPolicy(fx.policy(3, base))
	fx.cfg.DryRun = true
	fx.run()
	wantProcessSizesCol(t, fx.row(policyHost), psCol)
	if got := fx.changedHosts(); len(got) != 1 {
		t.Fatalf("PolicyChanged in a dry run: %v", got)
	}
	fx.cfg.DryRun = false

	// Back to none.
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", exp)
	wantProcessSizesCol(t, fx.row(policyHost), "")
	if got := fx.changedHosts(); !slices.Equal(got, []string{policyHost, policyHost}) {
		t.Fatalf("PolicyChanged = %v, want [%s] twice", got, policyHost)
	}

	// A new instance is minted with the column.
	fx.putPolicy(fx.policy(4, sized))
	const second = "shop-b.example.com"
	fx.putRecord(fx.record(second))
	fx.run()
	wantProcessSizesCol(t, fx.row(second), psCol)
	wantProcessSizesCol(t, fx.row(policyHost), psCol)
}

func wantProcessSizesCol(t *testing.T, rt registry.Route, want string) {
	t.Helper()
	if rt.ProcessSizes != want {
		t.Fatalf("%s process_sizes = %q, want %q", rt.Host, rt.ProcessSizes, want)
	}
}
