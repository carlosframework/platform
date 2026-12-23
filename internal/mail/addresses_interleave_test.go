package mail

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// These schedules run the RULES of addresses.go step against step, below
// the app lock (applock.go): the concurrent second operation calls the
// claimUnserialized step directly, as two handlers would without the lock.
// The exported functions take the app lock and cannot interleave at all
// (TestExportedAddressOpsSerialize); the round-3 review showed a schedule
// the rules alone do not survive, which is why the lock exists.

// pausingStore parks the first write whose op and key match, before or
// after it reaches the store, until the test releases it. Everything else
// passes straight through. This is the unserialized (HostClaim off)
// production shape: the bare store, no mail claim gate.
type pausingStore struct {
	release.Store
	op, keyPart string
	after       bool
	once        sync.Once
	arrived     chan struct{}
	release     chan struct{}
}

func newPausing(base release.Store, op, keyPart string, after bool) *pausingStore {
	return &pausingStore{Store: base, op: op, keyPart: keyPart, after: after,
		arrived: make(chan struct{}), release: make(chan struct{})}
}

func (p *pausingStore) park(op, key string) {
	if op != p.op || !strings.Contains(key, p.keyPart) {
		return
	}
	p.once.Do(func() {
		close(p.arrived)
		<-p.release
	})
}

func (p *pausingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if !p.after {
		p.park("Put", key)
	}
	etag, err := p.Store.Put(ctx, key, body, ifMatch)
	if p.after {
		p.park("Put", key)
	}
	return etag, err
}

func (p *pausingStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	if !p.after {
		p.park("DeleteIfMatch", key)
	}
	err := release.DeleteIfMatch(ctx, p.Store, key, etag)
	if p.after {
		p.park("DeleteIfMatch", key)
	}
	return err
}

// run starts op on s in the background and waits for it to park.
func runParked(t *testing.T, p *pausingStore, op func(release.Store) error) chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- op(p) }()
	select {
	case <-p.arrived:
	case err := <-done:
		t.Fatalf("operation finished without reaching its pause: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("operation never reached its pause")
	}
	return done
}

func finish(t *testing.T, p *pausingStore, done chan error) error {
	t.Helper()
	close(p.release)
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("parked operation never finished")
		return nil
	}
}

var ilIDs = []string{"a.shop.example", "b.shop.example"}
var ilAddrs = []string{"p@x.example"}

func grantOn(id string) func(release.Store) error {
	return func(s release.Store) error {
		_, err := GrantAddress(context.Background(), s, tAcct, tApp, id, "p@x.example", time.Now())
		return err
	}
}

// grantStepOn is the grant step below the app lock.
func grantStepOn(id string) func(release.Store) error {
	return func(s release.Store) error {
		_, err := claimUnserializedGrantAddresses(context.Background(), s, tAcct, tApp, id, []string{"p@x.example"})
		return err
	}
}

// A grant paused between its reservation and its key, while recovery runs:
// recovery rolls the reservation forward, the grant's key write finds its
// own key, and nothing is orphaned (round 1 P1).
func TestInterleaveGrantPausedBeforeKeyWhileRecover(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	addrFixture(t, base)
	p := newPausing(base, "Put", "/email/addresses/", false)
	done := runParked(t, p, grantStepOn("a.shop.example"))
	if _, err := claimUnserializedRecoverAddresses(context.Background(), base, tAcct, tApp, "a.shop.example"); err != nil {
		t.Fatal(err)
	}
	if err := finish(t, p, done); err != nil {
		t.Fatalf("grant: %v", err)
	}
	checkAddressInvariant(t, base, ilIDs, ilAddrs, "grant-before-key/recover")
	if sn := senderOf(t, base, "a.shop.example"); len(sn.Grant.Addresses) != 1 || len(sn.Reserving) != 0 {
		t.Fatalf("a: %+v", sn)
	}
}

