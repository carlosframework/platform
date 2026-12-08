package console

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// Reviews C and D, round 1, console side (#1743): one test per finding,
// over the worlds of apiprocesssize_test.go and processsize_resign_test.go.

// pzfBucketAhead puts shop's policy in the bucket alone at the next
// revision, with the same content: the bucket ahead of a restored console
// database. It returns the revision.
func pzfBucketAhead(t *testing.T, fx *consoleFixture) uint64 {
	t.Helper()
	p, _, _ := przBucket(t, fx)
	p.Revision, p.SignedAt = p.Revision+1, time.Now().UTC()
	putAtKey(t, fx.rel, fx.sqid, "shop", signPolicy(t, fx, p))
	return p.Revision
}

// TestUnlandedRevisionStaysOwed (Review C P1-2 = Review D P1-3): revision 1
// is published with sidekiq=12g; an egress PUT keeps the size, records
// revision 2 and fails to publish. The table, the recorded policy and the
// bucket's carry the same sizes, but the bucket still serves revision 1, so
// neither a GET nor a pass that cannot publish settles revision 2. The pass
// that publishes it does.
func TestUnlandedRevisionStaysOwed(t *testing.T) {
	fx, token, bucket := przPublished(t, "code-pzf-unlanded")
	_, _, etag := przBucket(t, fx)
	bucket.set(true, false)
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(etag))
	fsWant(t, "an egress PUT whose publish fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
	przWant(t, "after the failed PUT", pzRead(t, fx), psStateOwed, 2, time.Time{}, false)

	if v := pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateOwed) || v.Revision != 2 {
		t.Fatalf("GET publication = %+v; want owed at 2", v)
	}
	st := pzRead(t, fx)
	przWant(t, "after the GET", st, psStateOwed, 2, time.Time{}, false)
	if p, _, _ := przBucket(t, fx); p.Revision != 1 || !maps.Equal(st.published, przSidekiq) {
		t.Fatalf("the bucket: revision %d, sizes %v; want revision 1 with %v", p.Revision, st.published, przSidekiq)
	}

	przPass(fx)
	przWant(t, "after a pass that could not publish", pzRead(t, fx), psStateOwed, 2, time.Time{}, false)

	bucket.set(false, false)
	przPass(fx)
	przWant(t, "after the pass that published", pzRead(t, fx), psStatePublished, 2, time.Time{}, true)
	if p, _, _ := przBucket(t, fx); p.Revision != 2 {
		t.Fatalf("the bucket after the pass: revision %d; want 2", p.Revision)
	}
}

// TestRepairStateWriteFailureStopsThePass (Review C P1-1): a repair is
// durably recorded before it is published. With a bucket-only drop, a
// database that refuses the repair's state write (repair-pending), or the
// observation's own write (dropped), stops that app's pass before it signs:
// no policy put, a failed job, and the state as the database last kept it.
func TestRepairStateWriteFailureStopsThePass(t *testing.T) {
	for _, c := range []struct {
		name, code, when string
		left             psState
	}{
		{"the repair's state", "code-pzf-repair", "BEFORE UPDATE ON app_process_size_publication WHEN NEW.state = 'repair-pending'", psStateDropped},
		{"the observation's state", "code-pzf-observe", "BEFORE UPDATE ON app_process_size_publication", psStatePublished},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, _, bucket := przPublished(t, c.code)
			przBucketOnlyDrop(t, fx)
			drop := przTrigger(t, fx, "pzf_no_state", c.when)
			bucket.mu.Lock()
			puts := bucket.policyPuts
			bucket.mu.Unlock()
			ctx, run := jobCtx()
			fx.srv.resignAppPolicies(ctx)
			drop()
			bucket.mu.Lock()
			puts = bucket.policyPuts - puts
			bucket.mu.Unlock()
			if puts != 0 {
				t.Fatalf("the pass put the policy %d times after its state write failed; want none", puts)
			}
			if run.err == nil {
				t.Fatalf("the pass reported no failed job")
			}
			st := pzRead(t, fx)
			if st.pub.State != c.left || len(st.published) != 0 {
				t.Fatalf("after the pass: %+v; want %s and the bucket still without sizes", st, c.left)
			}
		})
	}
}

