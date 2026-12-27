package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
)

// The two gaps settled before managed fleets are open to customers: a
// restored console database that forgot a delivered key (#2157), and an
// account deleted while its managed boxes run.

func credentialReason(t *testing.T, s *Server) [2]string {
	t.Helper()
	var st, reason string
	if err := s.store.db.QueryRow(`SELECT credential_state,credential_reason FROM managed_fleet_storage WHERE fleet='production'`).Scan(&st, &reason); err != nil {
		t.Fatal(err)
	}
	return [2]string{st, reason}
}

// The database is restored from a backup taken when the box was only
// reserved. Its machine has since launched, enrolled and been handed a key.
func TestManagedRestoredDatabaseKeepsARunningBoxKey(t *testing.T) {
	ctx := context.Background()
	s, p, now := managedE2E(t, 1)
	backup := inferenceSnapshot(t, s.store)
	e2ePass(t, s, now)
	b := e2eBoxes(t, s)[0]
	e2eEnrol(t, s, b)
	keys := managedDeliveredSet(t, s)
	if len(keys) != 1 {
		t.Fatalf("delivered = %v, want one", keys)
	}
	key, storage := keys[0], s.cfg.ManagedStorage.(*fleetstore.Fake)

	restored, err := Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restored.Close() })
	s.store = restored
	if got := managedDeliveredSet(t, s); len(got) != 0 {
		t.Fatalf("the backup already records %v", got)
	}
	for i := range 5 {
		// A pass may report the refusal; what it must not do is delete.
		_ = s.RunManagedFleetsPass(ctx, now.Add(time.Duration(i)*time.Hour))
		if !storage.KeyLive("production", key) {
			t.Fatalf("pass %d deleted the running box's key", i)
		}
	}
	if _, err := s.managedFleetCredentials(ctx, "production", "abc"); !errors.Is(err, errManagedUnknownKeyLive) || !errors.Is(err, errManagedNeedsOperator) {
		t.Fatalf("rotation = %v, want the unknown-key refusal", err)
	}
	want := [2]string{managedNeedsOperator, managedReasonUnknownKeyLive}
	if got := credentialReason(t, s); got != want {
		t.Fatalf("state = %v", got)
	}
	if out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", "")); out.CredentialReason != managedReasonUnknownKeyLive {
		t.Fatalf("show reason = %q", out.CredentialReason)
	}
	// No machine listed is not proof either: a listing can lag.
	for _, m := range managedGapMachines(t, s) {
		if err := p.Terminate(ctx, m.Region, m.CloudID, m.Identity); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.managedFleetCredentials(ctx, "production", "abc"); !errors.Is(err, errManagedUnknownKeyLive) || !storage.KeyLive("production", key) {
		t.Fatalf("rotation with no machine = %v", err)
	}
	// The operator checks the key and deletes it; the same request settles.
	storage.DeleteKey("production", key)
	if cred, err := s.managedFleetCredentials(ctx, "production", "abc"); err != nil || cred.ID == key {
		t.Fatalf("rotation after the operator = %q %v", cred.ID, err)
	}
	if got := credentialReason(t, s); got != [2]string{} {
		t.Fatalf("state after recovery = %v", got)
	}
}

