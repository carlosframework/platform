package console

// Round 3 review fixes (Astra, 18b5884b).

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// P1: a box report with no tenant identity for the host (no rollout entry)
// contributes nothing to this account's row: no version, size, domains,
// certificate date or readings. The host's state is unknown.
func TestRemoteUnidentifiedReportContributesNothing(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	certAt := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC).Unix()
	if err := tb.regB.SetDNSStatus(remoteHost, "pointing", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err := tb.regB.SetCertExpiresAt(remoteHost, certAt); err != nil {
		t.Fatal(err)
	}
	if err := tb.regB.UpsertAlias(registry.RouteAlias{Alias: "www.shop-store.example", Host: remoteHost,
		Account: tb.sqid, App: "shop", DNSStatus: "pointing", CertExpiresAt: certAt}); err != nil {
		t.Fatal(err)
	}
	routes, err := tb.regB.List()
	if err != nil {
		t.Fatal(err)
	}
	aliases, err := tb.regB.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	b := status.CollectBox(routes, status.Probes{MachineID: "box-b", Region: "uk", Aliases: aliases,
		DBBytes: func(string) *int64 { n := int64(9216); return &n }}, time.Now()) // no rollout report
	if err := status.WriteBox(context.Background(), tb.fx.rel, b); err != nil {
		t.Fatal(err)
	}
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost)
	if strings.Contains(row, "v3") || strings.Contains(row, "66%") || !strings.Contains(row, "Can&#39;t tell right now") {
		t.Fatalf("Running row joined an unidentified report: %s", row)
	}
	for path, bad := range map[string][]string{
		"/apps/shop":                         {"9.0 KB", "66%", "DNS &amp; certs OK"},
		"/apps/shop/instances/" + remoteHost: {"www.shop-store.example", "renews 2027-01-15", "66%"},
		"/apps/shop/settings/domains":        {"renews 2027-01-15"},
	} {
		body := tb.page(t, path)
		for _, b := range bad {
			if strings.Contains(body, b) {
				t.Fatalf("%s shows %q from a report with no tenant identity:\n%s", path, b, body)
			}
		}
	}
}

// Round 2's held-down fix, completed: a metrics sample from before the
// failure must not count the instance as reporting.
func TestRemoteHeldDownWithSampleIsNotAllGood(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	heldReport(t, tb, func(hr *status.HostRollout) {
		hr.Attempt, hr.AttemptBuild, hr.HeldBy, hr.Reason = status.AttemptDown, "v4", "v4", status.ReasonExit
	})
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.27), MemBytes: pi64(3 << 20)},
	})
	if ov := tb.page(t, "/apps/shop"); strings.Contains(ov, "shop is running") || !strings.Contains(ov, "shop isn&#39;t responding") || !strings.Contains(ov, stateCopy["lead.failed"]) {
		t.Fatalf("overview for a held-down instance with a reading:\n%s", ov)
	}
}