// TestWriteRestoringADroppedSizeRecordsTheRepair (Review D P2-1): an older
// console on the same database writes revision 2 without sidekiq, and an
// operator writes before any GET or pass sees it. The new revision puts
// sidekiq back; that is a repair, recorded as one: dropped, then
// repair-pending and repaired at the new revision with the detection time,
// and one PZ-28 row. The policy PUT audits it before it signs (ruling C16);
// the door, in its transaction. A clear of the dropped worker restores
// nothing and stays an ordinary clear.
func TestWriteRestoringADroppedSizeRecordsTheRepair(t *testing.T) {
	both := map[string]string{"sidekiq": "12g", "mail-jobs": "8g"}
	for _, c := range []struct {
		name, code string
		write      func(t *testing.T, fx *consoleFixture, token string)
		published  map[string]string
		repaired   bool
	}{
		{"the policy PUT", "code-pzf-restore-put", func(t *testing.T, fx *consoleFixture, token string) {
			_, _, etag := przBucket(t, fx)
			code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(etag))
			if code != http.StatusOK {
				t.Fatalf("the egress PUT = %d %s", code, out)
			}
		}, przSidekiq, true},
		{"the door", "code-pzf-restore-door", func(t *testing.T, fx *consoleFixture, token string) {
			pzDoorOK(t, fx, token, "mail-jobs", "8g")
		}, both, true},
		{"a clear of the dropped worker", "code-pzf-restore-clear", func(t *testing.T, fx *consoleFixture, token string) {
			pzDoorOK(t, fx, token, "sidekiq", "")
		}, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, token, _ := przPublished(t, c.code)
			przOlderWrite(t, fx, nil)
			t0 := przClock(fx, time.Now())
			c.write(t, fx, token)
			st := pzRead(t, fx)
			if !maps.Equal(st.published, c.published) || st.revision != 3 {
				t.Fatalf("after the write: %+v; want revision 3 publishing %v", st, c.published)
			}
			if !c.repaired {
				przWant(t, "an ordinary clear", st, psStatePublished, 3, time.Time{}, true)
				if a := przAudits(t, fx); len(a) != 0 {
					t.Fatalf("an ordinary clear wrote repair rows %q", a)
				}
				return
			}
			przWant(t, "the restoring write", st, psStateRepaired, 3, t0, true)
			if !slices.Equal(st.pub.Missing, []string{"sidekiq"}) {
				t.Fatalf("missing = %q; want sidekiq", st.pub.Missing)
			}
			if a := przAudits(t, fx); !slices.Equal(a, []string{przC28("sidekiq 12g", 3)}) {
				t.Fatalf("repair rows %q; want one PZ-28 at 3", a)
			}
		})
	}
}

// TestDoorRestoreAuditIsInItsTransaction (Review D P2-1): the door's PZ-28
// row commits with its revision or not at all.
func TestDoorRestoreAuditIsInItsTransaction(t *testing.T) {
	fx, token, _ := przPublished(t, "code-pzf-restore-tx")
	przOlderWrite(t, fx, nil)
	drop := func() {}
	fx.srv.processSizeHooks.doorBeforeRecord = func(string, string) {
		drop = przTrigger(t, fx, "pzf_no_revision", "BEFORE UPDATE OF revision ON app_policy_revisions")
	}
	code, out := pzDoor(t, fx, token, "mail-jobs", "8g")
	fx.srv.processSizeHooks.doorBeforeRecord = nil
	drop()
	fsWant(t, "a restoring set whose transaction fails", code, out, http.StatusServiceUnavailable, policyRecordFailedMsg)
	st := pzRead(t, fx)
	if a := przAudits(t, fx); len(a) != 0 || st.revision != 2 || st.pub.State != psStatePublished || len(st.audits) != 1 {
		t.Fatalf("the failed set left something behind: %+v, repair rows %q", st, a)
	}
}

