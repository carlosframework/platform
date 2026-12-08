package console

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// Reviews C and D, round 3, the two P2s Paul sent back on 2026-12-08
// (#1743), over the worlds of processsize_fixr2_test.go.

// ---- Review C R3 P2-2: a tracked GET answers its publication state ----------

// pzrClearOwed is przPublished with sidekiq cleared and the clear's
// publication failed: the app is tracked, its table is empty and its state
// owes the clear.
func pzrClearOwed(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx, token, bucket := przPublished(t, code)
	bucket.set(true, false)
	c, out := pzDoor(t, fx, token, "sidekiq", "")
	fsWant(t, "a clear whose publish fails", c, out, http.StatusBadGateway, policyUnpublishedMsg)
	bucket.set(false, false)
	if st := pzRead(t, fx); st.pub.State != psStateOwed || len(st.table) != 0 {
		t.Fatalf("the world: %+v; want an owed clear", st)
	}
	return fx, token
}

// TestTrackedGetRefusesAnUnreadableState (Review C R3 P2-2): a tracked app
// with an outstanding clear and its publication state unreadable is not
// shown as a confirmed app (200 with the field left out). The GET answers
// the policy-read 503 and stores nothing.
func TestTrackedGetRefusesAnUnreadableState(t *testing.T) {
	fx, token := pzrClearOwed(t, "code-pzr3-get-tracked")
	before := pzRead(t, fx)
	back := pzrTablesAway(t, fx, "app_process_size_publication")
	code, _, out := policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
	back()
	fsWant(t, "a tracked GET with the state unreadable", code, out, http.StatusServiceUnavailable, policyReadFailedMsg)
	if after := pzRead(t, fx); !psSame(after.pub, before.pub) || after.revision != before.revision {
		t.Fatalf("the refused GET changed the state: %+v; was %+v", after, before)
	}
	if v := pzGet(t, fx, token); v.ProcessSizePublication == nil || v.ProcessSizePublication.State != string(psStateOwed) {
		t.Fatalf("the GET with the state back = %+v; want owed", v.ProcessSizePublication)
	}
}