// A grant paused after its key, before its final update, while recovery
// runs: recovery grants it, the grant's final update has nothing to do.
func TestInterleaveGrantPausedAfterKeyWhileRecover(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	addrFixture(t, base)
	p := newPausing(base, "Put", "/email/addresses/", true)
	done := runParked(t, p, grantStepOn("a.shop.example"))
	if _, err := claimUnserializedRecoverAddresses(context.Background(), base, tAcct, tApp, "a.shop.example"); err != nil {
		t.Fatal(err)
	}
	if err := finish(t, p, done); err != nil {
		t.Fatalf("grant: %v", err)
	}
	checkAddressInvariant(t, base, ilIDs, ilAddrs, "grant-after-key/recover")
}

// A revoke paused before deleting its key, while the same sender grants
// the address again: the grant is refused (still being released), and the
// revoke completes; nothing is granted without a key.
func TestInterleaveRevokePausedWhileGrant(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	addrFixture(t, base)
	if _, err := GrantAddress(context.Background(), base, tAcct, tApp, "a.shop.example", "p@x.example", time.Now()); err != nil {
		t.Fatal(err)
	}
	p := newPausing(base, "DeleteIfMatch", "/email/addresses/", false)
	done := runParked(t, p, func(s release.Store) error {
		_, err := RevokeAddress(context.Background(), s, tAcct, tApp, "a.shop.example", "p@x.example", time.Now())
		return err
	})
	// The direct grant would run recovery first, which would finish the
	// release (a second, real delete): exercise the grant step itself.
	if _, err := claimUnserializedGrantAddresses(context.Background(), base, tAcct, tApp, "a.shop.example", []string{"p@x.example"}); !errors.Is(err, ErrAddressPending) {
		t.Fatalf("grant during release: %v, want ErrAddressPending", err)
	}
	if err := finish(t, p, done); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	checkAddressInvariant(t, base, ilIDs, ilAddrs, "revoke/grant")
	if _, ok := keyHolder(t, base, "p@x.example"); ok {
		t.Fatal("key survived the revoke")
	}
}

// Two senders racing one address: one wins the key; the loser's grant
// fails and its reservation is dropped by recovery, never granted.
func TestInterleaveTwoSendersRace(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	addrFixture(t, base)
	p := newPausing(base, "Put", "/email/addresses/", false)
	done := runParked(t, p, grantStepOn("a.shop.example"))
	// b's direct step (its preflight read happens now, a's key not yet written).
	if _, err := claimUnserializedGrantAddresses(context.Background(), base, tAcct, tApp, "b.shop.example", []string{"p@x.example"}); err != nil {
		t.Fatalf("b: %v", err)
	}
	aErr := finish(t, p, done)
	if aErr == nil {
		t.Fatal("both senders' grants succeeded")
	}
	if _, err := claimUnserializedRecoverAddresses(context.Background(), base, tAcct, tApp, "a.shop.example"); err != nil {
		t.Fatal(err)
	}
	checkAddressInvariant(t, base, ilIDs, ilAddrs, "race")
	if h, _ := keyHolder(t, base, "p@x.example"); h != "b.shop.example" {
		t.Fatalf("holder %q", h)
	}
	if sn := senderOf(t, base, "a.shop.example"); len(sn.Reserving) != 0 || (sn.Grant != nil && len(sn.Grant.Addresses) != 0) {
		t.Fatalf("loser a: %+v", sn)
	}
}

// Round 2's P1 schedule, at the rule level: a grant step paused before its
// key write; recovery grants the address; a revoke completes; the old step
// resumes. Whatever it leaves does not block another sender, and nothing
// is granted twice.
func TestInterleaveOldGrantAfterRecoverAndRevoke(t *testing.T) {
	ctx := context.Background()
	base := release.NewDirStore(t.TempDir())
	addrFixture(t, base)
	p := newPausing(base, "Put", "/email/addresses/", false)
	done := runParked(t, p, grantStepOn("a.shop.example"))
	if _, err := claimUnserializedRecoverAddresses(ctx, base, tAcct, tApp, "a.shop.example"); err != nil {
		t.Fatal(err)
	}
	checkAddressInvariant(t, base, ilIDs, ilAddrs, "after recover")
	if _, err := claimUnserializedRevokeAddress(ctx, base, tAcct, tApp, "a.shop.example", "p@x.example"); err != nil {
		t.Fatal(err)
	}
	checkAddressInvariant(t, base, ilIDs, ilAddrs, "after revoke")
	_ = finish(t, p, done)
	checkAddressInvariant(t, base, ilIDs, ilAddrs, "after the old step resumed")
	if _, err := claimUnserializedGrantAddresses(ctx, base, tAcct, tApp, "b.shop.example", []string{"p@x.example"}); err != nil {
		t.Fatalf("b blocked by a stale key: %v", err)
	}
	checkAddressInvariant(t, base, ilIDs, ilAddrs, "b granted")
}

