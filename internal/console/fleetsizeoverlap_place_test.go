package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// #892, plan 2026-12-08 Task 3: the overlap rule at the placement door.
// ovWorld's shop runs on fleet pi; fleet big (bg-1, bg-2) is the target.

// ovBig adds the account's fleet big with bg-1 and bg-2 at the
// fleet-sizes floor, reporting mib MiB each.
func ovBig(t *testing.T, fx *consoleFixture, mib int64) {
	t.Helper()
	sizeFleet(t, fx, "big", fx.sqid, "bg-1", "bg-2")
	for _, b := range []string{"bg-1", "bg-2"} {
		fsBeat(t, fx, "big", b, mib, release.FleetSizesFloor, "none", "")
	}
}

func TestOverlapPlaceDoor(t *testing.T) {
	t.Run("16g at copies 2 onto a 31,900 MiB fleet refused", func(t *testing.T) {
		fx, token := ovWorld(t, 31900, 31900)
		ovCopies(t, fx, token, 2)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
		ovBig(t, fx, 31900)
		code, out := fsPlace(t, fx, token, "fleet/big")
		fsWant(t, "place 16g copies 2 onto big", code, out, http.StatusConflict, fmt.Sprintf(ovC16, "16g", "bg-1", "12g"))
		if r := shopRec(t, fx, "a.example.com"); r.Region != "fleet/pi" {
			t.Fatalf("a refused move left the record at %q", r.Region)
		}
	})
	t.Run("16g at copies 2 onto a 64,000 MiB fleet admitted", func(t *testing.T) {
		fx, token := ovWorld(t, 31900, 31900)
		ovCopies(t, fx, token, 2)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
		ovBig(t, fx, 64000)
		code, out := fsPlace(t, fx, token, "fleet/big")
		fsWant(t, "place 16g copies 2 onto big", code, out, http.StatusOK, "")
	})
	t.Run("copies 1 admitted", func(t *testing.T) {
		fx, token := ovWorld(t, 31900, 31900)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
		ovBig(t, fx, 31900)
		code, out := fsPlace(t, fx, token, "fleet/big")
		fsWant(t, "place 16g copies 1 onto big", code, out, http.StatusOK, "")
	})
	t.Run("same target retry admitted", func(t *testing.T) {
		fx, token := ovWorld(t, 31900, 31900)
		ovCopies(t, fx, token, 2)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
		code, out := fsPlace(t, fx, token, "fleet/pi")
		fsWant(t, "place onto pi, where it is", code, out, http.StatusOK, "")
	})
}

// A size recorded but not yet published counts at the placement door.
func TestOverlapPlaceDoorRecordedUnpublished(t *testing.T) {
	fx, token := ovWorld(t, 64000, 64000)
	ovCopies(t, fx, token, 2)
	ctx := context.Background()
	key := apppolicy.Key(fx.sqid, "shop")
	code, out := ovPolicyPut(t, fx, token, `{"default_size":"12g"}`)
	fsWant(t, "12g", code, out, http.StatusOK, "")
	rev1, _, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	code, out = ovPolicyPut(t, fx, token, `{"default_size":"16g"}`)
	fsWant(t, "16g", code, out, http.StatusOK, "")
	// The publication undone: the bucket goes back to 12g.
	_, cur, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, key, rev1, cur); err != nil {
		t.Fatal(err)
	}
	ovBig(t, fx, 31900)
	code, out = fsPlace(t, fx, token, "fleet/big")
	fsWant(t, "place recorded 16g onto big", code, out, http.StatusConflict, fmt.Sprintf(ovC16, "16g", "bg-1", "12g"))
}

