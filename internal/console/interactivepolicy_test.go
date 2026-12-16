package console

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// policyAccount is another account in st, with a sqid of its own (MoveApp
// carries mail state by sqid).
func policyAccount(t *testing.T, st *Store) int64 {
	t.Helper()
	id := testAccountID()
	if _, err := st.EnsureAccount(id, "mv"+strconv.FormatInt(id, 10), "Other", time.Now()); err != nil {
		t.Fatal(err)
	}
	return id
}

// policyApp is a store with one account holding app, and app's lifetime.
func policyApp(t *testing.T, app string) (*Store, int64, string) {
	t.Helper()
	st := openTestStore(t)
	id := tempStoreAccount(t, st)
	if _, err := st.CreateAppIn(id, app, "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	return st, id, mustLife(t, st, id, app).Lifetime
}

// strictPolicy is a non-default policy that no removal may leave behind.
var strictPolicy = InteractivePolicy{OwnerApproval: true, LimitSeconds: 30 * 60}

func mustPutPolicy(t *testing.T, st *Store, lifetime string, p InteractivePolicy) {
	t.Helper()
	if err := st.PutInteractivePolicy(context.Background(), lifetime, p, "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func policyOf(t *testing.T, st *Store, lifetime string) InteractivePolicy {
	t.Helper()
	p, err := st.InteractivePolicyOf(context.Background(), lifetime)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// policyOfApp is the policy in force for the app now under (account, app).
func policyOfApp(t *testing.T, st *Store, accountID int64, app string) InteractivePolicy {
	t.Helper()
	life, _, err := st.AppLifetime(context.Background(), accountID, app)
	if err != nil {
		t.Fatalf("lifetime of %s: %v", app, err)
	}
	return policyOf(t, st, life)
}

func policyRows(t *testing.T, st *Store, lifetime string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM interactive_policies WHERE lifetime = ?`, lifetime).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInteractivePolicyDefaultsGated(t *testing.T) {
	st, _, life := policyApp(t, "web")
	for _, l := range []string{life, "never-seen"} {
		p := policyOf(t, st, l)
		if p != (InteractivePolicy{}) || p.PasskeyOff {
			t.Fatalf("no row for %q gave %+v, want the gated defaults", l, p)
		}
	}
}

func TestInteractivePolicyValid(t *testing.T) {
	for _, c := range []struct {
		name   string
		p      InteractivePolicy
		owners int
		want   error
	}{
		{"defaults", InteractivePolicy{}, 1, nil},
		{"passkey off", InteractivePolicy{PasskeyOff: true}, 1, nil},
		{"owner with passkey off", InteractivePolicy{PasskeyOff: true, OwnerApproval: true}, 2, errPolicyOwnerNeedsPasskey},
		{"owner with one owner", InteractivePolicy{OwnerApproval: true}, 1, errPolicyOwnerNeedsTwoOwners},
		{"owner with two owners", InteractivePolicy{OwnerApproval: true}, 2, nil},
		{"4m", InteractivePolicy{LimitSeconds: 4 * 60}, 1, errPolicyLimitRange},
		{"6h1m", InteractivePolicy{LimitSeconds: 6*3600 + 60}, 1, errPolicyLimitRange},
		{"90s", InteractivePolicy{LimitSeconds: 90}, 1, errPolicyLimitRange},
		{"5m30s", InteractivePolicy{LimitSeconds: 330}, 1, errPolicyLimitRange},
		{"negative", InteractivePolicy{LimitSeconds: -60}, 1, errPolicyLimitRange},
		{"5m", InteractivePolicy{LimitSeconds: 5 * 60}, 1, nil},
		{"6h", InteractivePolicy{LimitSeconds: 6 * 3600}, 1, nil},
		{"none", InteractivePolicy{LimitSeconds: 0}, 1, nil},
	} {
		if err := c.p.Valid(c.owners); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Errorf("%s: Valid(%d) = %v, want %v", c.name, c.owners, err, c.want)
		}
	}
}

func TestInteractivePolicyLoosens(t *testing.T) {
	gated := InteractivePolicy{}
	owner := InteractivePolicy{OwnerApproval: true}
	limit := InteractivePolicy{LimitSeconds: 1800}
	for _, c := range []struct {
		name       string
		from, next InteractivePolicy
		want       bool
	}{
		{"same", gated, gated, false},
		{"passkey off", gated, InteractivePolicy{PasskeyOff: true}, true},
		{"passkey on", InteractivePolicy{PasskeyOff: true}, gated, false},
		{"owner off", owner, gated, true},
		{"owner on", gated, owner, false},
		{"limit raised", limit, InteractivePolicy{LimitSeconds: 3600}, true},
		{"limit removed", limit, gated, true},
		{"limit lowered", limit, InteractivePolicy{LimitSeconds: 600}, false},
		{"limit set", gated, limit, false},
		{"mixed tighten and loosen", owner, InteractivePolicy{LimitSeconds: 600}, true},
		{"owner on, limit lowered", limit, InteractivePolicy{OwnerApproval: true, LimitSeconds: 600}, false},
	} {
		if got := c.from.Loosens(c.next); got != c.want {
			t.Errorf("%s: %+v.Loosens(%+v) = %v, want %v", c.name, c.from, c.next, got, c.want)
		}
	}
}

// A put is keyed by a lifetime that names an app row; the zero value is the
// defaults, so it deletes the row rather than storing one.
func TestInteractivePolicyPutRoundTrip(t *testing.T) {
	st, _, life := policyApp(t, "web")
	mustPutPolicy(t, st, life, strictPolicy)
	if got := policyOf(t, st, life); got != strictPolicy {
		t.Fatalf("policy = %+v, want %+v", got, strictPolicy)
	}
	mustPutPolicy(t, st, life, InteractivePolicy{})
	if n := policyRows(t, st, life); n != 0 {
		t.Fatalf("zero policy left %d rows", n)
	}
	err := st.PutInteractivePolicy(context.Background(), "dead-lifetime", strictPolicy, "owner@example.com", time.Now())
	if !errors.Is(err, errAppLifetimeNone) {
		t.Fatalf("put on a lifetime with no app = %v, want errAppLifetimeNone", err)
	}
	if err := st.PutInteractivePolicy(context.Background(), "", strictPolicy, "owner@example.com", time.Now()); !errors.Is(err, errAppLifetimeNone) {
		t.Fatalf("put on the empty lifetime = %v, want errAppLifetimeNone", err)
	}
	if n := policyRows(t, st, "dead-lifetime"); n != 0 {
		t.Fatal("refused put wrote a row")
	}
}

// Trash keeps the row and its lifetime, so the policy survives a restore,
// whichever trash path hid it (spec §6.1, Astra R3 P1-1): otherwise an
// owner's CLI credential could drop owner approval and the limit by
// trashing and restoring, with no passkey.
func TestInteractivePolicySurvivesTrashRestore(t *testing.T) {
	for _, c := range []struct {
		name  string
		trash func(t *testing.T, st *Store, id int64, app string)
	}{
		{"TrashAppRow", func(t *testing.T, st *Store, id int64, app string) {
			if err := st.TrashAppRow(id, app, time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"TrashClaimAppRow", func(t *testing.T, st *Store, id int64, app string) {
			claimAppID(t, st, id, app, "inc-1")
			if ok, err := st.TrashClaimAppRow(id, app, "inc-1", time.Now()); err != nil || !ok {
				t.Fatalf("TrashClaimAppRow = %v, %v", ok, err)
			}
		}},
		{"MarkClaimAppRetired", func(t *testing.T, st *Store, id int64, app string) {
			claimAppID(t, st, id, app, "inc-1")
			if err := st.MarkClaimAppRetired(id, app, "inc-1", time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, id, life := policyApp(t, "web")
			mustPutPolicy(t, st, life, strictPolicy)
			c.trash(t, st, id, "web")
			if l := mustLife(t, st, id, "web"); !l.Trashed() || l.Lifetime != life {
				t.Fatalf("after trash: trashed=%v lifetime %q, want trashed and %q", l.Trashed(), l.Lifetime, life)
			}
			if _, trashed, err := st.AppLifetime(context.Background(), id, "web"); err != nil || !trashed {
				t.Fatalf("AppLifetime after trash = trashed %v, %v", trashed, err)
			}
			if got := policyOf(t, st, life); got != strictPolicy {
				t.Fatalf("trash dropped the policy: %+v", got)
			}
			if err := st.RestoreAppRow(id, "web"); err != nil {
				t.Fatal(err)
			}
			if got := policyOfApp(t, st, id, "web"); got != strictPolicy {
				t.Fatalf("restored app's policy = %+v, want %+v", got, strictPolicy)
			}
		})
	}
	t.Run("ExpireAppRow", func(t *testing.T) {
		st := openTestStore(t)
		id := tempStoreAccount(t, st)
		now := time.Now()
		if _, err := st.CreateTemporaryAppInRegion(id, "tmp-web", "owner@example.com", "", "", now, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		life := mustLife(t, st, id, "tmp-web").Lifetime
		mustPutPolicy(t, st, life, strictPolicy)
		if ok, err := st.ExpireAppRow(id, "tmp-web", now); err != nil || !ok {
			t.Fatalf("ExpireAppRow = %v, %v", ok, err)
		}
		if got := policyOf(t, st, life); got != strictPolicy {
			t.Fatalf("expiry dropped the policy: %+v", got)
		}
	})
}

// claimAppID gives the app row a claim-mode incarnation id.
func claimAppID(t *testing.T, st *Store, id int64, app, appID string) {
	t.Helper()
	if err := st.migrateClaimAppIdentity(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE apps SET app_id = ? WHERE account_id = ? AND app = ?`, appID, id, app); err != nil {
		t.Fatal(err)
	}
}

// Rename and move keep the app row's lifetime, so the policy follows the
// app with no copy, and the old name is back at the defaults.
func TestInteractivePolicyRenameMoveKeepLifetime(t *testing.T) {
	st, id, life := policyApp(t, "web")
	if err := st.RenameAppIn(id, "web", "www"); err != nil {
		t.Fatal(err)
	}
	if got := mustLife(t, st, id, "www").Lifetime; got != life {
		t.Fatalf("rename changed the lifetime: %q -> %q", life, got)
	}
	other := policyAccount(t, st)
	if err := st.MoveApp("www", id, other); err != nil {
		t.Fatal(err)
	}
	if got := mustLife(t, st, other, "www").Lifetime; got != life {
		t.Fatalf("move changed the lifetime: %q -> %q", life, got)
	}
}

func TestInteractivePolicyFollowsRename(t *testing.T) {
	st, id, life := policyApp(t, "web")
	mustPutPolicy(t, st, life, strictPolicy)
	if err := st.RenameAppIn(id, "web", "www"); err != nil {
		t.Fatal(err)
	}
	if got := policyOfApp(t, st, id, "www"); got != strictPolicy {
		t.Fatalf("renamed app's policy = %+v, want %+v", got, strictPolicy)
	}
	if _, _, err := st.AppLifetime(context.Background(), id, "web"); !errors.Is(err, errAppLifetimeNone) {
		t.Fatalf("old name still resolves: %v", err)
	}
	// The undo path puts the name back, and the policy with it.
	if err := st.UndoRenameAppIn(id, "www", "web"); err != nil {
		t.Fatal(err)
	}
	if got := policyOfApp(t, st, id, "web"); got != strictPolicy {
		t.Fatalf("undone rename's policy = %+v, want %+v", got, strictPolicy)
	}
	if err := st.RenameAppIn(id, "web", "www"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAppIn(id, "web", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := policyOfApp(t, st, id, "web"); got != (InteractivePolicy{}) {
		t.Fatalf("a new app under the old name inherited %+v", got)
	}
}

func TestInteractivePolicyFollowsMove(t *testing.T) {
	st, from, life := policyApp(t, "web")
	mustPutPolicy(t, st, life, strictPolicy)
	to := policyAccount(t, st)
	if err := st.MoveApp("web", from, to); err != nil {
		t.Fatal(err)
	}
	if got := policyOfApp(t, st, to, "web"); got != strictPolicy {
		t.Fatalf("moved app's policy = %+v, want %+v", got, strictPolicy)
	}
	if _, err := st.CreateAppIn(from, "web", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := policyOfApp(t, st, from, "web"); got != (InteractivePolicy{}) {
		t.Fatalf("a new app under the source's name inherited %+v", got)
	}
}

// Every path that deletes an app row ends its lifetime's policy, and the
// next app of that name starts at the defaults (spec §6.1, Fable R4 P2-2).
func TestInteractivePolicyEveryRemovalPath(t *testing.T) {
	const linkID = "0123456789ab"
	for _, c := range []struct {
		name   string
		create func(t *testing.T, st *Store, id int64, app string)
		remove func(t *testing.T, st *Store, id int64, app string)
	}{
		{name: "PurgeAppRow", remove: func(t *testing.T, st *Store, id int64, app string) {
			if err := st.TrashAppRow(id, app, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := st.PurgeAppRow(id, app); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "deleteLinkedAppRow",
			create: func(t *testing.T, st *Store, id int64, app string) {
				if ok, err := insertAppRow(st.db, newAppRow{AccountID: id, App: app, CreatedBy: "owner@example.com", CreatedAt: time.Now().Unix(), LinkID: linkID}); err != nil || !ok {
					t.Fatalf("linked app insert = %v, %v", ok, err)
				}
			},
			remove: func(t *testing.T, st *Store, id int64, app string) {
				if ok, err := st.deleteLinkedAppRow(context.Background(), id, app, linkID); err != nil || !ok {
					t.Fatalf("deleteLinkedAppRow = %v, %v", ok, err)
				}
			}},
		{name: "PurgeClaimAppRow", remove: func(t *testing.T, st *Store, id int64, app string) {
			claimAppID(t, st, id, app, "inc-1")
			if _, err := st.db.Exec(`UPDATE apps SET claim_op = 'op-1', deleted_at = 1 WHERE account_id = ? AND app = ?`, id, app); err != nil {
				t.Fatal(err)
			}
			if err := st.PurgeClaimAppRow(context.Background(), id, app, "inc-1", "op-1"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "ReapAccount", remove: func(t *testing.T, st *Store, id int64, app string) {
			if err := st.ReapAccount(id, time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := openTestStore(t)
			id := tempStoreAccount(t, st)
			if c.create != nil {
				c.create(t, st, id, "web")
			} else if _, err := st.CreateAppIn(id, "web", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			life := mustLife(t, st, id, "web").Lifetime
			mustPutPolicy(t, st, life, strictPolicy)
			// A second app's policy is not touched by the removal.
			if _, err := st.CreateAppIn(id, "api", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			keep := mustLife(t, st, id, "api").Lifetime
			mustPutPolicy(t, st, keep, strictPolicy)
			c.remove(t, st, id, "web")
			if n := policyRows(t, st, life); n != 0 {
				t.Fatalf("%s left the dead lifetime's policy row", c.name)
			}
			if c.name != "ReapAccount" && policyOf(t, st, keep) != strictPolicy {
				t.Fatalf("%s removed another app's policy", c.name)
			}
			if _, err := st.CreateAppIn(id, "web", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			next := mustLife(t, st, id, "web").Lifetime
			if next == life {
				t.Fatal("the recreated app kept the old lifetime")
			}
			if got := policyOf(t, st, next); got != (InteractivePolicy{}) {
				t.Fatalf("the next app of the name starts at %+v, want the defaults", got)
			}
		})
	}
}

// The demo expiry purge deletes the demo's app row; its lifetime's policy
// goes in the same transaction.
func TestInteractivePolicyDemoExpiryForgets(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	life := mustLife(t, s.store, d.AccountID, d.App).Lifetime
	mustPutPolicy(t, s.store, life, strictPolicy)
	now := time.Now()
	if err := s.store.TrashAppRow(d.AccountID, d.App, now); err != nil {
		t.Fatal(err)
	}
	if err := s.finishDemoPurge(t.Context(), d, now); err != nil {
		t.Fatal(err)
	}
	if l, err := s.store.AppLife(d.AccountID, d.App); err != nil || l != nil {
		t.Fatalf("demo purge left the app row: %+v, %v", l, err)
	}
	if n := policyRows(t, s.store, life); n != 0 {
		t.Fatal("demo purge left the dead lifetime's policy row")
	}
}

// An aborted demo claim deletes the target app row it reserved; that
// lifetime's policy goes with it.
func TestInteractivePolicyDemoClaimAbortForgets(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	if op.Target.Lifetime == "" {
		t.Fatal("claim op has no target lifetime")
	}
	mustPutPolicy(t, s.store, op.Target.Lifetime, strictPolicy)
	if err := s.finishDemoClaimAbort(t.Context(), testSigninHold(s), op); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.store.AppLife(op.Target.AccountID, op.Target.App); l != nil {
		t.Fatal("abort left the target app row")
	}
	if n := policyRows(t, s.store, op.Target.Lifetime); n != 0 {
		t.Fatal("claim abort left the dead lifetime's policy row")
	}
}

// The sweep prunes policy rows whose lifetime no longer names an app row,
// for any removal path that did not forget them itself.
func TestInteractivePolicySweepPrunesDeadLifetime(t *testing.T) {
	st, _, life := policyApp(t, "web")
	mustPutPolicy(t, st, life, strictPolicy)
	if _, err := st.db.Exec(`INSERT INTO interactive_policies (lifetime, owner_approval, updated_at, updated_by) VALUES ('dead-lifetime', 1, 1, 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := st.SweepInteractive(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := policyRows(t, st, "dead-lifetime"); n != 0 {
		t.Fatal("sweep kept a dead lifetime's policy")
	}
	if got := policyOf(t, st, life); got != strictPolicy {
		t.Fatalf("sweep touched a live app's policy: %+v", got)
	}
}

func TestInteractivePolicyChangeApply(t *testing.T) {
	on, off, limit := true, false, 600
	base := InteractivePolicy{OwnerApproval: true, LimitSeconds: 1800}
	if got := (InteractivePolicyChange{}).Apply(base); got != base {
		t.Fatalf("empty change = %+v", got)
	}
	got := InteractivePolicyChange{PasskeyOff: &on, OwnerApproval: &off, LimitSeconds: &limit}.Apply(base)
	if got != (InteractivePolicy{PasskeyOff: true, LimitSeconds: 600}) {
		t.Fatalf("full change = %+v", got)
	}
	// A passkey-off change applied over owner approval that landed
	// meanwhile keeps it, and the rules then refuse the result.
	if got := (InteractivePolicyChange{PasskeyOff: &on}).Apply(base); got.Valid(2) == nil {
		t.Fatalf("%+v passed the rules", got)
	}
}

// The run sweep's housekeeping pass runs the interactive sweep.
func TestInteractivePolicyRunSweepPrunes(t *testing.T) {
	fx := runFixture(t)
	if _, err := fx.st.db.Exec(`INSERT INTO interactive_policies (lifetime, owner_approval, updated_at, updated_by) VALUES ('dead-lifetime', 1, 1, 'x')`); err != nil {
		t.Fatal(err)
	}
	fx.srv.runSweep(context.Background(), time.Now())
	if n := policyRows(t, fx.st, "dead-lifetime"); n != 0 {
		t.Fatal("run sweep kept a dead lifetime's policy")
	}
}
