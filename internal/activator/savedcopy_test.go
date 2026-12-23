package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

var savedCopyCreated = time.Date(2026, 12, 14, 9, 0, 0, 123456789, time.UTC)

// swapHasReplica answers the bucket's replica question from has.
func swapHasReplica(t *testing.T, has func(prefix string) (bool, error)) *int {
	t.Helper()
	n, prev := 0, hasOwnReplica
	hasOwnReplica = func(_ context.Context, _, prefix, _ string) (bool, error) { n++; return has(prefix) }
	t.Cleanup(func() { hasOwnReplica = prev })
	return &n
}

// tiedService is a box on fleet pi, label box-a, whose records are recs.
func tiedService(t *testing.T, b Backend, recs map[string]*provision.Record) (*Service, *fakeClock) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := newTrackedService(t, Config{Bucket: "test-bucket", Prefix: "hib", Idle: time.Hour}, b, reg)
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	a.now = clk.now
	a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "box-a", Record: func(_ context.Context, rt registry.Route) (*provision.Record, error) {
		rec := recs[rt.Host]
		if rec == nil {
			return nil, errors.New("record unreadable")
		}
		return rec, nil
	}}
	return a, clk
}

func tiedRecord(rt registry.Route) *provision.Record {
	return &provision.Record{Schema: 1, Host: rt.Host, Account: "bab", App: "shop", Region: "fleet/pi",
		CreatedAt: savedCopyCreated, FleetBox: "box-a", FleetBoxAt: rt.Assigned, FleetBoxMoved: rt.Moved}
}

// Each refused start of a tied instance is reported with the reason its
// owner can act on, under the record's identity, and goes when it starts.
func TestStartRefusalReasons(t *testing.T) {
	for _, tc := range []struct {
		name    string
		has     bool
		hasErr  error
		local   bool // an unmarked copy is on this box, which the wake sets aside
		corrupt bool
		// unrestorable: the replica holds files but no chain to start from
		unrestorable bool
		want         string
	}{
		{name: "no copy anywhere", want: RefusedNoSavedCopy},
		{name: "a copy is set aside", local: true, want: RefusedSetAside},
		{name: "a replica that restored nothing", has: true, want: RefusedUnusableCopy},
		{name: "a replica that restored corrupt", corrupt: true, want: RefusedUnusableCopy},
		{name: "a replica with files and no chain start", unrestorable: true, want: RefusedUnusableCopy},
		{name: "the bucket cannot say", hasErr: errors.New("unreachable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := testExecBackend(t)
			rt := fleetRoute(b, assignB, true)
			rt.Account, rt.App, rt.Region = "bab", "shop", "fleet/pi"
			if tc.local {
				localCopy(t, rt.DBPath, "")
			}
			switch {
			case tc.unrestorable:
				swapRestoreReplica(t, func(context.Context, string, string, string, string) (bool, error) {
					return false, fmt.Errorf("restore: %w", lease.ErrNoRestorableBackup)
				})
			case tc.corrupt:
				swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
					return true, os.WriteFile(dbPath, []byte("not a database"), 0o600)
				})
			default:
				replicaCalls(t, false)
			}
			swapHasReplica(t, func(string) (bool, error) { return tc.has, tc.hasErr })
			rb := &ruleBackend{fakeBackend: &fakeBackend{}, eb: b, t: t}
			a, _ := tiedService(t, rb, map[string]*provision.Record{rt.Host: tiedRecord(rt)})
			if _, err := a.beginRequest(context.Background(), rt); err == nil {
				t.Fatal("the start was not refused")
			}
			got, total := a.StartRefusals()
			if tc.want == "" {
				if total != 0 {
					t.Fatalf("reported %+v for an answer nobody could read", got)
				}
				return
			}
			if total != 1 || got[0].Reason != tc.want || got[0].Host != rt.Host || got[0].Account != "bab" || got[0].App != "shop" ||
				got[0].Assigned != assignB || !got[0].CreatedAt.Equal(savedCopyCreated) {
				t.Fatalf("reported %+v (%d), want %s under the record's identity", got, total, tc.want)
			}
			a.clearStartRefusal(rt.Host)
			if _, total := a.StartRefusals(); total != 0 {
				t.Fatal("the refusal outlived the start")
			}
		})
	}
}