// A host-claim placement retried while its OpPlacing operation to the same
// target is pending is admitted, so the retry can finish; another target
// is judged.
func TestOverlapPlaceDoorPendingPlacing(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	// The policy is the claim incarnation's, as a host-claim console reads it.
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g", AppID: "app-1"})
	ovBig(t, fx, 31900)
	sizeFleet(t, fx, "other", fx.sqid, "ot-1")
	fsBeat(t, fx, "other", "ot-1", 31900, release.FleetSizesFloor, "none", "")
	ctx := context.Background()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	claimAppID(t, fx.st, acct.ID, "shop", "app-1")
	ovPendingPlacing(t, fx, "fleet/big")
	recs, err := placeRecords(ctx, fx.rel, nil, fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.HostClaim = true
	if ref := fx.srv.placementTargetRefusal(ctx, acct, "shop", "fleet/big", recs); ref != nil {
		t.Fatalf("retry of the pending placing to big = %d %s; want admitted", ref.Status, ref.Msg)
	}
	ref := fx.srv.placementTargetRefusal(ctx, acct, "shop", "fleet/other", recs)
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != fmt.Sprintf(ovC16, "16g", "ot-1", "12g") {
		t.Fatalf("place onto other with big pending = %+v; want PS-2-C16", ref)
	}
	fx.srv.cfg.HostClaim = false
	if ref := fx.srv.placementTargetRefusal(ctx, acct, "shop", "fleet/big", recs); ref == nil || ref.Msg != fmt.Sprintf(ovC16, "16g", "bg-1", "12g") {
		t.Fatalf("place onto big on a console without host claims = %+v; want PS-2-C16", ref)
	}
}

// Through the endpoint on a host-claim console: a placement retried while
// its OpPlacing operation is pending resumes that operation (the same ID)
// after the app reaches 16g at copies 2, though big's 31,900 MiB boxes
// would refuse the move as a new one; a move to another such fleet is
// refused.
func TestOverlapPlaceEndpointResumesPending(t *testing.T) {
	cx := newClaimCase(t)
	ctx := context.Background()
	sizeFleet(t, cx.consoleFixture, "big", "bab", "bg-1", "bg-2")
	sizeFleet(t, cx.consoleFixture, "other", "bab", "ot-1")
	place := func(target string) (int, string) {
		r := cx.apiReply(t, http.MethodPost, "/api/cli/apps/bab/titogo/place", `{"target":"`+target+`"}`)
		return r.Status, r.Body
	}
	code, out := place("fleet/big")
	var first struct {
		ID string `json:"operation_id"`
	}
	if code != http.StatusAccepted || json.Unmarshal([]byte(out), &first) != nil || first.ID == "" {
		t.Fatalf("first place = %d %s; want 202 with an operation", code, out)
	}
	a, err := hostops.ReadCanonicalAdmission(ctx, cx.srv.cfg.Releases, "bab", "titogo")
	if err != nil || a.Value.Op == nil || a.Value.Op.ID != first.ID {
		t.Fatalf("admission after the first place = %+v, %v; want op %s pending", a.Value.Op, err, first.ID)
	}
	cx.srv.consoleBuild = release.FleetSizesFloor
	for _, b := range []string{"bg-1", "bg-2"} {
		fsBeat(t, cx.consoleFixture, "big", b, 31900, release.FleetSizesFloor, "none", "")
	}
	fsBeat(t, cx.consoleFixture, "other", "ot-1", 31900, release.FleetSizesFloor, "none", "")
	if _, err := appconfig.SetCopies(ctx, cx.rel, "bab", "titogo", 2); err != nil {
		t.Fatal(err)
	}
	_, cur, _ := cx.rel.Get(ctx, apppolicy.Key("bab", "titogo"))
	p := apppolicy.Policy{V: 1, Account: "bab", App: "titogo", SignedAt: time.Now(), Revision: 1, AppID: a.Value.AppID, DefaultSize: "16g"}
	if _, err := apppolicy.PutIfMatchETag(ctx, cx.rel, cx.priv, p, cur); err != nil {
		t.Fatal(err)
	}
	code, out = place("fleet/other")
	fsWant(t, "place onto other", code, out, http.StatusConflict, fmt.Sprintf(ovC16, "16g", "ot-1", "12g"))
	code, out = place("fleet/big")
	var retry struct {
		ID string `json:"operation_id"`
	}
	if code != http.StatusAccepted || json.Unmarshal([]byte(out), &retry) != nil || retry.ID != first.ID {
		t.Fatalf("retry = %d %s; want 202 resuming %s", code, out, first.ID)
	}
}

// copiesGetFails is a bucket whose app config at key cannot be read by
// the copies read (copiesDefault) alone: the place door's other readers
// of the same object (the sealed-values check) read it first and would
// refuse before the overlap rule, so only the copies read is failed.
type copiesGetFails struct {
	release.Store
	key string
}

func (s copiesGetFails) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key && strings.Contains(string(debug.Stack()), ".copiesDefault") {
		return nil, "", errors.New("copies read failed")
	}
	return s.Store.Get(ctx, key)
}