// ageRecords backdates every instance and sidecar record of the app past
// the settle window, as if nothing had changed for a while.
func ageRecords(t *testing.T, tb *twoBoxes) {
	t.Helper()
	root := tb.fx.rel.(*deletableStore).root
	old := time.Now().Add(-channelSettle - time.Minute)
	for _, prefix := range []string{provision.RecordsPrefix(tb.sqid, "shop"), provision.SidecarsPrefix(tb.sqid, "shop")} {
		keys, err := tb.fx.rel.List(context.Background(), prefix)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range keys {
			if err := os.Chtimes(filepath.Join(root, k), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// retireRC posts the confirmed retire of canary/rc and returns the page it
// lands on.
func retireRC(t *testing.T, tb *twoBoxes) string {
	t.Helper()
	status, loc, body := postForm(t, tb.browser, tb.fx.ts.URL+"/a/"+tb.sqid+"/apps/shop/canary/retire",
		url.Values{"csrf": {sessionToken(t, tb.fx, tb.browser)}, "name": {"rc"}, "confirmed": {"1"}})
	if status != http.StatusSeeOther {
		t.Fatalf("retire = %d %s", status, body)
	}
	_, _, page := get(t, tb.browser, tb.fx.ts.URL+loc)
	return page
}

func rcPointer(t *testing.T, tb *twoBoxes) bool {
	t.Helper()
	_, _, err := tb.fx.rel.Get(context.Background(), release.ChannelKey(tb.sqid, "shop", "canary/rc"))
	return err == nil
}

const notSettled = "Could not verify no hosts follow this channel — try again."

// P2 #2-#4 (one rule): a remote follower is moved off canary/rc and its box
// has not reconciled (B paused). No record names rc, but a record changed
// within the window, so the retire is refused, whatever B's report says.
// Once the app has been still for the window it goes through.
func TestRetireWaitsAfterChannelChange(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v5", "canary/next")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "canary/rc")
	tb.reconcile(t, "v4")
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "shop")+"/"+remoteHost+"/channel", tb.token,
		`{"channel":"canary/next"}`); status != http.StatusOK {
		t.Fatalf("channel move = %d %s", status, out)
	}
	// B reports the host on canary/next's build even though it has not
	// reconciled: a build is no proof of a channel any more.
	if err := tb.regB.SetVersions(remoteHost, "v5", "v4"); err != nil {
		t.Fatal(err)
	}
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	tb.fx.srv.boxReports.expire()
	if page := retireRC(t, tb); !strings.Contains(page, notSettled) || !rcPointer(t, tb) {
		t.Fatalf("retire right after a channel change was not refused:\n%s", page)
	}
	ageRecords(t, tb)
	if page := retireRC(t, tb); !strings.Contains(page, "Retired canary rc") {
		t.Fatalf("retire once the app was still for the window:\n%s", page)
	}
}

// P2 #3: a recently changed record of a host on the console's own box
// counts too; a local route does not short-circuit a remote copy.
func TestRetireWaitsAfterLocalHostChange(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v5", "canary/next")
	tb.create(t, tb.token, tb.sqid, "shop", localHost, "ie", "canary/rc")
	tb.reconcile(t, "v4")
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "shop")+"/"+localHost+"/channel", tb.token,
		`{"channel":"canary/next"}`); status != http.StatusOK {
		t.Fatalf("channel move = %d %s", status, out)
	}
	tb.reconcile(t, "") // the console's box converges; another copy may not have
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	tb.fx.srv.boxReports.expire()
	if page := retireRC(t, tb); !strings.Contains(page, notSettled) || !rcPointer(t, tb) {
		t.Fatalf("retire right after a local host's channel change was not refused:\n%s", page)
	}
}

// P2 #5: the only remote follower's record is deleted, and its box has not
// reconciled the deletion. Through the delete door, the audit log dates the
// deletion; behind the console's back (a direct bucket delete), the box's
// report still serving a host no record names holds the retire, until the
// box drops the route.
func TestRetireWaitsAfterDeletion(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "canary/rc")
	tb.reconcile(t, "v4")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	if status, _, out := rawReq(t, http.MethodDelete, instancesURL(tb.fx, tb.sqid, "shop")+"/"+remoteHost, tb.token, ""); status != http.StatusOK {
		t.Fatalf("delete = %d %s", status, out)
	}
	// The audit row is best-effort: as if its write had failed.
	if _, err := tb.fx.st.db.Exec(`DELETE FROM audit`); err != nil {
		t.Fatal(err)
	}
	tb.fx.srv.boxReports.expire()
	hosts, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc")
	if !errorsIsUnsettled(err) || len(hosts) != 0 {
		t.Fatalf("after a delete through the door = %v %v, want unsettled", hosts, err)
	}
	if !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("unsettled for the wrong reason: %v", err)
	}
}

func TestRetireWaitsForRouteOfDeletedRecord(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "canary/rc")
	tb.reconcile(t, "v4")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	// Deleted behind the console's back: no audit row.
	if err := tb.fx.rel.Delete(context.Background(), provision.RecordKey(tb.sqid, "shop", remoteHost)); err != nil {
		t.Fatal(err)
	}
	tb.fx.srv.boxReports.expire()
	if page := retireRC(t, tb); !strings.Contains(page, notSettled) || !rcPointer(t, tb) {
		t.Fatalf("retire while box B still serves the deleted record's host:\n%s", page)
	}
	tb.reconcile(t, "") // B drops the route
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	tb.fx.srv.boxReports.expire()
	if page := retireRC(t, tb); !strings.Contains(page, "Retired canary rc") {
		t.Fatalf("retire once B dropped the route:\n%s", page)
	}
}