// pzfPrivateShop arms the store plane (privateStorageFixture's three
// things, and fleet pi's secrets key) for shop, whose instances now declare
// private storage.
func pzfPrivateShop(t *testing.T, fx *consoleFixture, reg *registry.Registry) *objstore.MemProvisioner {
	t.Helper()
	fleetPub, fp := fskKey(t)
	if err := reg.SetFleetSecretsKey("pi", fleetPub, fp, "paul@keymail.dev", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	pub, _, _ := sealedFor(t, "irrelevant")
	fake := objstore.NewMemProvisioner("eu-west-1")
	fx.srv.cfg.SecretsPub = pub
	fx.srv.cfg.StoreProvisioner = fake
	fx.srv.cfg.StoreDeployment = objstore.Deployment{Backend: "mem", Region: "eu-west-1", BucketPrefix: "carlos-"}
	approveStoreAccount(t, fx, "operator@keymail.dev")
	m := rootfsShopManifest()
	m.PrivateStorage = true
	enableInstances(t, fx, "shop", m)
	return fake
}

// pzfNoStore fails unless no bucket was made and shop has no store record
// for env.
func pzfNoStore(t *testing.T, fx *consoleFixture, fake *objstore.MemProvisioner, env string) {
	t.Helper()
	if n := len(fake.Buckets); n != 0 {
		t.Fatalf("a refused create provisioned %d buckets", n)
	}
	if rec, _, err := objstore.GetIn(context.Background(), fx.rel, fx.sqid, "shop", env); err != nil || rec != nil {
		t.Fatalf("a refused create left a store record for %s: %+v, %v", env, rec, err)
	}
}

// TestRefusedSizedCreateProvisionsNothing (Review D P2-2): the deciding
// size and label checks run before the private store is provisioned, so a
// sized create refused on a one-box fleet leaves no paid store behind. A
// sized create that passes is labelled and provisioned as before.
func TestRefusedSizedCreateProvisionsNothing(t *testing.T) {
	fx, token, reg := pzCreateWorld(t, "code-pzf-paid", true, "pi-1")
	fake := pzfPrivateShop(t, fx, reg)
	pzBeat(t, fx, "pi", "pi-1", 8192, nil)
	code, out := createShop(t, fx, token, `{"host":"shop-c.example.com"}`)
	fsWant(t, "a sized private create on an 8 GiB box", code, out, http.StatusConflict, pzC19("sidekiq", "12g"))
	noShopRecord(t, fx, "shop-c.example.com")
	pzfNoStore(t, fx, fake, "shop-c")

	pzBeat(t, fx, "pi", "pi-1", 32768, nil)
	if rec := createShopAt(t, fx, token, "shop-c.example.com"); rec.FleetBox != "pi-1" || rec.Environment != "shop-c" {
		t.Fatalf("the sized private create stored %+v; want it labelled to pi-1 in shop-c", rec)
	}
	if len(fake.Buckets) != 1 {
		t.Fatalf("the accepted create made %d buckets; want 1", len(fake.Buckets))
	}
}

// TestLateSizedCreateRefusalRetries (Review D P2-2): the writer's own check
// under the app lock (ruling C14) still runs. A size set after the early
// check, on a fleet that cannot be labelled now (a sidecar on it), is C39
// from the writer, answered with the ordinary create's Retry-After.
func TestLateSizedCreateRefusalRetries(t *testing.T) {
	fx, token, _ := pzCreateWorld(t, "code-pzf-late", false, "pi-1")
	hook := func(stage, host string) {
		if stage != instanceCreateAfterSizeCheck {
			return
		}
		pzSet(t, fx, "sidekiq", "12g")
		if err := provision.CreateSidecarRecord(context.Background(), fx.rel, provision.SidecarRecord{Schema: 1, Name: "bot",
			Host: provision.SidecarHost("bot", "shop", fx.sqid), App: "shop", Account: fx.sqid, Region: "fleet/pi", Channel: "edge", CreatedAt: time.Now().UTC()}); err != nil {
			t.Error(err)
		}
	}
	instanceCreateHook.Store(&hook)
	t.Cleanup(func() { instanceCreateHook.Store(nil) })
	code, hdr, out := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "shop"), token, `{"host":"shop-c.example.com"}`)
	fsWant(t, "a create the writer refuses late", code, out, http.StatusServiceUnavailable, msgFleetCreateUnavailable("pi"))
	if got := hdr.Get("Retry-After"); got != fleetCreateRetryAfter {
		t.Fatalf("Retry-After = %q; want %q", got, fleetCreateRetryAfter)
	}
	noShopRecord(t, fx, "shop-c.example.com")
}

