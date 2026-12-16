package console

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// These witnesses keep plans off: the account lock must protect the key
// even on deployments where there is no cap to enforce.
func fskCreateFixture(t *testing.T) (*consoleFixture, string) {
	t.Helper()
	fx, token, _ := fskFixture(t, "code-fsk-create-race")
	fskPlaceShop(t, fx, token, "home")
	enableInstances(t, fx, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Channel: "stable"})
	if fx.srv.cfg.PlanCatalog != nil {
		t.Fatal("witness requires plans off")
	}
	pub, _ := fskKey(t)
	fskRegister(t, fx, token, pub)
	return fx, token
}

type fskResponse struct {
	status int
	body   string
}

func fskAsyncCreate(t *testing.T, fx *consoleFixture, token string) <-chan fskResponse {
	t.Helper()
	done := make(chan fskResponse, 1)
	go func() {
		status, _, body := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "shop"), token, `{"host":"`+ltOne+`"}`)
		done <- fskResponse{status, body}
	}()
	return done
}

func fskAsyncReplace(t *testing.T, fx *consoleFixture, token, pub string) <-chan fskResponse {
	t.Helper()
	done := make(chan fskResponse, 1)
	go func() {
		status, _, body := rawReq(t, http.MethodPut, fskURL(fx, fx.sqid, "home"), token, `{"pubkey":"`+pub+`"}`)
		done <- fskResponse{status, body}
	}()
	return done
}

func parkFleetKey(t *testing.T) *pauseGate {
	t.Helper()
	p := newPauseGate()
	var once sync.Once
	h := func(stage string) {
		if stage == "after-membership-check" {
			once.Do(func() {
				close(p.entered)
				<-p.release
			})
		}
	}
	fleetKeyHook.Store(&h)
	t.Cleanup(func() {
		fleetKeyHook.Store(nil)
		p.open()
	})
	return p
}

func TestCreateParkedAfterItsRecordWriteBlocksReplacement(t *testing.T) {
	fx, token := fskCreateFixture(t)
	held, resume := parkCreate(t, instanceCreateAfterRecordWrite, ltOne)
	create := fskAsyncCreate(t, fx, token)
	await(t, held, "create's record write")
	pubB, _ := fskKey(t)
	replace := fskAsyncReplace(t, fx, token, pubB)
	waitForWaiter(t, &fx.srv.acctLocks, fx.sqid)
	close(resume)
	if got := await(t, create, "create response"); got.status != http.StatusCreated {
		t.Fatalf("create = %+v", got)
	}
	if got := await(t, replace, "replacement refusal"); got.status != http.StatusConflict || ltErr(got.body) != fskInstanceRefusal("shop") {
		t.Fatalf("replacement = %+v, want 409 naming shop", got)
	}
}

func TestReplacementParkedAfterItsCheckBlocksCreate(t *testing.T) {
	fx, token := fskCreateFixture(t)
	pubB, fpB := fskKey(t)
	p := parkFleetKey(t)
	replace := fskAsyncReplace(t, fx, token, pubB)
	await(t, p.entered, "replacement's membership check")
	var recordWritten atomic.Bool
	var keyAtWrite atomic.Value
	h := func(stage, host string) {
		if stage == instanceCreateAfterRecordWrite && host == ltOne {
			keyAtWrite.Store(fskFleetRow(t, fx, "home").SecretsKeyFP)
			recordWritten.Store(true)
		}
	}
	instanceCreateHook.Store(&h)
	t.Cleanup(func() { instanceCreateHook.Store(nil) })
	create := fskAsyncCreate(t, fx, token)
	waitForWaiter(t, &fx.srv.acctLocks, fx.sqid)
	if recordWritten.Load() {
		t.Fatal("create reached its record write while replacement was parked")
	}
	if raw, _ := rawOf(t, fx.rel, "shop", ltOne); raw != nil {
		t.Fatal("record exists while replacement is parked")
	}
	p.open()
	if got := await(t, replace, "replacement commit"); got.status != http.StatusOK {
		t.Fatalf("replacement = %+v", got)
	}
	if got := await(t, create, "create after replacement"); got.status != http.StatusCreated {
		t.Fatalf("create = %+v", got)
	}
	if !recordWritten.Load() || keyAtWrite.Load() != fpB {
		t.Fatalf("key at record write = %v, want B (%s)", keyAtWrite.Load(), fpB)
	}
}