func TestStartRefusalClearsOnAStart(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignB, true)
	rt.Region = "fleet/pi"
	replicaCalls(t, false)
	checks := swapHasReplica(t, func(string) (bool, error) { return false, nil })
	rb := &ruleBackend{fakeBackend: &fakeBackend{}, eb: b, t: t}
	a, clk := tiedService(t, rb, map[string]*provision.Record{rt.Host: tiedRecord(rt)})
	refuse := func() StartRefusal {
		t.Helper()
		if _, err := a.beginRequest(context.Background(), rt); err == nil {
			t.Fatal("the start was not refused")
		}
		got, total := a.StartRefusals()
		if total != 1 {
			t.Fatalf("reported %+v", got)
		}
		return got[0]
	}
	first := refuse()
	clk.advance(30 * time.Minute)
	second := refuse()
	if !second.Since.Equal(first.Since) || !second.Last.After(first.Last) {
		t.Fatalf("since %v last %v, then since %v last %v; want one stretch", first.Since, first.Last, second.Since, second.Last)
	}
	if *checks != 1 {
		t.Fatalf("asked the bucket %d times in half an hour, want once", *checks)
	}
	clk.advance(40 * time.Minute)
	refuse()
	if *checks != 2 {
		t.Fatalf("asked the bucket %d times in over an hour, want twice", *checks)
	}
	replicaCalls(t, true)
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	done()
	if got, total := a.StartRefusals(); total != 0 {
		t.Fatalf("still reported after it started: %+v", got)
	}
}

func TestStartRefusalsAgeAndCap(t *testing.T) {
	a, clk := tiedService(t, &fakeBackend{}, nil)
	a.refusals.hosts = map[string]*startRefusalEntry{}
	for i := range startRefusalCap + 5 {
		host := fmt.Sprintf("h%03d.example.com", i)
		a.refusals.hosts[host] = &startRefusalEntry{StartRefusal: StartRefusal{Host: host, Last: clk.now().Add(time.Duration(i) * time.Second)}}
	}
	got, total := a.StartRefusals()
	if len(got) != startRefusalCap || total != startRefusalCap+5 || got[0].Host != "h104.example.com" {
		t.Fatalf("%d of %d, first %s; want the newest %d", len(got), total, got[0].Host, startRefusalCap)
	}
	clk.advance(startRefusalMaxAge + time.Hour)
	if _, total := a.StartRefusals(); total != 0 {
		t.Fatalf("%d still reported a day after the last attempt", total)
	}
}

func savedOf(a *Service) map[string]SavedCopy {
	copies, _ := a.SavedCopies()
	return copies
}