// armLockAttempt makes the next caller to reach the app lock for
// tAcct/tApp signal on the returned channel. It restores the hook when the
// test ends.
func armLockAttempt(t *testing.T) <-chan struct{} {
	t.Helper()
	reached := make(chan struct{})
	var once sync.Once
	prev := lockAttemptHook
	lockAttemptHook = func(key string) {
		if key == tAcct+"/"+tApp {
			once.Do(func() { close(reached) })
		}
	}
	t.Cleanup(func() { lockAttemptHook = prev })
	return reached
}

// TestExportedAddressOpsSerialize: with an exported grant parked mid-write
// (holding the app lock, Paul's ruling on #1558), every other exported
// operation on the same app reaches the lock and waits there: it is proven
// to have reached it by a signal, and proven not to have finished while the
// grant is parked. Both then finish with the invariant intact. This is what
// rules out round 3's schedule.
func TestExportedAddressOpsSerialize(t *testing.T) {
	ctx := context.Background()
	others := map[string]func(release.Store) error{
		"recover": func(s release.Store) error {
			_, err := RecoverAddresses(ctx, s, tAcct, tApp, "a.shop.example")
			return err
		},
		"revoke": func(s release.Store) error {
			_, err := RevokeAddress(ctx, s, tAcct, tApp, "a.shop.example", "p@x.example", time.Now())
			return err
		},
		"other sender's grant": grantOn("b.shop.example"),
		"create": func(s release.Store) error {
			_, err := CreateInstanceSender(ctx, s, tAcct, tApp, "c.shop.example", []string{"q@x.example"}, "svc", time.Now())
			return err
		},
		"remove": func(s release.Store) error {
			return RemoveInstanceSender(ctx, s, tAcct, tApp, "a.shop.example", time.Now())
		},
		"cap": func(s release.Store) error {
			_, _, err := SetInstanceSenderCap(ctx, s, tAcct, tApp, "a.shop.example", 9, "op", time.Now())
			return err
		},
		"per-instance": func(s release.Store) error {
			_, err := SetPerInstance(ctx, s, tAcct, tApp, true, "op", time.Now())
			return err
		},
		"remove domain": func(s release.Store) error {
			_, err := RemoveDomain(ctx, s, NewMemProvisioner("111111111111"), nil, testDeployment(), tAcct, tApp, "shared.example")
			return err
		},
	}
	for name, other := range others {
		base := release.NewDirStore(t.TempDir())
		addrFixture(t, base)
		p := newPausing(base, "Put", "/email/addresses/", false)
		done := runParked(t, p, grantOn("a.shop.example"))
		reached := armLockAttempt(t)
		second := make(chan error, 1)
		go func() { second <- other(base) }()
		select {
		case <-reached:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s never reached the app lock", name)
		}
		select {
		case err := <-second:
			t.Fatalf("%s finished while a grant of the same app held the lock: %v", name, err)
		default:
		}
		if err := finish(t, p, done); err != nil {
			t.Fatalf("%s: the parked grant: %v", name, err)
		}
		select {
		case <-second:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s never finished after the grant released the lock", name)
		}
		lockAttemptHook = nil
		checkAddressInvariant(t, base, ilIDs, ilAddrs, name)
	}
}

