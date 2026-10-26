package console

// Round 4 review fixes (Astra, d8f11e4f).

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
	"github.com/carlosframework/platform/internal/status"
)

const residentHost = "always.shop.example.com"

// Round 5 (by ruling): a remote instance that never sleeps is outside the
// rollout report (rollout.Managed), so no report names its tenant. Its row
// shows the record's facts and "Can't tell right now"; nothing of the
// box's report joins: not the version, not a reading.
func TestRemoteResidentInstanceIsUnknown(t *testing.T) {
	tb := newTwoBoxes(t)
	no := false
	if err := provision.CreateRecord(context.Background(), tb.fx.rel, provision.Record{Schema: 1, Host: residentHost, Slug: "always",
		App: "shop", Account: tb.sqid, Pool: "shop", Region: "uk", Channel: "stable", Hibernate: &no, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	tb.reconcile(t, "v3")
	rt, err := tb.regB.Get(residentHost)
	if err != nil || rt == nil {
		t.Fatalf("fixture: B did not mint the resident instance: %v", err)
	}
	if rollout.Managed(*rt) {
		t.Fatalf("fixture: the resident route is rollout-managed: %+v", rt)
	}
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + residentHost: {CPUFrac: p(0.27), MemBytes: pi64(3 << 20)},
	})
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	row := instanceRow(t, tb.page(t, "/apps/shop/instances"), residentHost)
	if strings.Contains(row, "v3") || !strings.Contains(row, "Can&#39;t tell right now") || !strings.Contains(row, "stable") || strings.Contains(row, "27%") {
		t.Fatalf("Running row for a resident remote instance = %s", row)
	}
	if ov := tb.page(t, "/apps/shop"); strings.Contains(ov, "27%") || strings.Contains(ov, "4.0 KB") {
		t.Fatalf("overview joined an unidentified report:\n%s", ov)
	}
	if code, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); code != http.StatusOK ||
		!strings.Contains(out, `"health":"Can't tell right now"`) {
		t.Fatalf("instances list = %d %s", code, out)
	}
}

// P1 #1: a console deletion invalidates the ownership the pages hold. With
// the record view armed and its snapshot still holding the record, the
// deleted instance's row is gone from the next page view.
func TestRemoteDeletionInvalidatesHeldOwnership(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	v := provision.NewRecordView(tb.fx.rel, release.NewChangeWatch(tb.fx.rel))
	if err := v.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	tb.fx.srv.SetRecordView(v)
	if run := tb.page(t, "/apps/shop/instances"); !strings.Contains(run, remoteHost) {
		t.Fatalf("fixture: the remote row is missing:\n%s", run)
	}
	if status, _, out := rawReq(t, http.MethodDelete, instancesURL(tb.fx, tb.sqid, "shop")+"/"+remoteHost, tb.token, ""); status != http.StatusOK {
		t.Fatalf("delete = %d %s", status, out)
	}
	// The snapshot is not refreshed: it still holds the record.
	if run := tb.page(t, "/apps/shop/instances"); strings.Contains(run, remoteHost) {
		t.Fatalf("a deleted record still vouches for its host through the held snapshot:\n%s", run)
	}
}

// createOnListMod creates a follower record the first time ListMod runs:
// a record that appears between the follower read and the modification-time
// listing.
type createOnListMod struct {
	*deletableStore
	once   *sync.Once
	create func()
}

func (s createOnListMod) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	s.once.Do(s.create)
	return s.deletableStore.ListMod(ctx, prefix)
}

func followerRecord(t *testing.T, tb *twoBoxes, host string) func() {
	return func() {
		if err := provision.CreateRecord(context.Background(), tb.fx.rel, provision.Record{Schema: 1, Host: host,
			Slug: strings.SplitN(host, ".", 2)[0], App: "shop", Account: tb.sqid, Pool: "shop", Region: "uk",
			Channel: "canary/rc", CreatedAt: time.Now()}); err != nil {
			t.Error(err)
		}
	}
}

// P2 #2: a follower created between the record read and the
// modification-time listing is seen by the second listing, and refuses.
func TestRetireRefusesRecordCreatedBetweenListings(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "stable")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	ageRecords(t, tb)
	tb.fx.srv.boxReports.expire()
	ds := tb.fx.rel.(*deletableStore)
	tb.fx.srv.cfg.Releases = createOnListMod{ds, &sync.Once{}, followerRecord(t, tb, "late.shop.example.com")}
	if _, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); !errorsIsUnsettled(err) {
		t.Fatalf("a follower created between the listings = %v, want unsettled", err)
	}
}

// P2 #2: a follower created after the check passed, before the pointer is
// deleted, refuses the retire, and the pointer survives.
func TestRetireRefusesRecordCreatedBeforeDelete(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "stable")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	ageRecords(t, tb)
	tb.fx.srv.boxReports.expire()
	tb.fx.srv.retireBeforeDeleteHook = followerRecord(t, tb, "late.shop.example.com")
	if page := retireRC(t, tb); !strings.Contains(page, notSettled) || !rcPointer(t, tb) {
		t.Fatalf("retire with a follower created before the delete:\n%s", page)
	}
	// With nothing happening in between, the same retire goes through.
	tb.fx.srv.retireBeforeDeleteHook = nil
	if err := tb.fx.rel.Delete(context.Background(), provision.RecordKey(tb.sqid, "shop", "late.shop.example.com")); err != nil {
		t.Fatal(err)
	}
	ageRecords(t, tb)
	if page := retireRC(t, tb); !strings.Contains(page, "Retired canary rc") {
		t.Fatalf("retire with no change during the check:\n%s", page)
	}
}

