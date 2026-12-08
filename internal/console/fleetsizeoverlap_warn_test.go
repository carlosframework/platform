package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// #892, plan 2026-12-08 Task 4: the PS-2-C18 report for instances already
// over the overlap limit, a reply warning and never a gate.

// PS-2-C18, verbatim from the deck. Args: host, copies, size, box,
// largest size.
const ovC18 = "warning: %s runs %d copies at size %s, which is too big for %s to start a new build beside the old one, so deploys to it will fail. choose %s or smaller"

// ovWarnRec is shop's record of host on fleet pi, labelled to box.
func ovWarnRec(host, box string, at time.Time) provision.Record {
	return provision.Record{Host: host, App: "shop", Region: registry.PlacementTarget("pi"), FleetBox: box, CreatedAt: at}
}

// ovFresh is a fresh status report for box.
func ovFresh(box string, now time.Time) *status.Box {
	return &status.Box{Label: box, GeneratedAt: now}
}

func TestFleetOverlapWarningLines(t *testing.T) {
	now := time.Now()
	at := time.Unix(100, 0).UTC()
	stale := &status.Box{Label: "pi-7", GeneratedAt: now.Add(-time.Hour)}
	boxes := []sizeBox{
		{Box: "pi-1", TotalMiB: 31900, fleet: "pi", report: ovFresh("pi-1", now)},
		{Box: "pi-2", TotalMiB: 64000, fleet: "pi", report: ovFresh("pi-2", now)},
		{Box: "pi-3", TotalMiB: 1000, fleet: "pi", report: ovFresh("pi-3", now)},
		{Box: "pi-4", TotalMiB: 0, fleet: "pi", report: ovFresh("pi-4", now)},
		{Box: "pi-5", TotalMiB: 31900, fleet: "pi", report: ovFresh("pi-5", now), draining: true},
		{Box: "pi-6", TotalMiB: 64000, fleet: "pi", report: ovFresh("pi-6", now)},
		{Box: "pi-7", TotalMiB: 31900, fleet: "pi", report: stale},
		{Box: "pi-1", TotalMiB: 8000, fleet: "other", report: ovFresh("pi-1", now)},
	}
	a := ovWarnRec("a.example.com", "pi-1", at)
	b := ovWarnRec("b.example.com", "pi-2", at)
	// Unlabelled and unassigned: no box serves it yet, so none is named.
	unlabelled := ovWarnRec("c.example.com", "", at)
	retired := ovWarnRec("d.example.com", "pi-1", at)
	retired.Retired = true
	tiny := ovWarnRec("e.example.com", "pi-3", at)
	unknown := ovWarnRec("f.example.com", "pi-4", at)
	platform := provision.Record{Host: "g.example.com", App: "shop", Region: "ie", CreatedAt: at}
	// Assigned to pi-6 and pi-5, which is smaller and draining: pi-5 does
	// not serve it, so it is not named.
	drained := ovWarnRec("h.example.com", "", at)
	drained.ReplicaAssignment = &replicas.Assignment{Boxes: []string{"pi-6", "pi-5"}}
	// Assigned to pi-6 and pi-7, whose report is stale: pi-7 does not serve.
	silent := ovWarnRec("i.example.com", "", at)
	silent.ReplicaAssignment = &replicas.Assignment{Boxes: []string{"pi-6", "pi-7"}}
	// Assigned to pi-6 and pi-1, both serving: pi-1 is named.
	assigned := ovWarnRec("j.example.com", "", at)
	assigned.ReplicaAssignment = &replicas.Assignment{Boxes: []string{"pi-6", "pi-1"}}
	recs := []provision.Record{a, b, unlabelled, retired, tiny, unknown, platform, drained, silent, assigned}

	for _, tc := range []struct {
		name   string
		p      apppolicy.Policy
		copies int
		want   []string
	}{
		{"16g at copies 2", apppolicy.Policy{DefaultSize: "16g"}, 2, []string{
			fmt.Sprintf(ovC18, "a.example.com", 2, "16g", "pi-1", "12g"),
			fmt.Sprintf(ovC18, "j.example.com", 2, "16g", "pi-1", "12g"),
		}},
		{"32g at copies 3", apppolicy.Policy{DefaultSize: "32g"}, 3, []string{
			fmt.Sprintf(ovC18, "a.example.com", 3, "32g", "pi-1", "12g"),
			fmt.Sprintf(ovC18, "b.example.com", 3, "32g", "pi-2", "24g"),
			fmt.Sprintf(ovC18, "h.example.com", 3, "32g", "pi-6", "24g"),
			fmt.Sprintf(ovC18, "i.example.com", 3, "32g", "pi-6", "24g"),
			fmt.Sprintf(ovC18, "j.example.com", 3, "32g", "pi-1", "12g"),
		}},
		{"16g at copies 1", apppolicy.Policy{DefaultSize: "16g"}, 1, nil},
		{"12g at copies 2", apppolicy.Policy{DefaultSize: "12g"}, 2, nil},
		{"a shared size", apppolicy.Policy{DefaultSize: "xlarge"}, 2, nil},
		{"a stale 16g override", apppolicy.Policy{DefaultSize: "4g", Sizes: map[string]apppolicy.SizeOverride{
			"a.example.com": {Size: "16g", CreatedAt: at.Add(time.Hour)}}}, 2, nil},
		{"a current 16g override", apppolicy.Policy{DefaultSize: "4g", Sizes: map[string]apppolicy.SizeOverride{
			"a.example.com": {Size: "16g", CreatedAt: at}}}, 2, []string{
			fmt.Sprintf(ovC18, "a.example.com", 2, "16g", "pi-1", "12g"),
		}},
	} {
		got := fleetOverlapWarningLines(boxes, recs, tc.p, tc.copies, now)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// ovPolicyGet is the policy GET on shop, decoded.
func ovPolicyGet(t *testing.T, fx *consoleFixture, token string) policyReply {
	t.Helper()
	code, _, out := policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET = %d %s", code, out)
	}
	var r policyReply
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func ovWarnings(t *testing.T, what string, code int, out string) []string {
	t.Helper()
	if code != http.StatusOK {
		t.Fatalf("%s = %d %s", what, code, out)
	}
	var r policyReply
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	return r.Warnings
}

// An app already at 16g with two copies on 32 GiB boxes is reported on
// the GET and on every PUT (an egress-only one, and a smaller override on
// one instance, which leaves the other reported), never refused.
func TestOverlapWarningsOnGetAndPut(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
	both := []string{
		fmt.Sprintf(ovC18, "a.example.com", 2, "16g", "pi-1", "12g"),
		fmt.Sprintf(ovC18, "b.example.com", 2, "16g", "pi-2", "12g"),
	}
	if got := ovPolicyGet(t, fx, token).Warnings; !reflect.DeepEqual(got, both) {
		t.Fatalf("GET warnings = %q, want %q", got, both)
	}
	code, out := ovPolicyPut(t, fx, token, `{"egress_allow":["10.0.5.20"]}`)
	if got := ovWarnings(t, "egress-only PUT", code, out); !reflect.DeepEqual(got, both) {
		t.Fatalf("egress-only PUT warnings = %q, want %q", got, both)
	}
	code, out = ovPolicyPut(t, fx, token, `{"size":{"host":"a.example.com","value":"4g"}}`)
	if got, want := ovWarnings(t, "4g on a", code, out), both[1:]; !reflect.DeepEqual(got, want) {
		t.Fatalf("PUT 4g on a: warnings = %q, want %q", got, want)
	}
}

func TestOverlapWarningsNone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		copies int
		policy func(a *provision.Record) apppolicy.Policy
	}{
		{"16g at copies 1", 1, func(*provision.Record) apppolicy.Policy { return apppolicy.Policy{DefaultSize: "16g"} }},
		{"12g at copies 2", 2, func(*provision.Record) apppolicy.Policy { return apppolicy.Policy{DefaultSize: "12g"} }},
		{"a stale 16g override at copies 2", 2, func(a *provision.Record) apppolicy.Policy {
			return apppolicy.Policy{DefaultSize: "4g", Sizes: map[string]apppolicy.SizeOverride{
				a.Host: {Size: "16g", CreatedAt: a.CreatedAt.Add(-time.Hour)}, "b.example.com": {Size: "16g", CreatedAt: time.Unix(1, 0).UTC()}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token := ovWorld(t, 31900, 31900)
			if tc.copies > 1 {
				ovCopies(t, fx, token, tc.copies)
			}
			putShopPolicy(t, fx, tc.policy(shopRec(t, fx, "a.example.com")))
			if got := ovPolicyGet(t, fx, token).Warnings; got != nil {
				t.Fatalf("GET warnings = %q", got)
			}
			code, out := ovPolicyPut(t, fx, token, `{"egress_allow":["10.0.5.20"]}`)
			if got := ovWarnings(t, "egress-only PUT", code, out); got != nil {
				t.Fatalf("PUT warnings = %q", got)
			}
		})
	}
}

// fleetStatusListFails is a store whose listing of fleet box status
// reports fails.
type fleetStatusListFails struct{ release.Store }

func (s fleetStatusListFails) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, "fleets/") && strings.Contains(prefix, "/status/") {
		return nil, fmt.Errorf("listing failed")
	}
	return s.Store.List(ctx, prefix)
}