// TestUntrackedGetIgnoresTheSizeTables (Review C R3 P2-2, ruling F2): an
// app that never had a process size reads its marker only, so with both
// size tables unreadable its GET is the same 200 as with both readable.
func TestUntrackedGetIgnoresTheSizeTables(t *testing.T) {
	fx, token, _ := przWorld(t, "code-pzr3-get-untracked")
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"standard"}`, policyCreate)
	if code != http.StatusOK {
		t.Fatalf("the PUT = %d %s", code, out)
	}
	pzrPass(t, fx, "the start pass")
	code, hdr, want := policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
	if code != http.StatusOK {
		t.Fatalf("the GET with the size tables readable = %d %s", code, want)
	}
	logs := captureLog(t)
	back := pzrTablesAway(t, fx, "app_process_size_publication", "app_process_sizes")
	code2, hdr2, got := policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
	back()
	if code2 != http.StatusOK || got != want || hdr2.Get("ETag") != hdr.Get("ETag") {
		t.Fatalf("the GET with the size tables unreadable = %d %s (ETag %q); want 200 %s (ETag %q)",
			code2, got, hdr2.Get("ETag"), want, hdr.Get("ETag"))
	}
	if logs.Len() != 0 {
		t.Fatalf("the untracked GET logged: %s", logs)
	}
}

// ---- Review D R3 P2-3: the instances list of an untracked app ---------------

// pzrListBody is the instances list of shop as the CLI asks for it, plain.
func pzrListBody(t *testing.T, fx *consoleFixture, token string) []byte {
	t.Helper()
	code, body := getBearer(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/instances", token)
	if code != http.StatusOK {
		t.Fatalf("GET instances = %d %s", code, body)
	}
	return body
}

// TestUntrackedListReadsNoSizeTable (Review D R3 P2-3, ruling F2): an app
// that never had a process size reads its marker only, so with the wanted
// table unreadable its plain list makes no size-table query, logs nothing,
// and answers what it answered with the table readable. A tracked app's
// list stays best effort: the failed read is logged and the list answers
// without its process sizes.
func TestUntrackedListReadsNoSizeTable(t *testing.T) {
	t.Run("untracked", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pzr3-list-untracked")
		pzLayoutBeat(t, fx, "12g")
		want := pzrListBody(t, fx, token)
		logs := captureLog(t)
		back := pzrTablesAway(t, fx, "app_process_sizes")
		got := pzrListBody(t, fx, token)
		back()
		if !bytes.Equal(got, want) {
			t.Fatalf("the list with the wanted table unreadable =\n%s\nwant\n%s", got, want)
		}
		if logs.Len() != 0 {
			t.Fatalf("the untracked list logged: %s", logs)
		}
	})
	t.Run("tracked", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pzr3-list-tracked")
		pzLayoutBeat(t, fx, "12g")
		pzSet(t, fx, "sidekiq", "12g")
		logs := captureLog(t)
		back := pzrTablesAway(t, fx, "app_process_sizes")
		rec := pzListRecord(t, fx, token)
		back()
		if _, has := rec["process_sizes"]; has {
			t.Fatalf("the list with the wanted table unreadable carries process_sizes: %s", rec["process_sizes"])
		}
		if !strings.Contains(logs.String(), "app_process_sizes") {
			t.Fatalf("the tracked list's failed read was not logged: %q", logs)
		}
	})
}

// ---- Paul A: a PZ-59 refusal is work for the next re-sign ------------------

// TestBucketAheadRefusalQueuesTheApp (Review D R3 P1, Paul's ruling A): the
// pass has already listed the bucket in this writer holding when a
// verified policy object appears for shop, a live app with no policy row
// (a bucket restore). The door refuses with PZ-59 and writes nothing, but
// hands the app to the re-sign pass's discovered list, so the next real
// pass adopts the object without listing again, and the same command then
// succeeds.
func TestBucketAheadRefusalQueuesTheApp(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pzr3-ahead-unlisted")
	pzrPass(t, fx, "the pass that lists")
	fx.srv.policyStateMu.Lock()
	listedN := fx.srv.policyListedN
	fx.srv.policyStateMu.Unlock()
	if listedN == 0 || pzrRow(t, fx).Revision != 0 {
		t.Fatalf("the world: listed in holding %d, shop's row %+v; want listed, no row", listedN, pzrRow(t, fx))
	}
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
	_, wire, etag := przBucket(t, fx)
	before, audits := pzRead(t, fx), pzrPolicyAudits(t, fx)

	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "the door with a bucket-only object", code, out, http.StatusConflict, pzFill(processSizeMovedMsg, "{app}", "shop"))
	after := pzRead(t, fx)
	if row := pzrRow(t, fx); row.Revision != 0 || row.ProcessSizesTracked {
		t.Fatalf("the refusal recorded a row: %+v", row)
	}
	if !maps.Equal(after.table, before.table) || !psSame(after.pub, before.pub) || after.revision != before.revision ||
		!slices.Equal(after.audits, before.audits) || after.obligation != before.obligation || pzrPolicyAudits(t, fx) != audits {
		t.Fatalf("the refusal wrote something: %+v; was %+v", after, before)
	}
	if _, wire2, etag2 := przBucket(t, fx); etag2 != etag || !bytes.Equal(wire2, wire) {
		t.Fatal("the refusal changed the bucket's object")
	}

	pzrPass(t, fx, "the pass after the refusal")
	if row := pzrRow(t, fx); row.Revision != 1 {
		t.Fatalf("after the pass: shop's row is at revision %d; want the bucket's 1 adopted", row.Revision)
	}
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	if st := pzRead(t, fx); st.revision != 2 || !maps.Equal(st.table, przSidekiq) || !maps.Equal(st.published, przSidekiq) || st.pub.State != psStatePublished {
		t.Fatalf("the same command again: %+v; want revision 2 publishing sidekiq=12g", st)
	}
}

// ---- Paul W1: the overlap warning subtracts nothing -------------------------

// TestOverCommitWarnsWhenTheCopySleepsBetweenSamples (Review C/D R3 P2,
// Paul's ruling W1): the box samples its layout, then its rollout, then
// its committed memory. A 4 GiB copy is awake with a "4g" cell in the
// first two samples and asleep by the third, whose 16 GiB is all other
// workloads'. A 20 GiB overlap then projects 36 GiB, over a 40 GiB box's
// 35 GiB budget. Subtracting the copy's cell would project 32 GiB and
// lose the warning, so nothing is subtracted, whatever the report says of
// the copy: the figure errs toward warning, and stays a warning.
func TestOverCommitWarnsWhenTheCopySleepsBetweenSamples(t *testing.T) {
	const host = "shop-a.example.com"
	recs := []provision.Record{{Host: host, App: "shop", Region: registry.PlacementTarget("pi"), FleetBox: "box-a", CreatedAt: time.Unix(1, 0)}}
	box := func(committed int64, awake bool, cell string) []sizeBox {
		m := &status.BoxMetrics{SizeCommittedMiB: &committed,
			Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{host: {Account: "bab", App: "shop", Awake: awake}}}}
		if cell != "" {
			m.Layout = &status.LayoutReport{Mode: "nested", Rows: map[string]status.RowLayout{host: {Layout: "nested", Size: cell}}}
		}
		return []sizeBox{{Box: "box-a", TotalMiB: 40960, fleet: "pi", report: &status.Box{Label: "box-a", Metrics: m}}}
	}
	pz17 := func(figure int) []string {
		return []string{fmt.Sprintf("warning: during a deploy, web twice and the process sizes on box-a may add up to %d MiB, more than the 35840 MiB it can give. a process there may run out of memory", figure)}
	}
	next := apppolicy.Policy{DefaultSize: "4g", ProcessSizes: map[string]string{"sidekiq": "12g"}}
	for _, tc := range []struct {
		name  string
		awake bool
		cell  string
	}{
		// 16384 + 2*4096 + 12288, the copy's cell not subtracted.
		{"the copy slept between the samples", true, "4g"},
		// A cell that names the worker too, or none: the same figure.
		{"a cell that names a worker", true, "4g sidekiq:12g"},
		{"no attribution", true, ""},
		{"asleep", false, "-"},
	} {
		if got := fleetSizeWarnings(box(16384, tc.awake, tc.cell), recs, next); !slices.Equal(got, pz17(36864)) {
			t.Errorf("%s: warnings %q; want %q", tc.name, got, pz17(36864))
		}
	}
}
