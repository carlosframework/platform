package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// #892, plan 2026-12-08 Task 2: the overlap rule at the policy door and
// the copies door. copiesWorld's shop (a on pi-1, b on pi-2), its boxes
// at the fleet-sizes floor; a 32 GiB box reports 31,900 MiB.

const (
	// PS-2-C16, verbatim from the deck. Args: size, box, largest size.
	ovC16 = "with more than one copy, a deploy starts the new build beside the old one, so size %s needs room for two copies on %s. choose %s or smaller, or set --copies 1 first"
	// PS-2-C17, verbatim from the deck. Args: size, box, largest size.
	ovC17 = "more than one copy means a deploy starts the new build beside the old one, so size %s needs room for two copies on %s. choose %s or smaller first"
)

// ovWorld is copiesWorld with pi-1 and pi-2 at the fleet-sizes floor,
// reporting mib1 and mib2 MiB, and the console at the floor.
func ovWorld(t *testing.T, mib1, mib2 int64) (*consoleFixture, string) {
	t.Helper()
	fx, token := copiesWorld(t)
	fx.srv.consoleBuild = release.FleetSizesFloor
	fx.srv.cfg.Key = fx.priv
	ovBeat(t, fx, "pi-1", mib1)
	ovBeat(t, fx, "pi-2", mib2)
	return fx, token
}

// ovBeat is box's pi heartbeat at the fleet-sizes floor with mib MiB.
func ovBeat(t *testing.T, fx *consoleFixture, box string, mib int64) {
	t.Helper()
	fsBeat(t, fx, "pi", box, mib, release.FleetSizesFloor, "none", "")
}

// ovSpare registers box on pi, active, reporting mib MiB.
func ovSpare(t *testing.T, fx *consoleFixture, box string, mib int64) {
	t.Helper()
	reg := openTestReg(t, fx)
	defer reg.Close()
	registerFleetBox(t, reg, "pi", box)
	ovBeat(t, fx, box, mib)
}

// ovPolicyPut is a policy PUT on shop against the bucket's current
// object (If-None-Match: * when there is none).
func ovPolicyPut(t *testing.T, fx *consoleFixture, token, body string) (int, string) {
	t.Helper()
	hdr := policyCreate
	if _, etag, err := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, "shop")); err == nil {
		hdr = policyIfMatch(etag)
	}
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, body, hdr)
	return code, out
}

func ovCopies(t *testing.T, fx *consoleFixture, token string, n int) {
	t.Helper()
	if code, out := copiesPut(t, fx, token, fmt.Sprintf(`{"copies":%d}`, n)); code != http.StatusOK {
		t.Fatalf("copies %d = %d %s", n, code, out)
	}
}

func TestOverlapPolicyDoorRefusesRaise(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	for _, size := range []string{"16g", "24g"} {
		code, out := ovPolicyPut(t, fx, token, `{"default_size":"`+size+`"}`)
		fsWant(t, size+" at copies 2", code, out, http.StatusConflict, fmt.Sprintf(ovC16, size, "pi-1", "12g"))
	}
	code, out := ovPolicyPut(t, fx, token, `{"default_size":"12g"}`)
	fsWant(t, "12g at copies 2", code, out, http.StatusOK, "")
}

func TestOverlapPolicyDoorDefaultAndOverride(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	code, out := ovPolicyPut(t, fx, token, `{"default_size":"4g","size":{"host":"a.example.com","value":"16g"}}`)
	fsWant(t, "default 4g with a at 16g", code, out, http.StatusConflict, fmt.Sprintf(ovC16, "16g", "pi-1", "12g"))
}

func TestOverlapPolicyDoorLowerPasses(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "24g"})
	for _, size := range []string{"16g", "12g"} {
		code, out := ovPolicyPut(t, fx, token, `{"default_size":"`+size+`"}`)
		fsWant(t, "lower to "+size, code, out, http.StatusOK, "")
	}
}

func TestOverlapPolicyDoorClearOverride(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	a := shopRec(t, fx, "a.example.com")
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g", Sizes: map[string]apppolicy.SizeOverride{a.Host: {Size: "4g", CreatedAt: a.CreatedAt}}})
	code, out := ovPolicyPut(t, fx, token, `{"size":{"host":"a.example.com","value":"default"}}`)
	fsWant(t, "clearing a's 4g under a 16g default", code, out, http.StatusConflict, fmt.Sprintf(ovC16, "16g", "pi-1", "12g"))
}