func TestSavedCopySweep(t *testing.T) {
	row := func(host string, created int64) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Region: "fleet/pi", Account: "bab", App: "shop", DBPath: "/data/" + host + ".db", CreatedAt: created}
	}
	saved, empty, unread := row("saved.example.com", 1), row("empty.example.com", 1), row("unread.example.com", 1)
	recs := map[string]*provision.Record{}
	for _, rt := range []registry.Route{saved, empty} {
		recs[rt.Host] = tiedRecord(rt)
	}
	skipped := []registry.Route{row("stateless.example.com", 1), row("copies.example.com", 1), row("region.example.com", 1), row("site.example.com", 1)}
	skipped[0].Stateless, skipped[1].FleetBoxes, skipped[2].Region, skipped[3].Kind = true, "box-a,box-b", "eu", "static"
	a, clk := tiedService(t, &fakeBackend{}, recs)
	has := map[string]bool{"hib/" + saved.Host: true}
	var asked []string
	fail := false
	swapHasReplica(t, func(prefix string) (bool, error) {
		asked = append(asked, prefix)
		if fail {
			return false, errors.New("unreachable")
		}
		return has[prefix], nil
	})
	rows := append([]registry.Route{saved, empty, unread}, skipped...)
	sweep := func() []string {
		asked = nil
		a.SavedCopySweep(context.Background(), rows)
		return asked
	}
	if got := sweep(); len(got) != 2 {
		t.Fatalf("asked about %q, want the two instances whose records could be read", got)
	}
	if _, store := a.SavedCopies(); store == "" {
		t.Fatal("the storage the copies were seen in has no id")
	}
	got := savedOf(a)
	if len(got) != 1 || !got[saved.Host].CreatedAt.Equal(savedCopyCreated) || !got[saved.Host].CheckedAt.Equal(clk.now()) {
		t.Fatalf("saved copies %+v, want only %s", got, saved.Host)
	}
	// A "no" is asked again after 5, 10, 20, 40 and then 60 minutes.
	clk.advance(savedCopyNoFirst - time.Second)
	if got := sweep(); len(got) != 0 {
		t.Fatalf("asked again too soon: %q", got)
	}
	clk.advance(time.Second)
	if got := sweep(); len(got) != 1 || got[0] != "hib/"+empty.Host {
		t.Fatalf("asked %q, want the no again", got)
	}
	n := 0
	for range 24 * 60 {
		clk.advance(time.Minute)
		n += len(sweep())
	}
	if n < 24 || n > 30 {
		t.Fatalf("a day asked %d times, want about hourly for the no and once for the yes", n)
	}
	// An unreadable bucket keeps the last yes, and never makes one.
	fail = true
	clk.advance(savedCopyYes)
	before := savedOf(a)[saved.Host]
	sweep()
	if after := savedOf(a); len(after) != 1 || after[saved.Host] != before {
		t.Fatalf("after an unreadable bucket: %+v, want %+v kept", after, before)
	}
	// A yes that turns into a no goes, and so does a host no longer here.
	fail, has = false, nil
	clk.advance(savedCopyYes)
	sweep()
	if got := savedOf(a); len(got) != 0 {
		t.Fatalf("still claims %+v", got)
	}
	has = map[string]bool{"hib/" + saved.Host: true}
	clk.advance(savedCopyYes)
	sweep()
	rows[0].CreatedAt = 2 // deleted and created again: nothing is carried over
	recs[saved.Host] = nil
	sweep()
	if got := savedOf(a); len(got) != 0 {
		t.Fatalf("the new instance was credited with the old one's copy: %+v", got)
	}
	recs[saved.Host] = tiedRecord(saved)
	clk.advance(savedCopyYes)
	sweep()
	rows = nil
	sweep()
	if got := savedOf(a); len(got) != 0 {
		t.Fatalf("a host that left is still claimed: %+v", got)
	}
}

func TestSavedCopySweepIsSpreadOut(t *testing.T) {
	recs := map[string]*provision.Record{}
	var rows []registry.Route
	for i := range savedCopyBatch*2 + 1 {
		rt := registry.Route{Host: fmt.Sprintf("h%03d.example.com", i), Kind: "instance", Region: "fleet/pi", DBPath: "/data/x.db", CreatedAt: 1}
		rows, recs[rt.Host] = append(rows, rt), tiedRecord(rt)
	}
	a, clk := tiedService(t, &fakeBackend{}, recs)
	n := swapHasReplica(t, func(string) (bool, error) { return true, nil })
	for i, want := range []int{savedCopyBatch, 2 * savedCopyBatch, 2*savedCopyBatch + 1, 2*savedCopyBatch + 1} {
		more := a.SavedCopySweep(context.Background(), rows)
		if *n != want || more != (i < 2) {
			t.Fatalf("sweep %d: asked %d in all, more %v; want %d", i+1, *n, more, want)
		}
	}
	// The first pass asks about every row and ends, however long it takes: a
	// "no" that is due again by then does not keep it going.
	a.saved.hosts = nil
	*n = 0
	swapHasReplica(t, func(string) (bool, error) { *n++; clk.advance(5 * time.Minute); return false, nil })
	mixed := slices.Clone(rows)
	for i := range 20 * savedCopyBatch { // sites, which are not asked about
		mixed = append(mixed, registry.Route{Host: fmt.Sprintf("s%04d.example.com", i), Kind: "static", Region: "fleet/pi"})
	}
	a.SavedCopyFirstPass(context.Background(), mixed)
	if len(a.saved.hosts) != len(rows) || *n > len(rows)+savedCopyBatch {
		t.Fatalf("the first pass asked %d times, about %d of %d rows", *n, len(a.saved.hosts), len(rows))
	}
	*n = 2*savedCopyBatch + 1
	a.Fleet = FleetWake{}
	a.saved.hosts = nil
	a.SavedCopySweep(context.Background(), rows)
	if *n != 2*savedCopyBatch+1 {
		t.Fatal("a box that is not on a fleet asked the bucket")
	}
}
