package mail

import (
	"context"
	"errors"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// failNthStore fails the nth write (Put, Delete, DeleteIfMatch) from now on,
// once, then lets everything through. n <= 0 never fails.
type failNthStore struct {
	release.Store
	mu     sync.Mutex
	n, cur int
}

var errInjected = errors.New("injected write failure")

func (f *failNthStore) fail() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cur++
	return f.n > 0 && f.cur == f.n
}
func (f *failNthStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if f.fail() {
		return "", errInjected
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}
func (f *failNthStore) Delete(ctx context.Context, key string) error {
	if f.fail() {
		return errInjected
	}
	return f.Store.Delete(ctx, key)
}
func (f *failNthStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	if f.fail() {
		return errInjected
	}
	return release.DeleteIfMatch(ctx, f.Store, key, etag)
}

// guardOps is the operation set the guard draws from. Task 4 adds removal.
type guardOp func(ctx context.Context, s release.Store, id, addr string) error

var guardOps = map[string]guardOp{
	"grant": func(ctx context.Context, s release.Store, id, addr string) error {
		_, err := GrantAddress(ctx, s, tAcct, tApp, id, addr, time.Now())
		return err
	},
	"revoke": func(ctx context.Context, s release.Store, id, addr string) error {
		_, err := RevokeAddress(ctx, s, tAcct, tApp, id, addr, time.Now())
		return err
	},
	"recover": func(ctx context.Context, s release.Store, id, _ string) error {
		_, err := RecoverAddresses(ctx, s, tAcct, tApp, id)
		return err
	},
	// Removal joins the guard (Task 4): the sender is recreated by the next
	// grant's op only through CreateInstanceSender, so a removed sender stays
	// removed for the rest of a sequence unless "create" re-adds it.
	"remove": func(ctx context.Context, s release.Store, id, _ string) error {
		return RemoveInstanceSender(ctx, s, tAcct, tApp, id, time.Now())
	},
	"create": func(ctx context.Context, s release.Store, id, addr string) error {
		_, err := CreateInstanceSender(ctx, s, tAcct, tApp, id, []string{addr}, "svc", time.Now())
		return err
	},
}

// checkAddressInvariant is decision 15's invariant as enforced: no address
// is granted to two records, and every granted address's key names its
// holder (so no other sender can take it over). A key naming a sender that
// lists nothing is stale and allowed: it never blocks (checked by
// checkStaleKeysDoNotBlock).
func checkAddressInvariant(t *testing.T, s release.Store, ids, addrs []string, trace string) {
	t.Helper()
	ctx := context.Background()
	grantedBy := map[string]string{}
	for _, id := range ids {
		sn, _, err := GetSender(ctx, s, tAcct, tApp, id)
		if err != nil {
			t.Fatalf("%s: read %s: %v", trace, id, err)
		}
		if sn == nil || sn.Grant == nil {
			continue
		}
		for _, a := range sn.Grant.Addresses {
			if other, ok := grantedBy[a]; ok {
				t.Fatalf("%s: %s granted to %s and %s", trace, a, other, id)
			}
			grantedBy[a] = id
		}
	}
	for _, a := range addrs {
		id, granted := grantedBy[a]
		if !granted {
			continue
		}
		holder, _, exists, err := readAddressClaim(ctx, s, AddressKey(tAcct, tApp, a))
		if err != nil {
			t.Fatalf("%s: %v", trace, err)
		}
		if !exists || holder != id {
			t.Fatalf("%s: %s granted to %s but its key names %q (exists %v)", trace, a, id, holder, exists)
		}
	}
}

func TestAddressReservationInvariant(t *testing.T) {
	seed := time.Now().UnixNano()
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewSource(seed))
	ids := []string{"a.shop.example", "b.shop.example"}
	addrs := []string{"p@x.example", "q@x.example", "r@x.example"}
	names := []string{"grant", "revoke", "recover", "remove", "create"}
	for run := 0; run < 8; run++ {
		type step struct{ op, id, addr string }
		seq := make([]step, 3+rng.Intn(4))
		for i := range seq {
			seq[i] = step{names[rng.Intn(len(names))], ids[rng.Intn(2)], addrs[rng.Intn(3)]}
		}
		// Count the sequence's writes once, then fail each one in turn.
		probe := &countingStore{Store: release.NewDirStore(t.TempDir())}
		addrFixture(t, probe.Store)
		for _, st := range seq {
			_ = guardOps[st.op](context.Background(), probe, st.id, st.addr)
		}
		for n := 1; n <= probe.count(); n++ {
			base := release.NewDirStore(t.TempDir())
			addrFixture(t, base)
			s := &failNthStore{Store: base, n: n}
			var trace []string
			for _, st := range seq {
				err := guardOps[st.op](context.Background(), s, st.id, st.addr)
				trace = append(trace, st.op+"("+st.id+","+st.addr+")="+errString(err))
				checkAddressInvariant(t, base, ids, addrs, strings.Join(trace, " ")+" fail@"+itoa(n))
			}
			for _, id := range ids {
				sn, err := RecoverAddresses(context.Background(), base, tAcct, tApp, id)
				if err != nil {
					t.Fatalf("recover %s: %v", id, err)
				}
				if sn == nil {
					continue // removed
				}
				if len(sn.Reserving) != 0 || len(sn.Releasing) != 0 {
					t.Fatalf("%s after recovery still pending: %+v (%s fail@%d)", id, sn, strings.Join(trace, " "), n)
				}
			}
			checkAddressInvariant(t, base, ids, addrs, strings.Join(trace, " ")+" recovered")
		}
	}
}