// Clearing an override that exposes a larger fleet-size default takes
// the fleet-size branch (and so replicaFloorMu); one that exposes a
// smaller default, or a shared one, does not.
func TestOverlapClearedOverrideChecksFleetSize(t *testing.T) {
	at := time.Unix(1, 0)
	clear := policyPutReq{Size: &policySizeReq{Host: "a.example.com", Value: policySizeValueDefault}}
	for _, tc := range []struct {
		def, override string
		want          bool
	}{
		{"16g", "4g", true},
		{"16g", "xlarge", true},
		{"4g", "16g", false},
		{"xlarge", "small", false},
	} {
		old := apppolicy.Policy{DefaultSize: tc.def, Sizes: map[string]apppolicy.SizeOverride{"a.example.com": {Size: tc.override, CreatedAt: at}}}
		next := apppolicy.Policy{DefaultSize: tc.def}
		if got := policyChecksFleetSize(old, next, clear); got != tc.want {
			t.Errorf("clear %s under %s: fleet size checked %t, want %t", tc.override, tc.def, got, tc.want)
		}
		// A stale override (its instance recreated) was not the size, so
		// clearing it raises nothing.
		stale := clear
		stale.clearedStale = true
		if policyChecksFleetSize(old, next, stale) {
			t.Errorf("clear a stale %s under %s: fleet size checked", tc.override, tc.def)
		}
	}
}

// Review round 1, finding 1: clearing a stale override under a fleet-size
// default changes no instance's size, so it passes even where the generic
// room check would refuse that default; clearing a current one is judged.
func TestOverlapPolicyDoorClearStaleOverride(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current bool
		code    int
		want    string
	}{
		{"stale", false, http.StatusOK, ""},
		{"current", true, http.StatusConflict, "16g leaves too little memory on pi-2. choose a smaller size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// pi-2's 16,000 MiB cannot hold 16g even once.
			fx, token := ovWorld(t, 31900, 16000)
			a := shopRec(t, fx, "a.example.com")
			at := time.Unix(1, 0).UTC()
			if tc.current {
				at = a.CreatedAt
			}
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g", Sizes: map[string]apppolicy.SizeOverride{a.Host: {Size: "4g", CreatedAt: at}}})
			code, out := ovPolicyPut(t, fx, token, `{"size":{"host":"a.example.com","value":"default"}}`)
			fsWant(t, "clearing a "+tc.name+" 4g under 16g", code, out, tc.code, tc.want)
		})
	}
}

// policyGetCounter counts GETs of one app's policy object.
type policyGetCounter struct {
	release.Store
	key  string
	mu   sync.Mutex
	gets int
}

func (s *policyGetCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		s.mu.Lock()
		s.gets++
		s.mu.Unlock()
	}
	return s.Store.Get(ctx, key)
}

// Review round 1, finding 2: the copies door sizes and judges every
// instance on one read of the policy object, the readPolicyBase behind
// appFleetSizeAnswerOf's memo, so eligibility and the overlap rule see one
// revision: a raise reads it once, at 16g as at xlarge.
func TestOverlapCopiesDoorReadsPolicyOnce(t *testing.T) {
	gets := func(size string) int {
		fx, token := ovWorld(t, 64000, 64000)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: size})
		counter := &policyGetCounter{Store: fx.srv.cfg.Releases, key: apppolicy.Key(fx.sqid, "shop")}
		fx.srv.cfg.Releases = counter
		ovCopies(t, fx, token, 2)
		return counter.gets
	}
	for _, size := range []string{"xlarge", "16g"} {
		if n := gets(size); n != 1 {
			t.Errorf("policy GETs on a copies raise at %s: %d; want 1", size, n)
		}
	}
}

// statusListFails is a store whose listing of box status reports fails.
type statusListFails struct{ release.Store }

func (s statusListFails) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, "status/") {
		return nil, errors.New("listing failed")
	}
	return s.Store.List(ctx, prefix)
}

