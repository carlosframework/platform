package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// S3 polling part 4, Task 9 (spec §3.3, §4): steering is one of the readers
// that stays exactly as today. Its desired state is a whole-set decision (a
// record missing from it is a DNS record deleted), so a slot failure on ANY
// record holds convergence, a record no filter would ever pick included.

// TestSteeringGateHoldsOnSkippedRecordFailure: the deployment has a steered
// record and, in another app, a remote, unsteered record with no move, run,
// seed or fleet placement: every part 4 filter skips it (the Reconcile
// selector: out of scope, no row, no journal, its app has no other key; the
// moves idle selector: no Move). Its slot will not read. The judged steering
// pass still fails closed, naming the record, and never converges; once
// the slot reads, the pass converges on the steered host.
func TestSteeringGateHoldsOnSkippedRecordFailure(t *testing.T) {
	quietLog(t)
	ctx := context.Background()
	wd := newOffWorld(t)
	steered := provision.Record{Schema: 1, Host: "steer.example.com", Slug: "steer", Account: wd.acct, App: "app",
		Channel: "stable", Steering: "latency", CreatedAt: wd.now}
	skipped := provision.Record{Schema: 1, Host: "far.example.com", Slug: "far", Account: wd.acct, App: "other",
		Region: "us-east-2", Channel: "stable", CreatedAt: wd.now}
	for _, rec := range []provision.Record{steered, skipped} {
		if err := provision.CreateRecord(ctx, wd.s, rec); err != nil {
			t.Fatal(err)
		}
	}
	// Fixture: the moves idle selector, the one host-side filter this test
	// can ask directly, skips the record.
	if sel := movesIdleSelector([]provision.ListedRecord{{Key: provision.RecordKey(wd.acct, "other", skipped.Host),
		Account: wd.acct, App: "other", Host: skipped.Host, Rec: &skipped}}); len(sel) != 0 {
		t.Fatalf("fixture: the moves idle selector picks the skipped record: %v", sel)
	}

	judge := newBoxJudge(claimsOffEnv)
	if judge == nil {
		t.Fatal("fixture: a claims-off box has no judge")
	}
	pctx := provision.WithLifetimes(ctx, judge)
	slotKey := provision.HostIncarnationKey(skipped.Host)
	failing := failingGetStore{Store: wd.s, bad: slotKey, err: errors.New("slot unreadable")}
	var calls int
	var desired []registry.Route
	converge := func(_ context.Context, routes []registry.Route, _ [][]byte) error {
		calls++
		desired = routes
		return nil
	}

	err := steeringPass(pctx, failing, converge)
	if err == nil {
		t.Fatal("a steering pass with an unreadable slot returned nil")
	}
	if calls != 0 {
		t.Fatalf("converge ran %d times with a slot unread; want 0", calls)
	}
	if !strings.Contains(err.Error(), skipped.Host) {
		t.Fatalf("err = %v; want the unreadable record named", err)
	}

	// The slot reads again: the pass converges on the steered host only.
	if err := steeringPass(pctx, wd.s, converge); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(desired) != 1 || desired[0].Host != steered.Host {
		t.Fatalf("converge ran %d times with %+v; want once, with %s", calls, desired, steered.Host)
	}
}