// Through the endpoint on a host-claim console: with the copies manifest
// unreadable, a retry of the pending placement still resumes its
// operation, while a move to another fleet is the 503 unread answer.
func TestOverlapPlaceEndpointPendingCopiesUnread(t *testing.T) {
	cx := newClaimCase(t)
	ctx := context.Background()
	sizeFleet(t, cx.consoleFixture, "big", "bab", "bg-1", "bg-2")
	sizeFleet(t, cx.consoleFixture, "other", "bab", "ot-1")
	place := func(target string) (int, string) {
		r := cx.apiReply(t, http.MethodPost, "/api/cli/apps/bab/titogo/place", `{"target":"`+target+`"}`)
		return r.Status, r.Body
	}
	var first, retry struct {
		ID string `json:"operation_id"`
	}
	code, out := place("fleet/big")
	if code != http.StatusAccepted || json.Unmarshal([]byte(out), &first) != nil || first.ID == "" {
		t.Fatalf("first place = %d %s; want 202 with an operation", code, out)
	}
	a, err := hostops.ReadCanonicalAdmission(ctx, cx.srv.cfg.Releases, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	cx.srv.consoleBuild = release.FleetSizesFloor
	for _, b := range []string{"bg-1", "bg-2"} {
		fsBeat(t, cx.consoleFixture, "big", b, 31900, release.FleetSizesFloor, "none", "")
	}
	fsBeat(t, cx.consoleFixture, "other", "ot-1", 31900, release.FleetSizesFloor, "none", "")
	if _, err := appconfig.SetCopies(ctx, cx.rel, "bab", "titogo", 2); err != nil {
		t.Fatal(err)
	}
	_, cur, _ := cx.rel.Get(ctx, apppolicy.Key("bab", "titogo"))
	p := apppolicy.Policy{V: 1, Account: "bab", App: "titogo", SignedAt: time.Now(), Revision: 1, AppID: a.Value.AppID, DefaultSize: "16g"}
	if _, err := apppolicy.PutIfMatchETag(ctx, cx.rel, cx.priv, p, cur); err != nil {
		t.Fatal(err)
	}
	cx.srv.cfg.Releases = copiesGetFails{cx.srv.cfg.Releases, appconfig.Key("bab", "titogo")}
	code, out = place("fleet/other")
	fsWant(t, "place onto other, copies unread", code, out, http.StatusServiceUnavailable, fsUnread)
	code, out = place("fleet/big")
	if code != http.StatusAccepted || json.Unmarshal([]byte(out), &retry) != nil || retry.ID != first.ID {
		t.Fatalf("retry with copies unread = %d %s; want 202 resuming %s", code, out, first.ID)
	}
}

// admissionGetFails is a bucket whose admission objects cannot be read.
type admissionGetFails struct{ release.Store }

func (s admissionGetFails) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, "/admission.json") {
		return nil, "", errors.New("admission read failed")
	}
	return s.Store.Get(ctx, key)
}

// A pending-operation lookup that fails, for a move the rule refuses, is
// the retryable 503, never the resize advice; a move the rule admits does
// not ask it.
func TestOverlapPlaceDoorPendingLookupFails(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g", AppID: "app-1"})
	ovBig(t, fx, 31900)
	sizeFleet(t, fx, "roomy", fx.sqid, "rm-1")
	fsBeat(t, fx, "roomy", "rm-1", 64000, release.FleetSizesFloor, "none", "")
	ctx := context.Background()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	claimAppID(t, fx.st, acct.ID, "shop", "app-1")
	ovPendingPlacing(t, fx, "fleet/big")
	recs, err := placeRecords(ctx, fx.rel, nil, fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.HostClaim = true
	fx.srv.cfg.Releases = admissionGetFails{fx.rel}
	ref := fx.srv.placementTargetRefusal(ctx, acct, "shop", "fleet/big", recs)
	if ref == nil || ref.Status != http.StatusServiceUnavailable || ref.Msg != fsUnread {
		t.Fatalf("retry with the pending lookup failing = %+v; want 503 sizeUnreadMsg", ref)
	}
	if ref := fx.srv.placementTargetRefusal(ctx, acct, "shop", "fleet/roomy", recs); ref != nil {
		t.Fatalf("a move that fits with the pending lookup failing = %d %s; want admitted", ref.Status, ref.Msg)
	}
}

// ovPendingPlacing writes shop's admission (incarnation app-1) with a
// pending OpPlacing operation to target.
func ovPendingPlacing(t *testing.T, fx *consoleFixture, target string) {
	t.Helper()
	key, err := hostops.AdmissionKey(fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(hostops.AppAdmission{V: 1, AppID: "app-1", Revision: 1, Epoch: 1, State: "open",
		Registrations: map[string]hostops.Registration{}, Effects: map[string]hostops.Effect{},
		Op: &hostops.AppOperation{ID: "op-1", Kind: hostops.OpPlacing, AppID: "app-1", Phase: "draining", Intent: map[string]string{"source": "fleet/pi", "target": target}}})
	if _, err := fx.rel.Put(context.Background(), key, raw, ""); err != nil {
		t.Fatal(err)
	}
}

// Create adds no overlap gate: a create into copies 2 is refused by
// copiesCreateAtCopies at 12g and at 16g, and writes no record.
func TestOverlapCreateAtCopiesTwo(t *testing.T) {
	for _, size := range []string{"12g", "16g"} {
		t.Run(size, func(t *testing.T) {
			fx, token := ovWorld(t, 31900, 31900)
			ovCopies(t, fx, token, 2)
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: size})
			code, out := createShop(t, fx, token, `{"host":"new.example.com","channel":"edge"}`)
			fsWant(t, "create at "+size, code, out, http.StatusConflict, copiesCreateAtCopies)
			if _, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "shop", "new.example.com")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused create wrote a record: %v", err)
			}
		})
	}
}