// Review round 1, finding 3: a box read that fails is 503 at the policy
// door's fleet-size branch, not the shared-placement refusal.
func TestOverlapPolicyCheckReadError(t *testing.T) {
	fx, acct := sizeFx(t)
	fleetSizesConsole(fx)
	fx.srv.cfg.Releases = statusListFails{fx.srv.cfg.Releases}
	recs := []provision.Record{{Host: shopHost, App: "shop", Account: fx.sqid, Region: "ie"}}
	ov := &policyOverlap{app: "shop", next: apppolicy.Policy{DefaultSize: "16g"}}
	_, ref := fx.srv.sizeCapacityCheck(context.Background(), acct, recs, overlapSize(t, "16g"), nil, "", ov)
	wantFleetRefusal(t, "16g over a failed box read", ref, http.StatusServiceUnavailable, sizeUnreadMsg)
}

func TestOverlapPolicyDoorUnrelatedEdits(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
	code, out := ovPolicyPut(t, fx, token, `{"egress_allow":["10.0.5.20"]}`)
	fsWant(t, "egress only at 16g", code, out, http.StatusOK, "")
	code, out = ovPolicyPut(t, fx, token, `{"size":{"host":"a.example.com","value":"4g"}}`)
	fsWant(t, "a new 4g override at 16g", code, out, http.StatusOK, "")
}

func TestOverlapPolicyDoorCopiesOne(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	code, out := ovPolicyPut(t, fx, token, `{"default_size":"16g"}`)
	fsWant(t, "16g at copies 1", code, out, http.StatusOK, "")
}

func TestOverlapPolicyDoorLargeBoxes(t *testing.T) {
	fx, token := ovWorld(t, 64000, 64000)
	ovCopies(t, fx, token, 2)
	code, out := ovPolicyPut(t, fx, token, `{"default_size":"24g"}`)
	fsWant(t, "24g on 64,000 MiB", code, out, http.StatusOK, "")
	code, out = ovPolicyPut(t, fx, token, `{"default_size":"32g"}`)
	fsWant(t, "32g on 64,000 MiB", code, out, http.StatusConflict, fmt.Sprintf(ovC16, "32g", "pi-1", "24g"))
}

// 32g does not fit a 32 GiB box even once (PS-2-C01), but the overlap
// rule runs first, so the refusal names the size that does fit.
func TestOverlapPolicyDoorNamesLargestNotRoom(t *testing.T) {
	fx, token := ovWorld(t, 31900, 31900)
	ovCopies(t, fx, token, 2)
	code, out := ovPolicyPut(t, fx, token, `{"default_size":"32g"}`)
	fsWant(t, "32g on 31,900 MiB", code, out, http.StatusConflict, fmt.Sprintf(ovC16, "32g", "pi-1", "12g"))
}

func TestOverlapPolicyDoorMixedFleet(t *testing.T) {
	fx, token := ovWorld(t, 64000, 31900)
	ovCopies(t, fx, token, 2)
	code, out := ovPolicyPut(t, fx, token, `{"default_size":"16g"}`)
	fsWant(t, "16g on a mixed fleet", code, out, http.StatusConflict, fmt.Sprintf(ovC16, "16g", "pi-2", "12g"))
}

func TestOverlapCopiesDoorRaise(t *testing.T) {
	t.Run("raise refused", func(t *testing.T) {
		fx, token := ovWorld(t, 31900, 31900)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
		code, out := copiesPut(t, fx, token, `{"copies":2}`)
		fsWant(t, "copies 1 to 2 at 16g", code, out, http.StatusConflict, fmt.Sprintf(ovC17, "16g", "pi-1", "12g"))
	})
	t.Run("keep and lower admitted", func(t *testing.T) {
		fx, token := ovWorld(t, 31900, 31900)
		ovCopies(t, fx, token, 2)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
		ovCopies(t, fx, token, 2)
		ovCopies(t, fx, token, 1)
	})
}