// A read that fails gives no warning, not an error.
func TestOverlapWarningsReadFails(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
	fx.srv.cfg.Releases = fleetStatusListFails{fx.srv.cfg.Releases}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.srv.fleetOverlapWarnings(context.Background(), acct, "shop", apppolicy.Policy{DefaultSize: "16g"}); got != nil {
		t.Fatalf("warnings over a failed box read = %q", got)
	}
}

// boxReportGetFails is a store whose read of one fleet box's status
// report fails, so sizeBoxes's read is incomplete.
type boxReportGetFails struct {
	release.Store
	box string
}

func (s boxReportGetFails) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, "fleets/pi/status/boxes/"+s.box) {
		return nil, "", fmt.Errorf("read failed")
	}
	return s.Store.Get(ctx, key)
}

// Review round 1, finding 1: a box read that is incomplete gives no
// warning, though another box, readable at 31,900 MiB, would warn.
func TestOverlapWarningsIncompleteRead(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	p := apppolicy.Policy{DefaultSize: "16g"}
	if got := fx.srv.fleetOverlapWarnings(context.Background(), acct, "shop", p); len(got) != 2 {
		t.Fatalf("whole read: warnings = %q, want two", got)
	}
	fx.srv.cfg.Releases = boxReportGetFails{Store: fx.srv.cfg.Releases, box: "pi-2"}
	if got := fx.srv.fleetOverlapWarnings(context.Background(), acct, "shop", p); got != nil {
		t.Fatalf("pi-2's report unread: warnings = %q", got)
	}
}