// floorBarrierProbe is a store that runs probe once, at the first read the
// place door's FleetSizesFloor barrier (appTargetFloorBarrier) makes: after
// the overlap check, before the claim operation's Start.
type floorBarrierProbe struct {
	release.Store
	once  *sync.Once
	probe func()
}

func (s floorBarrierProbe) at() {
	if strings.Contains(string(debug.Stack()), ".appTargetFloorBarrier") {
		s.once.Do(s.probe)
	}
}

func (s floorBarrierProbe) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.at()
	return s.Store.Get(ctx, key)
}

func (s floorBarrierProbe) List(ctx context.Context, prefix string) ([]string, error) {
	s.at()
	return s.Store.List(ctx, prefix)
}

// ovClaimBig is the claim case's titogo at copies 2 under a published
// policy of size (its incarnation's), with fleet big (bg-1, bg-2) at
// 31,900 MiB at the fleet-sizes floor.
func ovClaimBig(t *testing.T, cx *claimCase, size string) {
	t.Helper()
	ctx := context.Background()
	sizeFleet(t, cx.consoleFixture, "big", "bab", "bg-1", "bg-2")
	cx.srv.consoleBuild = release.FleetSizesFloor
	for _, b := range []string{"bg-1", "bg-2"} {
		fsBeat(t, cx.consoleFixture, "big", b, 31900, release.FleetSizesFloor, "none", "")
	}
	if _, err := appconfig.SetCopies(ctx, cx.rel, "bab", "titogo", 2); err != nil {
		t.Fatal(err)
	}
	ovClaimPolicy(t, cx, size)
}

// ovClaimPolicy publishes titogo's policy at size directly, for its
// claim incarnation.
func ovClaimPolicy(t *testing.T, cx *claimCase, size string) {
	t.Helper()
	ctx := context.Background()
	appID, err := cx.st.ClaimAppID(OpsAccountID, "titogo")
	if err != nil {
		t.Fatal(err)
	}
	rev := uint64(1)
	if old, _, _ := apppolicy.Get(ctx, cx.rel, cx.pub, "bab", "titogo", time.Now()); old != nil {
		rev = old.Revision + 1
	}
	_, cur, _ := cx.rel.Get(ctx, apppolicy.Key("bab", "titogo"))
	p := apppolicy.Policy{V: 1, Account: "bab", App: "titogo", SignedAt: time.Now(), Revision: rev, AppID: appID, DefaultSize: size}
	if _, err := apppolicy.PutIfMatchETag(ctx, cx.rel, cx.priv, p, cur); err != nil {
		t.Fatal(err)
	}
}

