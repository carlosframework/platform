package mail

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const tHost = "c.shop.example"

func TestCreateInstanceSenderIdempotentConcurrent(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]*Sender, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = CreateInstanceSender(context.Background(), s, tAcct, tApp, tHost, nil, "svc", time.Now())
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("create %d: %v", i, errs[i])
		}
		if results[i].ID != provision.InstanceID(tHost) || results[i].Scope != ScopeInstance || results[i].Host != tHost {
			t.Fatalf("create %d: %+v", i, results[i])
		}
	}
	all, err := ListSendersStrict(context.Background(), s, tAcct, tApp)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, sn := range InstanceSenders(all) {
		if sn.Host == tHost {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d records for one host", n)
	}
}

func TestCreateRefusals(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	// Per-instance mode off: allowed (decision 1 needs only submission).
	if _, err := CreateInstanceSender(ctx, s, tAcct, tApp, tHost, []string{"Paul@x.example"}, "svc", time.Now()); err != nil {
		t.Fatalf("create with per-instance off: %v", err)
	}
	// Removing: refused, with no write.
	now := time.Now()
	if _, err := mutateSender(ctx, s, tAcct, tApp, provision.InstanceID(tHost), func(sn *Sender) bool { sn.Removing = &now; return true }); err != nil {
		t.Fatal(err)
	}
	cs := &countingStore{Store: s}
	if _, err := CreateInstanceSender(ctx, cs, tAcct, tApp, tHost, nil, "svc", time.Now()); !errors.Is(err, ErrSenderRemoving) || cs.count() != 0 {
		t.Fatalf("removing: %v, %d writes", err, cs.count())
	}
	// Submission off: refused, with no write.
	s2 := release.NewDirStore(t.TempDir())
	addrFixture(t, s2)
	if _, err := mutateAppSender(ctx, s2, tAcct, tApp, func(sn *Sender) (bool, error) { sn.Submission.On = false; return true, nil }); err != nil {
		t.Fatal(err)
	}
	cs = &countingStore{Store: s2}
	if _, err := CreateInstanceSender(ctx, cs, tAcct, tApp, tHost, nil, "svc", time.Now()); !errors.Is(err, ErrSubmissionOff) || cs.count() != 0 {
		t.Fatalf("submission off: %v, %d writes", err, cs.count())
	}
	if _, err := CreateInstanceSender(ctx, s, tAcct, tApp, "not a host", nil, "svc", time.Now()); !errors.Is(err, ErrInvalidHost) {
		t.Fatalf("bad host: %v", err)
	}
}