// Final review finding 3: an app with more than instanceListMax record
// keys is still reported. 499 records on the home region (none of them
// warned about) bring shop to 501 keys; a, at a current 16g override, is
// the one affected instance.
func TestOverlapWarningsPastListMax(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	for i := range 499 {
		putFleetRecord(t, fx, "shop", fmt.Sprintf("h%03d.example.com", i), func(r *provision.Record) { r.Region = "" })
	}
	a := shopRec(t, fx, "a.example.com")
	p := apppolicy.Policy{DefaultSize: "4g", Sizes: map[string]apppolicy.SizeOverride{
		"a.example.com": {Size: "16g", CreatedAt: a.CreatedAt}}}
	putShopPolicy(t, fx, p)
	keys, err := fx.rel.List(context.Background(), provision.RecordsPrefix(fx.sqid, "shop"))
	if err != nil || len(keys) <= instanceListMax {
		t.Fatalf("record keys = %d, %v; want more than %d", len(keys), err, instanceListMax)
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{fmt.Sprintf(ovC18, "a.example.com", 2, "16g", "pi-1", "12g")}
	if got := fx.srv.fleetOverlapWarnings(context.Background(), acct, "shop", p); !reflect.DeepEqual(got, want) {
		t.Fatalf("warnings over 501 keys = %q, want %q", got, want)
	}
}

// warnCopiesStall is a store that runs probe whenever the policy PUT's
// warning read (fleetOverlapPutWarnings) reads the app's copies, as a
// stalled report would be at that point.
type warnCopiesStall struct {
	release.Store
	probe func()
}

func (s warnCopiesStall) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.Contains(string(debug.Stack()), ".fleetOverlapPutWarnings") {
		s.probe()
	}
	return s.Store.Get(ctx, key)
}

// Final review finding 2: a PUT that took replicaFloorMu for its size
// check has released it by the time it reads its warnings, so a floor
// operation elsewhere (the copies door's lockReplicaFloor) proceeds while
// the warning read is stalled.
func TestOverlapPutWarningsReleaseFloorLock(t *testing.T) {
	fx, token := ovWorld(t, 64000, 64000)
	ovCopies(t, fx, token, 2)
	probed := false
	fx.srv.cfg.Releases = warnCopiesStall{Store: fx.srv.cfg.Releases, probe: func() {
		if probed {
			return
		}
		probed = true
		got := make(chan struct{})
		go func() {
			fx.srv.lockReplicaFloor()()
			close(got)
		}()
		select {
		case <-got:
		case <-time.After(2 * time.Second):
			t.Error("a floor operation waited on the PUT's warning read")
		}
	}}
	code, out := ovPolicyPut(t, fx, token, `{"default_size":"16g"}`)
	if code != http.StatusOK {
		t.Fatalf("PUT 16g = %d %s", code, out)
	}
	if !probed {
		t.Fatal("the PUT read no warnings")
	}
}