func TestReplacementParkedAfterItsCheckBlocksRecovery(t *testing.T) {
	l := newLtOn(t)
	fx := l.fx
	fx.srv.cfg.SecretsPub, _ = mustTestSecretsKey()
	if fx.srv.cfg.PlanCatalog != nil {
		t.Fatal("witness requires plans off")
	}
	if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "home", "bucket": "home-data"}, l.operator); status != http.StatusOK {
		t.Fatalf("create fleet = %d %v", status, body)
	}
	if status, body := postJSON(t, placeURL(fx, "shop"), map[string]string{"target": "fleet/home"}, l.operator); status != http.StatusOK {
		t.Fatalf("place shop = %d %v", status, body)
	}
	pubA, _ := fskKey(t)
	pubB, fpB := fskKey(t)
	fskRegister(t, fx, l.operator, pubA)
	a := l.pendingCreate(t, ltOne, "record")
	if raw, _ := rawOf(t, fx.rel, "shop", ltOne); raw != nil {
		t.Fatal("pending allocation already has a record")
	}
	p := parkFleetKey(t)
	replace := fskAsyncReplace(t, fx, l.operator, pubB)
	await(t, p.entered, "replacement's membership check")
	var keyAtWrite atomic.Value
	l.bucket.setAfter(func(op, key string, err error) {
		if op == "put" && key == recKey("shop", ltOne) && err == nil {
			keyAtWrite.Store(fskFleetRow(t, fx, "home").SecretsKeyFP)
		}
	})
	done := make(chan error, 1)
	go func() { done <- fx.srv.recoverLifetimes(context.Background()) }()
	waitForWaiter(t, &fx.srv.acctLocks, fx.sqid)
	if raw, _ := rawOf(t, fx.rel, "shop", ltOne); raw != nil {
		t.Fatal("recovery wrote a record while replacement was parked")
	}
	p.open()
	if got := await(t, replace, "replacement commit"); got.status != http.StatusOK {
		t.Fatalf("replacement = %+v", got)
	}
	if err := await(t, done, "allocation recovery"); err != nil {
		t.Fatal(err)
	}
	oneAlloc(t, fx.st, ltOne, lifetimeCommitted)
	requireServing(t, fx.rel, "shop", ltOne, 1, a.OpID)
	if keyAtWrite.Load() != fpB {
		t.Fatalf("key at recovery's record write = %v, want B (%s)", keyAtWrite.Load(), fpB)
	}
}

func TestPurgeRecoveryWritesNoRecord(t *testing.T) {
	for _, step := range []string{"slot", "record"} {
		t.Run(step, func(t *testing.T) {
			l := newLtOn(t)
			l.pendingCreate(t, ltOne, step)
			trashShop(t, l)
			allocs, err := l.fx.st.PendingLifetimesForApp(l.fx.sqid, "shop")
			if err != nil || len(allocs) != 1 {
				t.Fatalf("pending allocations = %+v, %v", allocs, err)
			}
			var recordPuts atomic.Int32
			l.bucket.setHook(func(op, key string) error {
				if op == "put" && key == recKey("shop", ltOne) {
					recordPuts.Add(1)
				}
				return nil
			})
			ctx := onCtx(t, l.fx.srv)
			if err := l.fx.srv.withAppHost(l.fx.sqid, "shop", ltOne, func() error {
				return l.fx.srv.purgeHostLocked(ctx, testSigninHold(l.fx.srv), l.fx.sqid, "shop", ltOne, allocs, nil)
			}); err != nil {
				t.Fatal(err)
			}
			if recordPuts.Load() != 0 {
				t.Fatalf("purge recovery attempted %d record writes", recordPuts.Load())
			}
			if raw, _ := rawOf(t, l.fx.rel, "shop", ltOne); raw != nil {
				t.Fatal("purge recovery left a record")
			}
			oneAlloc(t, l.fx.st, ltOne, lifetimeVoid)
		})
	}
}