// P2 #2: a box report that cannot be read refuses the retire.
func TestRetireRefusedOnIncompleteReports(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "stable")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	ageRecords(t, tb)
	if _, err := tb.fx.rel.Put(context.Background(), "status/boxes/broken.json", []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	tb.fx.srv.boxReports.expire()
	if page := retireRC(t, tb); !strings.Contains(page, notSettled) || !rcPointer(t, tb) {
		t.Fatalf("retire with an unreadable box report:\n%s", page)
	}
	if err := tb.fx.rel.Delete(context.Background(), "status/boxes/broken.json"); err != nil {
		t.Fatal(err)
	}
	tb.fx.srv.boxReports.expire()
	if page := retireRC(t, tb); !strings.Contains(page, "Retired canary rc") {
		t.Fatalf("retire with every report read and a still app:\n%s", page)
	}
}

// A record missing from the modification-time listing (deleted since it
// was read) is not settled.
func TestRetireRefusedOnRecordWithoutModTime(t *testing.T) {
	tb := newTwoBoxes(t)
	ds := tb.fx.rel.(*deletableStore)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "stable")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	ageRecords(t, tb)
	tb.fx.srv.boxReports.expire()
	if _, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); err != nil {
		t.Fatalf("fixture: a still app = %v", err)
	}
	tb.fx.srv.cfg.Releases = listModHiding{ds, provision.RecordKey(tb.sqid, "shop", remoteHost)}
	if _, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); !errorsIsUnsettled(err) {
		t.Fatalf("a record missing from the modification-time listing = %v, want unsettled", err)
	}
}

func errorsIsUnsettled(err error) bool { return errors.Is(err, errRetireUnsettled) }

// Codex census review of ba69fcc1: deletion evidence that cannot fail. A
// record deleted through retireHostRecord with no audit row at all (the
// audit write is best-effort) still holds the retire; a console that has
// just started cannot vouch for deletions before it, so it holds every
// retire for the window; and a listed record with a zero modification time
// is not settled.
func TestRetireDeletionEvidenceCannotFail(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "stable")
	tb.create(t, tb.token, tb.sqid, "shop", localHost, "ie", "stable")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	ageRecords(t, tb)
	tb.fx.srv.boxReports.expire()
	if _, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); err != nil {
		t.Fatalf("fixture: a still app = %v", err)
	}

	// Zero modification time.
	ds := tb.fx.rel.(*deletableStore)
	tb.fx.srv.cfg.Releases = zeroModStore{ds}
	if _, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); !errorsIsUnsettled(err) {
		t.Fatalf("a zero modification time = %v, want unsettled", err)
	}
	tb.fx.srv.cfg.Releases = ds

	// Just started.
	started := tb.fx.srv.startedAt
	tb.fx.srv.startedAt = time.Now().Add(-time.Minute)
	if _, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); !errorsIsUnsettled(err) {
		t.Fatalf("a console up for a minute = %v, want unsettled", err)
	}
	tb.fx.srv.startedAt = started

	// A deletion with no audit row: retireHostRecord itself, not the door.
	if err := tb.fx.srv.retireInstanceRecord(context.Background(), testSigninHold(tb.fx.srv), tb.sqid, "shop", localHost, "test", "", provision.RetireExpectation{}); err != nil {
		t.Fatal(err)
	}
	if _, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); !errorsIsUnsettled(err) || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("after an unaudited deletion = %v, want unsettled", err)
	}
}

// zeroModStore lists every record with a zero modification time.
type zeroModStore struct{ *deletableStore }

func (s zeroModStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	objs, err := s.deletableStore.ListMod(ctx, prefix)
	for i := range objs {
		objs[i].Mod = time.Time{}
	}
	return objs, err
}