// TestOverCommitCountsAnAwakeCopyOnTop (Review D P2-3, as Paul ruled W1
// on 2026-12-08): the box's committed figure may already hold an awake
// copy's web and capped workers, but no sample of its report says how
// much of that figure is the copy's at the moment it was summed, so the
// overlap is counted on top, awake or asleep: an upper bound, which may
// warn early but never misses a crossing. One 32 GiB box (budget 28672
// MiB). The asleep figure is the brief's (TestOverCommitFigures).
func TestOverCommitCountsAnAwakeCopyOnTop(t *testing.T) {
	const host = "shop-a.example.com"
	recs := []provision.Record{{Host: host, App: "shop", Region: registry.PlacementTarget("pi"), FleetBox: "box-a", CreatedAt: time.Unix(1, 0)}}
	box := func(committed int64, awake bool, cell string) []sizeBox {
		b := status.Box{Label: "box-a", Metrics: &status.BoxMetrics{SizeCommittedMiB: &committed,
			Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{host: {Account: "bab", App: "shop", Awake: awake}}},
			Layout:  &status.LayoutReport{Mode: "nested", Rows: map[string]status.RowLayout{host: {Layout: "nested", Size: cell}}}}}
		return []sizeBox{{Box: "box-a", TotalMiB: 32768, fleet: "pi", report: &b}}
	}
	pz17 := func(figure int) []string {
		return []string{fmt.Sprintf("warning: during a deploy, web twice and the process sizes on box-a may add up to %d MiB, more than the 28672 MiB it can give. a process there may run out of memory", figure)}
	}
	next := apppolicy.Policy{DefaultSize: "4g", ProcessSizes: map[string]string{"sidekiq": "12g", "mail-jobs": "8g"}}
	for _, tc := range []struct {
		name      string
		committed int64
		awake     bool
		cell      string
		want      []string
	}{
		// 4096 + 2*4096 + 12288 + 8192.
		{"awake, its first workers", 4096, true, "4g", pz17(32768)},
		{"asleep, the box holds as much else", 4096, false, "-", pz17(32768)},
		// 16384 + 28672.
		{"awake, a worker already capped", 16384, true, "4g sidekiq:12g", pz17(45056)},
		// 12288 + 28672.
		{"awake beside others", 12288, true, "4g", pz17(40960)},
		// Nothing committed: the overlap alone, at the budget.
		{"an empty box", 0, true, "-", nil},
	} {
		got := fleetSizeWarnings(box(tc.committed, tc.awake, tc.cell), recs, next)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: warnings %q; want %q", tc.name, got, tc.want)
		}
	}
}

// pzfTableAway makes every read of table fail until the returned function
// puts it back: a console database that cannot answer one read.
func pzfTableAway(t *testing.T, fx *consoleFixture, table string) func() {
	t.Helper()
	if _, err := fx.st.db.Exec(`ALTER TABLE ` + table + ` RENAME TO pzf_away`); err != nil {
		t.Fatal(err)
	}
	back := func() {
		if _, err := fx.st.db.Exec(`ALTER TABLE pzf_away RENAME TO ` + table); err != nil {
			t.Fatal(err)
		}
	}
	return back
}

// TestPlainPutSurvivesAPublicationStateReadFailure (Review D P2-4): an app
// with no process size anywhere is written as before when the publication
// state cannot be read. A tracked app still fails closed.
func TestPlainPutSurvivesAPublicationStateReadFailure(t *testing.T) {
	fx, token, _ := przPublished(t, "code-pzf-plain-put")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	back := pzfTableAway(t, fx, "app_process_size_publication")
	code, _, out := policyReq(t, fx, http.MethodPut, "blog", token, `{"default_size":"standard"}`, policyCreate)
	if code != http.StatusOK {
		t.Fatalf("blog's PUT with the state unreadable = %d %s; want 200", code, out)
	}
	_, _, etag := przBucket(t, fx)
	code, _, out = policyReq(t, fx, http.MethodPut, "shop", token, `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(etag))
	back()
	fsWant(t, "shop's PUT with the state unreadable", code, out, http.StatusServiceUnavailable, policyRecordFailedMsg)
	if st := pzRead(t, fx); st.revision != 1 || !maps.Equal(st.published, przSidekiq) {
		t.Fatalf("the refused PUT wrote: %+v", st)
	}
}

// TestStaticCreateSurvivesASizeTableReadFailure (Review D P2-4): a static
// record has no process, so its create never reads the size table and is
// made as before when that read would fail. A process-capable create still
// fails closed.
func TestStaticCreateSurvivesASizeTableReadFailure(t *testing.T) {
	fx, _, _ := pzCreateWorld(t, "code-pzf-static", true, "pi-1")
	back := pzfTableAway(t, fx, "app_process_sizes")
	defer back()
	rec := pzNewRecord(fx, "shop-s.example.com")
	rec.Kind, rec.Runtime = "static", ""
	if _, err := fx.srv.createRecordMarked(context.Background(), rec); err != nil {
		t.Fatalf("a static create with the size table unreadable: %v", err)
	}
	_, err := fx.srv.createRecordMarked(context.Background(), pzNewRecord(fx, "shop-c.example.com"))
	wantFleetRefusal(t, "a rootfs create with the size table unreadable", pzCreateRefusal(t, "shop-c.example.com", err),
		http.StatusServiceUnavailable, policyReadFailedMsg)
	noShopRecord(t, fx, "shop-c.example.com")
}