func managedGapMachines(t *testing.T, s *Server) []compute.Instance {
	t.Helper()
	got, err := s.cfg.ManagedCompute.ListDeployment(context.Background(), "eu-west-1", s.cfg.ManagedDeployment)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// managedGapRow puts one managed box and its operation on account sqid.
func managedGapRow(t *testing.T, st *Store, sqid, fleet, boxState, opState string) {
	t.Helper()
	at := managedStamp(time.Now())
	if _, err := st.db.Exec(`INSERT INTO managed_ops (id,request_id,account,fleet,kind,state,requested,region,size,created_by,error,preparation_started_at,created_at,updated_at)
 VALUES (?,?,?,?,'create',?,1,'eu-west-1','small','m','',?,?,?)`, "op-"+fleet, "req-"+fleet, sqid, fleet, opState, at, at, at); err != nil {
		t.Fatal(err)
	}
	if boxState == "" {
		return
	}
	if _, err := st.db.Exec(`INSERT INTO managed_boxes (fleet,label,op_id,account,state,client_token,cloud_id,launch) VALUES (?,'box-1',?,?,?,?,'i-1','{}')`,
		fleet, "op-"+fleet, sqid, boxState, "tok-"+fleet); err != nil {
		t.Fatal(err)
	}
}

func TestAccountWithManagedBoxesIsNotDeleted(t *testing.T) {
	fx, c, csrf, sqid := deletableFixture(t)
	ctx := context.Background()
	acct, err := fx.st.AccountBySqid(sqid)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	del := func() string {
		t.Helper()
		status, _, body := postGated(t, fx, c, fx.ts.URL+"/a/"+sqid+"/delete", url.Values{"csrf": {csrf}, "confirm": {"Testco"}})
		if status != http.StatusSeeOther {
			t.Fatalf("delete = %d:\n%s", status, body)
		}
		_, _, page := get(t, c, fx.ts.URL+"/a/"+sqid+"/settings")
		return page
	}
	managedGapRow(t, fx.st, sqid, "running", "ready", "done")
	managedGapRow(t, fx.st, sqid, "starting", "", "open")
	managedGapRow(t, fx.st, sqid, "gone", "terminated", "done")
	managedGapRow(t, fx.st, "someoneelse", "theirs", "ready", "done")

	if got, err := fx.st.ManagedFleetObligations(ctx, acct.ID); err != nil || !reflect.DeepEqual(got, []string{"running", "starting"}) {
		t.Fatalf("obligations = %v %v", got, err)
	}
	if page := del(); !strings.Contains(page, "managed fleets have boxes: running, starting.") {
		t.Fatalf("the refusal does not name the fleets:\n%s", page)
	}
	if a, _ := fx.st.AccountBySqid(sqid); a == nil {
		t.Fatal("the account was deleted with managed boxes running")
	}
	if m := readManifest(t, fx.rel, sqid); m.Deleted() {
		t.Fatal("a refused deletion retired the account in the bucket")
	}
	// The store refuses on its own, whatever its caller checked.
	if err := fx.st.DeleteAccount(acct.ID, time.Now()); !errors.Is(err, errAccountHoldsManagedFleets) {
		t.Fatalf("DeleteAccount = %v", err)
	}
	if got := deletionAdvice(fx.st.DeleteAccount(acct.ID, time.Now())); got != accountFleetsCopy.Count {
		t.Fatalf("advice = %q", got)
	}

	for _, q := range []string{`UPDATE managed_boxes SET state='terminated' WHERE account=?`, `UPDATE managed_ops SET state='failed' WHERE account=? AND state='open'`} {
		if _, err := fx.st.db.Exec(q, sqid); err != nil {
			t.Fatal(err)
		}
	}
	del()
	if a, _ := fx.st.AccountBySqid(sqid); a != nil {
		t.Fatal("the account was not deleted once its boxes were terminated")
	}
	var kept int
	if err := fx.st.db.QueryRow(`SELECT count(*) FROM managed_boxes WHERE account=?`, sqid).Scan(&kept); err != nil || kept != 2 {
		t.Fatalf("box records kept = %d %v, want 2", kept, err)
	}
}

// markAccountDeleted marks the account's row, as materialization does when
// it finds the tombstone, whatever the account still holds.
func markAccountDeleted(t *testing.T, s *Server, sqid string) {
	t.Helper()
	if _, err := s.store.db.Exec(`UPDATE accounts SET deleted_at=2 WHERE sqid=?`, sqid); err != nil {
		t.Fatal(err)
	}
}

// tombstoneOnly retires the account in the bucket and leaves its row live:
// a deletion whose SQL failed, or a database restored from before it.
func tombstoneOnly(t *testing.T, s *Server, sqid string) {
	t.Helper()
	at := time.Now().UTC()
	raw, err := json.Marshal(accountManifest{ID: 42, Sqid: sqid, Name: "shop", CreatedAt: at, DeletedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.cfg.Releases.Put(context.Background(), AccountManifestKey(sqid), raw, ""); err != nil {
		t.Fatal(err)
	}
}

func TestManagedNothingStartsForADeletedAccount(t *testing.T) {
	ctx := context.Background()
	for name, retire := range map[string]func(*testing.T, *Server, string){"row": markAccountDeleted, "tombstone": tombstoneOnly} {
		t.Run(name, func(t *testing.T) {
			s, p, now := managedE2E(t, 1)
			spy := &managedStorageSpy{Fake: s.cfg.ManagedStorage.(*fleetstore.Fake)}
			s.cfg.ManagedStorage = spy
			retire(t, s, "abc")
			if ok, err := s.managedLaunchAllowed(ctx, "abc"); ok || err != nil {
				t.Fatalf("launch allowed = %v %v", ok, err)
			}
			e2ePass(t, s, now)
			b := e2eBoxes(t, s)[0]
			if b.State != "terminated" || p.Calls()["Launch"] != 0 || spy.ensures != 0 || spy.rotations != 0 {
				t.Fatalf("state %s, %d launches, %d buckets, %d keys", b.State, p.Calls()["Launch"], spy.ensures, spy.rotations)
			}
			var state, reason string
			if err := s.store.db.QueryRow(`SELECT state,error FROM managed_ops WHERE id=?`, b.OpID).Scan(&state, &reason); err != nil || state != "failed" || reason != "account_deleted" {
				t.Fatalf("operation %s %q %v", state, reason, err)
			}
			req := managedReq("second", "abc")
			req.RequestID = strings.Repeat("b", 32)
			if _, _, _, err := s.reserveManagedFleet(ctx, req); err == nil || err.Error() != msgManagedAccountDeleted {
				t.Fatalf("reservation = %v", err)
			}
		})
	}
	for _, body := range []string{"{", "null", "{}", `{"id":7,"sqid":"other","name":"x"}`} {
		t.Run("an unusable manifest starts nothing: "+body, func(t *testing.T) {
			s, p, now := managedE2E(t, 1)
			if _, err := s.cfg.Releases.Put(ctx, AccountManifestKey("abc"), []byte(body), ""); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.managedLaunchAllowed(ctx, "abc"); ok || err == nil {
				t.Fatalf("launch allowed = %v %v", ok, err)
			}
			_ = s.RunManagedFleetsPass(ctx, now)
			if b := e2eBoxes(t, s)[0]; b.State != "reserved" || p.Calls()["Launch"] != 0 {
				t.Fatalf("state %s, %d launches", b.State, p.Calls()["Launch"])
			}
		})
	}
	// The check stops new machines only: one that exists is still removed.
	t.Run("a running box is still removed", func(t *testing.T) {
		s, p, now := managedE2E(t, 1)
		e2ePass(t, s, now)
		if b := e2eBoxes(t, s)[0]; b.CloudID == "" {
			t.Fatalf("box did not launch: %+v", b)
		}
		tombstoneOnly(t, s, "abc")
		// It never enrols, so its readiness deadline fails and removes it.
		for i := range 6 {
			_ = s.RunManagedFleetsPass(ctx, now.Add(time.Duration(i+1)*time.Hour))
		}
		b := e2eBoxes(t, s)[0]
		if b.State != "terminated" || p.Calls()["Launch"] != 1 {
			t.Fatalf("state %s (%s), %d launches", b.State, b.LastError, p.Calls()["Launch"])
		}
		for _, m := range managedGapMachines(t, s) {
			if m.State != compute.StateTerminated {
				t.Fatalf("machine %s is %s", m.CloudID, m.State)
			}
		}
	})
}

// The bucket's tombstone is written, then the SQL deletion fails.
func TestManagedAccountRetiredAfterAHalfDeletion(t *testing.T) {
	fx, c, csrf, sqid := deletableFixture(t)
	ctx := context.Background()
	if retired, err := fx.srv.managedAccountRetired(ctx, sqid); err != nil || retired {
		t.Fatalf("a live account = %v %v", retired, err)
	}
	if _, err := fx.st.db.Exec(`CREATE TRIGGER refuse_account_delete BEFORE UPDATE OF deleted_at ON accounts BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
		t.Fatal(err)
	}
	postGated(t, fx, c, fx.ts.URL+"/a/"+sqid+"/delete", url.Values{"csrf": {csrf}, "confirm": {"Testco"}})
	if a, _ := fx.st.AccountBySqid(sqid); a == nil || !readManifest(t, fx.rel, sqid).Deleted() {
		t.Fatal("the deletion did not stop between the bucket and SQL")
	}
	if retired, err := fx.srv.managedAccountRetired(ctx, sqid); err != nil || !retired {
		t.Fatalf("half-deleted account = %v %v", retired, err)
	}
}

func TestManagedOrphanSweepReportsADeletedAccount(t *testing.T) {
	g := newSweepRig(t, 2, false)
	markAccountDeleted(t, g.s, g.boxes()[0].Account)
	rep, logs := g.sweep(g.now)
	if len(rep.Findings) != 1 || rep.Findings[0].Kind != managedSweepAccountDeleted || rep.Findings[0].Fleet != "shop" {
		t.Fatalf("findings %+v", rep.Findings)
	}
	if !strings.Contains(logs, "ERROR managed orphan sweep: fleet shop has boxes not terminated and its account") {
		t.Fatalf("log:\n%s", logs)
	}
	for _, b := range g.boxes() {
		g.terminateRow(b.Label)
		g.kill(b.Label)
	}
	if rep, _ := g.sweep(g.now.Add(time.Hour)); len(rep.Findings) != 0 {
		t.Fatalf("after removal %+v", rep.Findings)
	}
}

// A reservation waits for the account's deletion, which holds the lifecycle
// lock from its check to its last write.
func TestManagedReservationTakesTheLifecycleLock(t *testing.T) {
	s, _, _ := managedE2E(t, 1)
	guard := time.After(30 * time.Second)
	unlock := s.lockPlatformLifecycle("abc")
	events := recordLocks(t)
	done := make(chan error, 1)
	req := managedReq("second", "abc")
	req.RequestID = strings.Repeat("b", 32)
	go func() {
		_, _, _, err := s.reserveManagedFleet(context.Background(), req)
		done <- err
	}()
	waitLock(t, events, guard, lockEv{"platform", "abc", lockWaiting}, "the reservation waiting on the lifecycle lock")
	select {
	case err := <-done:
		t.Fatalf("a reservation finished under the deletion's lock: %v", err)
	default:
	}
	markAccountDeleted(t, s, "abc")
	unlock()
	if err := waitOrGuard(t, done, guard, "the reservation"); err == nil || err.Error() != msgManagedAccountDeleted {
		t.Fatalf("reservation after the deletion = %v", err)
	}
}