func errString(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, errInjected) {
		return "injected"
	}
	return "refused"
}

func itoa(n int) string { return strconv.Itoa(n) }

// TestAddressConcurrentSimulation is decision 15's randomized simulation on
// the bare store (no mail claim gate, as a console without HostClaim runs):
// goroutines race grant, revoke and recover over two senders and two
// addresses. At quiescence, after recovery, the invariant holds, nothing is
// pending, and a stale key never blocks: each ungranted address can be
// granted to either sender.
func TestAddressConcurrentSimulation(t *testing.T) {
	seed := time.Now().UnixNano()
	t.Logf("seed %d", seed)
	ids := []string{"a.shop.example", "b.shop.example"}
	addrs := []string{"p@x.example", "q@x.example"}
	names := []string{"grant", "grant", "revoke", "recover", "remove", "create"}
	for round := 0; round < 30; round++ {
		base := release.NewDirStore(t.TempDir())
		addrFixture(t, base)
		var wg sync.WaitGroup
		for w := 0; w < 4; w++ {
			rng := rand.New(rand.NewSource(seed + int64(round*10+w)))
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 6; i++ {
					_ = guardOps[names[rng.Intn(len(names))]](context.Background(), base, ids[rng.Intn(2)], addrs[rng.Intn(2)])
				}
			}()
		}
		wg.Wait()
		trace := "round " + strconv.Itoa(round)
		checkAddressInvariant(t, base, ids, addrs, trace)
		for _, id := range ids {
			sn, err := RecoverAddresses(context.Background(), base, tAcct, tApp, id)
			if err != nil {
				t.Fatalf("%s: recover %s: %v", trace, id, err)
			}
			if sn == nil {
				continue // removed
			}
			if len(sn.Reserving) != 0 || len(sn.Releasing) != 0 {
				t.Fatalf("%s: %s still pending after recovery: %+v", trace, id, sn)
			}
		}
		checkAddressInvariant(t, base, ids, addrs, trace+" recovered")
		// A removal interrupted by a concurrent call leaves Removing set;
		// finishing it is part of quiescence.
		for _, id := range ids {
			sn, _, err := GetSender(context.Background(), base, tAcct, tApp, id)
			if err != nil {
				t.Fatal(err)
			}
			if sn != nil && sn.Removing != nil {
				if err := RemoveInstanceSender(context.Background(), base, tAcct, tApp, id, time.Now()); err != nil {
					t.Fatalf("%s: finishing %s's removal: %v", trace, id, err)
				}
			}
		}
		checkAddressInvariant(t, base, ids, addrs, trace+" removals finished")
		for _, a := range addrs {
			granted := false
			for _, id := range ids {
				sn, _, err := GetSender(context.Background(), base, tAcct, tApp, id)
				if err != nil {
					t.Fatal(err)
				}
				if sn != nil && sn.Grant != nil && slices.Contains(sn.Grant.Addresses, a) {
					granted = true
				}
			}
			if granted {
				continue
			}
			if _, err := CreateInstanceSender(context.Background(), base, tAcct, tApp, ids[round%2], []string{a}, "svc", time.Now()); err != nil {
				t.Fatalf("%s: free address %s blocked: %v", trace, a, err)
			}
		}
		checkAddressInvariant(t, base, ids, addrs, trace+" free addresses granted")
	}
}