// A box report generated before this account's record existed is about an
// earlier owner of the hostname, whoever it names: nothing of it joins.
func TestRemoteReportOlderThanRecordIgnored(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v8")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now().Add(-2*time.Minute), nil, 9216)
	row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost)
	if strings.Contains(row, "v8") {
		t.Fatalf("a report older than the record was joined: %s", row)
	}
	if ov := tb.page(t, "/apps/shop"); strings.Contains(ov, "9.0 KB") {
		t.Fatalf("overview joined a report older than the record:\n%s", ov)
	}
}

// P1 #1, `carlos instances list`: the only sample is a successor's, newer
// than the report that vouched for this account; it does not make the
// record Running.
func TestRemoteInstancesListIgnoresSuccessorSample(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	time.Sleep(1100 * time.Millisecond)
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	time.Sleep(1100 * time.Millisecond)
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	if code, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); code != http.StatusOK || strings.Contains(out, `"health":"Running"`) {
		t.Fatalf("instances list = %d %s: a successor's sample made it Running", code, out)
	}
}

// The retire inventory includes the box reports' hosts of the app: a box
// whose rollout report names this app for a host no record names holds the
// retire.
func TestRetireRefusesUnrecordedHostOfApp(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	if err := tb.regB.Upsert(registry.Route{Host: "hand.shop.example.com", Kind: "instance", App: "shop", Account: tb.sqid,
		Channel: "canary/rc", Version: "v4", Provisioned: true, Hibernate: true, Status: "ready",
		Socket: "/run/carlos/hand.sock"}); err != nil {
		t.Fatal(err)
	}
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	rt, _ := tb.regB.Get("hand.shop.example.com")
	if !rollout.Managed(*rt) {
		t.Fatalf("fixture: the hand route is not rollout-managed: %+v", rt)
	}
	tb.fx.srv.boxReports.expire()
	if _, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); !errorsIsUnsettled(err) {
		t.Fatalf("a box naming this app for a host no record names = %v, want unsettled", err)
	}
}

// Codex census review of 55706243: an invalidation during a load is not
// overwritten by that load's (older) result.
func TestBoxReportInvalidationDuringLoad(t *testing.T) {
	release1 := make(chan struct{})
	started := make(chan struct{}, 1)
	rs := &reportStore{Store: release.NewDirStore(t.TempDir())}
	first := true
	rs.onList = func() error {
		if first {
			first = false
			started <- struct{}{}
			<-release1
		}
		return nil
	}
	s, _ := cacheServer(t, rs)
	done := make(chan struct{})
	go func() { s.pageBoxReports(context.Background()); close(done) }()
	<-started
	s.boxReports.invalidate()
	close(release1)
	<-done
	s.pageBoxReports(context.Background())
	if n := rs.listCount(); n != 2 {
		t.Fatalf("box report listings = %d, want 2: the load that began before the invalidation was held", n)
	}
}

// Codex census review of cadd9fe9: a promotion of the canary between the
// check's pointer read and the delete makes the delete conflict; the retire
// is refused and the newer pointer stands.
func TestRetireRefusesPointerChangedDuringCheck(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "stable")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	ageRecords(t, tb)
	tb.fx.srv.boxReports.expire()
	tb.fx.srv.retireBeforeDeleteHook = func() { shipAndPromote(t, tb.fx, tb.sqid, "shop", "v5", "canary/rc") }
	if page := retireRC(t, tb); !strings.Contains(page, notSettled) {
		t.Fatalf("retire with the pointer promoted during the check:\n%s", page)
	}
	p, err := release.Channel(context.Background(), tb.fx.rel, tb.fx.pub, tb.sqid, "shop", "canary/rc")
	if err != nil || p == nil || p.Version != "v5" {
		t.Fatalf("the newer pointer did not stand: %+v %v", p, err)
	}
}

// Codex census review of 56e72aa5: the canary's pointer removed by someone
// else during the check is not "restored" from this request's older bytes.
func TestRetireDoesNotResurrectRemovedPointer(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "stable")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	ageRecords(t, tb)
	tb.fx.srv.boxReports.expire()
	tb.fx.srv.retireBeforeDeleteHook = func() {
		if err := tb.fx.rel.Delete(context.Background(), release.ChannelKey(tb.sqid, "shop", "canary/rc")); err != nil {
			t.Error(err)
		}
		tb.fx.forgetFrame("shop")
	}
	if page := retireRC(t, tb); !strings.Contains(page, notSettled) {
		t.Fatalf("retire with the pointer removed during the check:\n%s", page)
	}
	if rcPointer(t, tb) {
		t.Fatal("a pointer removed by someone else was resurrected")
	}
}
