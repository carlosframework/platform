package host

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/registry"
)

// A member bound by the identity walk whose edges record was gone before
// this box ever observed it can never enroll: only an observation supplies
// the scope enqueue needs. Its pending termination must page exactly once
// with a reason that says so, survive a restart without re-paging, and stay
// pending (the member is never declared gone on this path).
func TestDeparturePendingWithoutObservationPagesOnce(t *testing.T) {
	x := newScanRig(t, 0)
	account, region := x.d.Box.Account, x.d.Box.Scope.CloudRegion
	iid := "i-2123456789abcdef0"
	ref := groupReferenceOf(account, iid)
	signer := boxidtest.NewSigner(t)
	_, raw := signer.Record(t, ref, account, region, iid)
	if _, err := x.store.Put(t.Context(), boxid.Key(ref), raw, ""); err != nil {
		t.Fatal(err)
	}
	repo := &departureIdentities{Registry: x.r, Store: x.store, Verifier: boxid.Verifier{Account: account, Certs: signer.Certs()}, Fixed: map[string]string{}, Region: region, Now: func() time.Time { return x.now }}
	x.c.cfg.Identities = repo
	for done := false; !done; {
		var err error
		if done, _, err = repo.Walk(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if o, known, err := repo.Resolve(t.Context(), ref, iid); err != nil || !known || o.Known {
		t.Fatalf("want a bound, unobserved identity: %+v %v %v", o, known, err)
	}
	h := registry.HAPendingTermination{Account: account, Region: region, IID: iid, ReceivedAt: x.now}
	if err := x.r.ParkTermination(t.Context(), h, ""); err != nil {
		t.Fatal(err)
	}
	var codes []string
	// Production wiring with no sink armed: nothing is delivered, so nothing
	// is marked. Then a failing sink: still not marked. The page is retried
	// under the hourly bound and stops only once one is delivered.
	alerting.Arm(nil)
	t.Cleanup(func() { alerting.Arm(nil) })
	x.c.cfg.PageIdentity = pageDeparturePending
	run := func(c *Controller, d time.Duration) {
		t.Helper()
		end := x.now.Add(d)
		for ; x.now.Before(end); x.now = x.now.Add(30 * time.Second) {
			if err := c.step(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	run(x.c, time.Hour)
	if hints, err := x.r.PendingTerminations(t.Context(), x.now.Add(time.Hour), 32); err != nil || len(hints) != 1 || hints[0].LastError != "evidence_no_observation" {
		t.Fatalf("no sink must not mark the page delivered: %+v %v", hints, err)
	}
	failed := 0
	alerting.Arm(&alerting.Sinks{WebhookURL: "https://hooks.example.com/x", Post: func(string, []byte) error { failed++; return errors.New("webhook down") }})
	run(x.c, 59*time.Minute)
	if failed != 1 {
		t.Fatalf("failed deliveries=%d, want 1 inside the hour", failed)
	}
	delivered := 0
	alerting.Arm(&alerting.Sinks{WebhookURL: "https://hooks.example.com/x", Post: func(_ string, body []byte) error {
		delivered++
		codes = append(codes, string(body))
		return nil
	}})
	run(x.c, 3*time.Hour)
	// Restart: a fresh controller on the same journal.
	restarted := &Controller{cfg: x.c.cfg}
	run(restarted, 3*time.Hour)
	if delivered != 1 || len(codes) != 1 || !strings.Contains(codes[0], "code=evidence_no_observation count=1") || !strings.Contains(codes[0], iid) {
		t.Fatalf("pages=%q, want exactly one evidence_no_observation page", codes)
	}
	hints, err := x.r.PendingTerminations(t.Context(), x.now.Add(time.Hour), 32)
	if err != nil || len(hints) != 1 || hints[0].IID != iid || hints[0].LastError != "evidence_no_observation paged" {
		t.Fatalf("hint must stay pending with its reason: %+v %v", hints, err)
	}
	rows, err := x.r.PendingDepartures(t.Context(), x.now.Add(24*time.Hour), 32)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range rows {
		if d.Box.InstanceID == iid {
			t.Fatal("an unobserved member was enrolled as departed")
		}
	}
}

func TestPendingTerminationOnceRetriesUntilDelivered(t *testing.T) {
	r, err := registry.Open(t.TempDir() + "/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx, at := t.Context(), time.Now()
	const code = "evidence_no_observation"
	a := registry.HAPendingTermination{Account: "111122223333", Region: "eu-west-1", IID: "i-1123456789abcdef0", ReceivedAt: at}
	b := a
	b.IID = "i-2123456789abcdef0"
	for _, h := range []registry.HAPendingTermination{a, b} {
		if err = r.ParkTermination(ctx, h, ""); err != nil {
			t.Fatal(err)
		}
	}
	if page, e := r.RetryPendingTermination(ctx, a, at, "evidence"); e != nil || !page {
		t.Fatal("first page", page, e)
	}
	// An older server's ordinary retry writes the bare code while the global
	// bound withholds the page; that must not read as delivered.
	if page, e := r.RetryPendingTermination(ctx, b, at.Add(time.Minute), code); e != nil || page {
		t.Fatal("throttled ordinary page", page, e)
	}
	if page, e := r.RetryPendingTerminationOnce(ctx, b, at.Add(2*time.Minute), code); e != nil || page {
		t.Fatal("throttled page", page, e)
	}
	// Claimed but never marked (delivery failed, or the process stopped):
	// claimed again after the hourly bound, not every pass.
	if page, e := r.RetryPendingTerminationOnce(ctx, b, at.Add(time.Hour+time.Minute), code); e != nil || !page {
		t.Fatal("withheld page never claimed", page, e)
	}
	if page, e := r.RetryPendingTerminationOnce(ctx, b, at.Add(time.Hour+2*time.Minute), code); e != nil || page {
		t.Fatal("undelivered page reclaimed inside the hour", page, e)
	}
	if page, e := r.RetryPendingTerminationOnce(ctx, b, at.Add(2*time.Hour+2*time.Minute), code); e != nil || !page {
		t.Fatal("undelivered page not retried", page, e)
	}
	if err = r.MarkPendingTerminationPaged(ctx, b, code); err != nil {
		t.Fatal(err)
	}
	if page, e := r.RetryPendingTerminationOnce(ctx, b, at.Add(5*time.Hour), code); e != nil || page {
		t.Fatal("paged twice", page, e)
	}
	hints, err := r.PendingTerminations(ctx, at.Add(6*time.Hour), 32)
	if err != nil || len(hints) != 2 {
		t.Fatal(hints, err)
	}
}