// Final review finding 1: on a host-claim console the place door holds
// the app's name lock and replicaFloorMu from its size checks through the
// claim operation's Start, so a policy PUT raising titogo to 16g cannot
// land between the 12g check against big's 31,900 MiB boxes and the
// operation's reservation: it waits, and then meets the reserved move.
func TestOverlapHostClaimPlaceHoldsLocksThroughStart(t *testing.T) {
	cx := newClaimCase(t)
	claimPolicyLease(cx)
	ovClaimBig(t, cx, "12g")
	ctx := context.Background()
	_, etag, err := cx.rel.Get(ctx, apppolicy.Key("bab", "titogo"))
	if err != nil {
		t.Fatal(err)
	}
	reached := make(chan struct{}, 1)
	cx.srv.policyAfterBase = func(string, string) {
		select {
		case reached <- struct{}{}:
		default:
		}
	}
	type putResult struct {
		code int
		out  string
	}
	put := make(chan putResult, 1)
	probed := false
	cx.srv.cfg.Releases = floorBarrierProbe{Store: cx.srv.cfg.Releases, once: new(sync.Once), probe: func() {
		probed = true
		if mu := cx.st.AppPolicyLock(OpsAccountID, "titogo"); mu.TryLock() {
			mu.Unlock()
			t.Error("titogo's name lock is free between the overlap check and Start")
		}
		if cx.srv.replicaFloorMu.TryLock() {
			cx.srv.replicaFloorMu.Unlock()
			t.Error("replicaFloorMu is free between the overlap check and Start")
		}
		go func() {
			code, _, out := claimPolicyReq(t, cx, http.MethodPut, `{"default_size":"16g"}`, policyIfMatch(etag))
			put <- putResult{code, out}
		}()
		select {
		case <-reached:
			t.Error("a policy PUT read its base between the place door's overlap check and Start")
		case <-time.After(500 * time.Millisecond):
		}
	}}
	r := cx.apiReply(t, http.MethodPost, "/api/cli/apps/bab/titogo/place", `{"target":"fleet/big"}`)
	if r.Status != http.StatusAccepted {
		t.Fatalf("place onto big at 12g = %d %s; want 202", r.Status, r.Body)
	}
	if !probed {
		t.Fatal("the place door's floor barrier read nothing")
	}
	got := <-put
	if got.code == http.StatusOK {
		t.Fatalf("PUT 16g after the move to big was reserved = 200 %s; want it refused", got.out)
	}
	if p, _, err := apppolicy.Get(ctx, cx.rel, cx.pub, "bab", "titogo", time.Now()); err != nil || p.DefaultSize != "12g" {
		t.Fatalf("published policy = %+v, %v; want 12g", p, err)
	}
}

// Final review finding 1, the bound exemption: a placement admitted only
// because an OpPlacing operation to the same target was pending must
// resume that very operation. If it has gone (a fresh admission would
// begin) or another has taken its place by Start, the door answers the
// retryable 503 sizeUnreadMsg, so the move is judged again, and begins
// nothing.
func TestOverlapHostClaimPendingExemptionBound(t *testing.T) {
	for _, tc := range []struct {
		name string
		swap func(op *hostops.AppOperation) *hostops.AppOperation
	}{
		{"the operation finished", func(*hostops.AppOperation) *hostops.AppOperation { return nil }},
		{"another operation", func(op *hostops.AppOperation) *hostops.AppOperation {
			other := *op
			other.ID = "op-other"
			return &other
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cx := newClaimCase(t)
			ctx := context.Background()
			ovClaimBig(t, cx, "12g")
			r := cx.apiReply(t, http.MethodPost, "/api/cli/apps/bab/titogo/place", `{"target":"fleet/big"}`)
			if r.Status != http.StatusAccepted {
				t.Fatalf("first place = %d %s; want 202", r.Status, r.Body)
			}
			ovClaimPolicy(t, cx, "16g")
			key, err := hostops.AdmissionKey("bab", "titogo")
			if err != nil {
				t.Fatal(err)
			}
			inner := cx.srv.cfg.Releases
			cx.srv.cfg.Releases = floorBarrierProbe{Store: inner, once: new(sync.Once), probe: func() {
				// The test's own write, past the typed control writer.
				body, etag, err := cx.rawStore.Get(ctx, key)
				if err != nil {
					t.Error(err)
					return
				}
				var a hostops.AppAdmission
				if err := json.Unmarshal(body, &a); err != nil || a.Op == nil {
					t.Errorf("admission %s: %v; want a pending op", body, err)
					return
				}
				a.Op = tc.swap(a.Op)
				raw, _ := json.Marshal(a)
				if _, err := cx.rawStore.Put(ctx, key, raw, etag); err != nil {
					t.Error(err)
				}
			}}
			r = cx.apiReply(t, http.MethodPost, "/api/cli/apps/bab/titogo/place", `{"target":"fleet/big"}`)
			fsWant(t, "retry after the pending operation changed", r.Status, r.Body, http.StatusServiceUnavailable, fsUnread)
			a, err := hostops.ReadCanonicalAdmission(ctx, inner, "bab", "titogo")
			if err != nil {
				t.Fatal(err)
			}
			if want := tc.swap(&hostops.AppOperation{ID: "op-other"}); (a.Value.Op == nil) != (want == nil) || (a.Value.Op != nil && a.Value.Op.ID != "op-other") {
				t.Fatalf("admission op after the refused retry = %+v; want it as the swap left it", a.Value.Op)
			}
		})
	}
}