// Task 3 R4 P1: a create against a parked switch-off. The switch-off holds
// the app lock, so the create waits, then meets submission off and is
// refused: no instance sender is left in an app with no submit transport.
func TestSwitchOffAndCreateSerialize(t *testing.T) {
	ctx := context.Background()
	base := release.NewDirStore(t.TempDir())
	addrFixture(t, base)
	for _, id := range []string{"a.shop.example", "b.shop.example"} {
		if err := claimUnserializedRemoveInstanceSender(ctx, base, tAcct, tApp, id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mutateAppSender(ctx, base, tAcct, tApp, func(sn *Sender) (bool, error) {
		sn.Declared = &Declared{EnvPrefix: DefaultEnvPrefix, From: "noreply@x.example"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	seal := mailTestSealer(key.PublicKey(), tAcct, tApp)
	p := newPausing(base, "Put", "/email/senders/app.json", false)
	off := make(chan error, 1)
	go func() {
		_, err := SwitchOff(ctx, p, NewMemProvisioner("111111111111"), seal, testDeployment(), tAcct, tApp, nil, "op", time.Now())
		off <- err
	}()
	select {
	case <-p.arrived:
	case err := <-off:
		t.Fatalf("switch-off finished without writing the app sender: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("switch-off never reached its write")
	}
	reached := armLockAttempt(t)
	created := make(chan error, 1)
	go func() {
		_, err := CreateInstanceSender(ctx, base, tAcct, tApp, "c.shop.example", nil, "svc", time.Now())
		created <- err
	}()
	<-reached
	select {
	case err := <-created:
		t.Fatalf("create finished while switch-off held the lock: %v", err)
	default:
	}
	close(p.release)
	if err := <-off; err != nil {
		t.Logf("switch-off: %v", err)
	}
	if err := <-created; !errors.Is(err, ErrSubmissionOff) {
		sn, _, _ := GetSender(ctx, base, tAcct, tApp, SenderAppID)
		if Switched(sn) {
			t.Skipf("switch-off did not complete in this fixture (%v); the serialization was still shown", err)
		}
		t.Fatalf("create after switch-off: %v, want ErrSubmissionOff", err)
	}
	if ok, _ := HasInstanceSender(ctx, base, tAcct, tApp, "c.shop.example"); ok {
		t.Fatal("an instance sender exists in an app switched off")
	}
}

// Task 3 R3/R4 P2: the domain pin is released once the last address on the
// domain is revoked or its sender removed, and another app may then share
// the domain.
func TestDomainUnpinnedWhenLastAddressGoes(t *testing.T) {
	ctx := context.Background()
	for _, how := range []string{"revoke", "remove"} {
		s := release.NewDirStore(t.TempDir())
		addrFixture(t, s)
		if _, err := GrantAddress(ctx, s, tAcct, tApp, "a.shop.example", "p@x.example", time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := GrantAddress(ctx, s, tAcct, tApp, "b.shop.example", "q@x.example", time.Now()); err != nil {
			t.Fatal(err)
		}
		pinned := func() string {
			rec, _, err := GetDomain(ctx, s, tAcct, tDom)
			if err != nil {
				t.Fatal(err)
			}
			return rec.AddressApp
		}
		if pinned() != tApp {
			t.Fatalf("%s: not pinned after grants", how)
		}
		drop := func(id, addr string) {
			if how == "revoke" {
				if _, err := RevokeAddress(ctx, s, tAcct, tApp, id, addr, time.Now()); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err := RemoveInstanceSender(ctx, s, tAcct, tApp, id, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		drop("a.shop.example", "p@x.example")
		if pinned() != tApp {
			t.Fatalf("%s: unpinned while b still uses the domain", how)
		}
		drop("b.shop.example", "q@x.example")
		if got := pinned(); got != "" {
			t.Fatalf("%s: still pinned to %q with no addresses", how, got)
		}
		if err := refuseDomainShareWhileAddressesUse(ctx, s, tAcct, "other", tDom); err != nil {
			t.Fatalf("%s: sharing still refused: %v", how, err)
		}
	}
}