func TestOverlapCopiesDoorDrainingBox(t *testing.T) {
	fx, token := ovWorld(t, 64000, 64000)
	ovSpare(t, fx, "pi-3", 31900)
	reg := openTestReg(t, fx)
	if _, err := reg.SetFleetBoxDraining("pi", "pi-3", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
	ovCopies(t, fx, token, 2)
}

func TestOverlapCopiesDoorNewSpare(t *testing.T) {
	fx, token := ovWorld(t, 64000, 64000)
	ovSpare(t, fx, "pi-3", 31900)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
	code, out := copiesPut(t, fx, token, `{"copies":2}`)
	fsWant(t, "copies 2 at 16g with a 31,900 MiB spare", code, out, http.StatusConflict, fmt.Sprintf(ovC17, "16g", "pi-3", "12g"))
}

// A size recorded but not yet published, and one published but not yet
// lowered in the record, both count at the copies door.
func TestOverlapCopiesDoorRecordedOrPublished(t *testing.T) {
	for _, tc := range []struct{ name, published, recorded string }{
		{"recorded 16g, published 12g", "12g", "16g"},
		{"published 16g, recorded 12g", "16g", "12g"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token := ovWorld(t, 31900, 31900)
			ctx := context.Background()
			key := apppolicy.Key(fx.sqid, "shop")
			code, out := ovPolicyPut(t, fx, token, `{"default_size":"`+tc.published+`"}`)
			fsWant(t, tc.published, code, out, http.StatusOK, "")
			rev1, _, err := fx.rel.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			code, out = ovPolicyPut(t, fx, token, `{"default_size":"`+tc.recorded+`"}`)
			fsWant(t, tc.recorded, code, out, http.StatusOK, "")
			// The publication undone: the bucket goes back to revision 1.
			_, cur, err := fx.rel.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.rel.Put(ctx, key, rev1, cur); err != nil {
				t.Fatal(err)
			}
			code, out = copiesPut(t, fx, token, `{"copies":2}`)
			fsWant(t, "copies 2", code, out, http.StatusConflict, fmt.Sprintf(ovC17, "16g", "pi-1", "12g"))
		})
	}
}

// A size raise and a copies raise racing: whichever is second is refused.
func TestOverlapSizeAndCopiesRace(t *testing.T) {
	type result struct {
		code int
		out  string
	}
	t.Run("size first", func(t *testing.T) {
		fx, token := ovWorld(t, 31900, 31900)
		ran := false
		copiesDone := make(chan result, 1)
		fx.srv.replicaFloorHooks.sizeLocked = func() {
			if ran {
				return
			}
			ran = true
			// The policy door holds the name lock and replicaFloorMu, its
			// 16g judged at copies 1: the copies door waits for it.
			waiting := make(chan struct{})
			var once sync.Once
			fx.st.setAppNameWaiting(func(int64, string) { once.Do(func() { close(waiting) }) })
			go func() { c, o := copiesPut(t, fx, token, `{"copies":2}`); copiesDone <- result{c, o} }()
			<-waiting
		}
		code, out := ovPolicyPut(t, fx, token, `{"default_size":"16g"}`)
		fsWant(t, "16g at copies 1", code, out, http.StatusOK, "")
		if !ran {
			t.Fatal("the policy door never took replicaFloorMu")
		}
		r := <-copiesDone
		fsWant(t, "copies 2 after 16g", r.code, r.out, http.StatusConflict, fmt.Sprintf(ovC17, "16g", "pi-1", "12g"))
		if n := rfCopies(t, fx); n != 1 {
			t.Fatalf("copies %d; want 1", n)
		}
	})
	t.Run("copies first", func(t *testing.T) {
		fx, token := ovWorld(t, 31900, 31900)
		ran := false
		putDone := make(chan result, 1)
		fx.srv.replicaFloorHooks.copiesBeforeLock = func() {
			if ran {
				return
			}
			ran = true
			// The copies door holds the app's name lock: the policy door
			// waits for it.
			reached := make(chan struct{})
			fx.srv.policyBeforeLock = func(string, string) { close(reached) }
			go func() { c, o := ovPolicyPut(t, fx, token, `{"default_size":"16g"}`); putDone <- result{c, o} }()
			<-reached
		}
		ovCopies(t, fx, token, 2)
		if !ran {
			t.Fatal("the copies door never reached replicaFloorMu")
		}
		r := <-putDone
		fsWant(t, "16g after copies 2", r.code, r.out, http.StatusConflict, fmt.Sprintf(ovC16, "16g", "pi-1", "12g"))
	})
}

// The copies door's published policy, from the one memoized read, is
// judged as apppolicy.Get judges it: an object that does not verify is
// copiesUnread (503), as before.
func TestOverlapCopiesDoorUnverifiablePolicy(t *testing.T) {
	fx, token := ovWorld(t, 64000, 64000)
	if _, err := fx.rel.Put(context.Background(), apppolicy.Key(fx.sqid, "shop"), []byte(`{"payload":"x","sig":"y"}`), ""); err != nil {
		t.Fatal(err)
	}
	code, out := copiesPut(t, fx, token, `{"copies":2}`)
	fsWant(t, "copies 2 over an unverifiable policy", code, out, http.StatusServiceUnavailable, copiesUnread)
}