func TestCreateWithTakenAddressesReleasesGate(t *testing.T) {
	ctx := t.Context()
	gate, admitter := &fixGate{}, &fixAdmitter{}
	base := release.NewDirStore(t.TempDir())
	addrFixture(t, base)
	s, err := NewClaimMailStore(base, gate, admitter, ClaimMailOwner{Console: "c", Enrollment: "e", Controller: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GrantAddress(ctx, s, tAcct, tApp, "a.shop.example", "taken@x.example", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, batch := range [][]string{{"taken@x.example"}, {"free@x.example", "taken@x.example"}} {
		cs := &countingStore{Store: base}
		gs, err := NewClaimMailStore(cs, gate, admitter, ClaimMailOwner{Console: "c", Enrollment: "e", Controller: "k"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := CreateInstanceSender(ctx, gs, tAcct, tApp, tHost, batch, "svc", time.Now()); !errors.Is(err, ErrAddressTaken) {
			t.Fatalf("%v: %v, want ErrAddressTaken", batch, err)
		}
		if cs.count() != 0 {
			t.Fatalf("%v: refused create wrote %d times", batch, cs.count())
		}
		if gate.held {
			t.Fatalf("%v: gate held after a refusal", batch)
		}
	}
	if ok, _ := HasInstanceSender(ctx, base, tAcct, tApp, tHost); ok {
		t.Fatal("a refused create left a record")
	}
	if _, err := GrantAddress(ctx, s, tAcct, tApp, "b.shop.example", "other@x.example", time.Now()); err != nil {
		t.Fatalf("next gated mutation: %v", err)
	}
}

func TestSetInstanceSenderCap(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	if _, err := CreateInstanceSender(ctx, s, tAcct, tApp, tHost, []string{"p@x.example"}, "svc", time.Now()); err != nil {
		t.Fatal(err)
	}
	read := func(id string) []byte {
		raw, _, err := s.Get(ctx, SenderKey(tAcct, tApp, id))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	appBefore, sibBefore := read(SenderAppID), read("a.shop.example")
	sn, _, err := SetInstanceSenderCap(ctx, s, tAcct, tApp, tHost, 500, "op", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sn.Grant.DailyCap != 500 || len(sn.Grant.Addresses) != 1 || sn.Grant.Addresses[0] != "p@x.example" {
		t.Fatalf("after cap %+v", sn.Grant)
	}
	if string(read(SenderAppID)) != string(appBefore) || string(read("a.shop.example")) != string(sibBefore) {
		t.Fatal("the app sender or a sibling changed")
	}
}

// raceStore runs before once, ahead of the first Put.
type raceStore struct {
	release.Store
	before func()
}

func (r *raceStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if f := r.before; f != nil {
		r.before = nil
		f()
	}
	return r.Store.Put(ctx, key, body, etag)
}

// A cap raised between this one's read and its write is the one it
// replaced, not the figure it first read.
func TestSetInstanceSenderCapReturnsWhatItReplaced(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	if _, err := CreateInstanceSender(ctx, s, tAcct, tApp, tHost, []string{"p@x.example"}, "svc", time.Now()); err != nil {
		t.Fatal(err)
	}
	race := &raceStore{Store: s, before: func() {
		id, _ := InstanceSenderID(tHost)
		if _, err := mutateSender(ctx, s, tAcct, tApp, id, func(sn *Sender) bool { sn.Grant.DailyCap = 2000; return true }); err != nil {
			t.Error(err)
		}
	}}
	sn, was, err := SetInstanceSenderCap(ctx, race, tAcct, tApp, tHost, 1000, "op", time.Now())
	if err != nil || sn.Grant.DailyCap != 1000 || was.DailyCap != 2000 {
		t.Fatalf("cap %+v replaced %+v, %v, want 1000 replacing 2000", sn, was, err)
	}
}

func TestRemoveFromEveryInterruptedState(t *testing.T) {
	ctx := context.Background()
	id := provision.InstanceID(tHost)
	states := map[string]func(t *testing.T, s release.Store){
		"reserving with key": func(t *testing.T, s release.Store) {
			if _, err := mutateSender(ctx, s, tAcct, tApp, id, func(sn *Sender) bool { sn.Reserving = []string{"r@x.example"}; return true }); err != nil {
				t.Fatal(err)
			}
			if _, err := claimAddressKey(ctx, s, tAcct, tApp, id, "r@x.example"); err != nil {
				t.Fatal(err)
			}
		},
		"reserving without key": func(t *testing.T, s release.Store) {
			if _, err := mutateSender(ctx, s, tAcct, tApp, id, func(sn *Sender) bool { sn.Reserving = []string{"r@x.example"}; return true }); err != nil {
				t.Fatal(err)
			}
		},
		"releasing with key": func(t *testing.T, s release.Store) {
			if _, err := claimAddressKey(ctx, s, tAcct, tApp, id, "q@x.example"); err != nil {
				t.Fatal(err)
			}
			if _, err := mutateSender(ctx, s, tAcct, tApp, id, func(sn *Sender) bool { sn.Releasing = []string{"q@x.example"}; return true }); err != nil {
				t.Fatal(err)
			}
		},
		"releasing without key": func(t *testing.T, s release.Store) {
			if _, err := mutateSender(ctx, s, tAcct, tApp, id, func(sn *Sender) bool { sn.Releasing = []string{"q@x.example"}; return true }); err != nil {
				t.Fatal(err)
			}
		},
	}
	gone := func(t *testing.T, s release.Store, name string) {
		t.Helper()
		if ok, err := HasInstanceSender(ctx, s, tAcct, tApp, tHost); ok || err != nil {
			t.Fatalf("%s: record survives (%v)", name, err)
		}
		keys, err := s.List(ctx, release.AppPrefix(tAcct, tApp)+"email/addresses/")
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range keys {
			h, _, _, err := readAddressClaim(ctx, s, k)
			if err != nil {
				t.Fatal(err)
			}
			if h == id {
				t.Fatalf("%s: key %s still names the removed sender", name, k)
			}
		}
	}
	for name, setup := range states {
		s := release.NewDirStore(t.TempDir())
		addrFixture(t, s)
		if _, err := CreateInstanceSender(ctx, s, tAcct, tApp, tHost, []string{"p@x.example"}, "svc", time.Now()); err != nil {
			t.Fatal(err)
		}
		setup(t, s)
		if err := RemoveInstanceSender(ctx, s, tAcct, tApp, tHost, time.Now()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		gone(t, s, name)
	}
	// A failure injected at each of removal's own writes, then a re-run.
	probe := &countingStore{Store: release.NewDirStore(t.TempDir())}
	addrFixture(t, probe.Store)
	if _, err := CreateInstanceSender(ctx, probe.Store, tAcct, tApp, tHost, []string{"p@x.example", "q@x.example"}, "svc", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := RemoveInstanceSender(ctx, probe, tAcct, tApp, tHost, time.Now()); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= probe.count(); n++ {
		base := release.NewDirStore(t.TempDir())
		addrFixture(t, base)
		if _, err := CreateInstanceSender(ctx, base, tAcct, tApp, tHost, []string{"p@x.example", "q@x.example"}, "svc", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := RemoveInstanceSender(ctx, &failNthStore{Store: base, n: n}, tAcct, tApp, tHost, time.Now()); err == nil {
			continue // the failure hit a write whose effect the rest made up for
		}
		if err := RemoveInstanceSender(ctx, base, tAcct, tApp, tHost, time.Now()); err != nil {
			t.Fatalf("re-run after a failure at write %d: %v", n, err)
		}
		gone(t, base, "failure at write "+itoa(n))
		// The domain pin is released even when the failure hit the unpin
		// itself and the re-run had no grants left to name the domain.
		if rec, _, err := GetDomain(ctx, base, tAcct, tDom); err != nil || rec.AddressApp != "" {
			t.Fatalf("failure at write %d: domain still pinned to %q (%v)", n, rec.AddressApp, err)
		}
		if err := refuseDomainShareWhileAddressesUse(ctx, base, tAcct, "other", tDom); err != nil {
			t.Fatalf("failure at write %d: another app still refused: %v", n, err)
		}
	}
}

func TestTeardownRemovesInstanceSenders(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	if _, err := CreateInstanceSender(ctx, s, tAcct, tApp, tHost, []string{"p@x.example"}, "svc", time.Now()); err != nil {
		t.Fatal(err)
	}
	bad := failGetStore{Store: s, key: SenderKey(tAcct, tApp, "b.shop.example")}
	if err := Teardown(ctx, bad, NewMemProvisioner("111111111111"), dnsrec.NewMemWriter(), testDeployment(), tAcct, tApp); !errors.Is(err, ErrSenderInventory) {
		t.Fatalf("teardown with an unreadable instance sender: %v", err)
	}
	if err := Teardown(ctx, s, NewMemProvisioner("111111111111"), dnsrec.NewMemWriter(), testDeployment(), tAcct, tApp); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	all, err := ListSendersStrict(ctx, s, tAcct, tApp)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(InstanceSenders(all)); n != 0 {
		t.Fatalf("%d instance senders survive teardown", n)
	}
	if keys, _ := s.List(ctx, release.AppPrefix(tAcct, tApp)+"email/addresses/"); len(keys) != 0 {
		t.Fatalf("address keys survive teardown: %v", keys)
	}
}
