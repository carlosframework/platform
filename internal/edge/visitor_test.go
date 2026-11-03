package edge

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type visitorIdentityFunc func(context.Context, netip.AddrPort) (Visitor, bool, error)

func (f visitorIdentityFunc) Who(ctx context.Context, remote netip.AddrPort) (Visitor, bool, error) {
	return f(ctx, remote)
}

func TestCachedIdentityTTLs(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
		err  error
		ttl  time.Duration
	}{
		{"hit", true, nil, 60 * time.Second},
		{"miss", false, nil, 5 * time.Second},
		{"error", true, errors.New("lookup failed"), 5 * time.Second},
		{"provider deadline", true, context.DeadlineExceeded, 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1000, 0)
			calls := 0
			remote := netip.MustParseAddrPort("100.64.0.1:1234")
			visitor := Visitor{"alice@github", "Alice", "laptop"}
			identity := NewCachedIdentity(visitorIdentityFunc(func(ctx context.Context, got netip.AddrPort) (Visitor, bool, error) {
				calls++
				if got != remote {
					t.Errorf("remote = %v, want %v", got, remote)
				}
				return visitor, tc.ok, tc.err
			}), func() time.Time { return now })
			got, ok, err := identity.Who(context.Background(), remote)
			wantOK := tc.ok && tc.err == nil
			if ok != wantOK || !errors.Is(err, tc.err) {
				t.Fatalf("first lookup = %v, %v", ok, err)
			}
			if wantOK && got != visitor {
				t.Fatalf("visitor = %+v", got)
			}
			if !wantOK && got != (Visitor{}) {
				t.Fatalf("anonymous lookup leaked %+v", got)
			}
			now = now.Add(tc.ttl - time.Nanosecond)
			got, ok, err = identity.Who(context.Background(), remote)
			if ok != wantOK || err != nil || calls != 1 {
				t.Fatalf("cached lookup = %v, %v; calls %d", ok, err, calls)
			}
			if !wantOK && got != (Visitor{}) {
				t.Fatalf("cached miss leaked %+v", got)
			}
			now = now.Add(time.Nanosecond)
			_, _, _ = identity.Who(context.Background(), remote)
			if calls != 2 {
				t.Fatalf("at expiry: calls %d, want 2", calls)
			}
		})
	}
}

func TestCachedIdentityKeysByUnmappedIP(t *testing.T) {
	calls := 0
	first := netip.MustParseAddrPort("[::ffff:100.64.0.1]:1234")
	identity := NewCachedIdentity(visitorIdentityFunc(func(_ context.Context, remote netip.AddrPort) (Visitor, bool, error) {
		calls++
		if calls == 1 && remote != first {
			t.Errorf("inner remote = %v, want full %v", remote, first)
		}
		return Visitor{Login: remote.Addr().Unmap().String()}, true, nil
	}), time.Now)
	a, _, _ := identity.Who(context.Background(), first)
	b, _, _ := identity.Who(context.Background(), netip.MustParseAddrPort("100.64.0.1:5678"))
	c, _, _ := identity.Who(context.Background(), netip.MustParseAddrPort("100.64.0.2:5678"))
	if calls != 2 || a != b || a == c {
		t.Fatalf("calls %d; visitors %+v, %+v, %+v", calls, a, b, c)
	}
}

func TestCachedIdentityBound(t *testing.T) {
	calls := 0
	identity := NewCachedIdentity(visitorIdentityFunc(func(context.Context, netip.AddrPort) (Visitor, bool, error) {
		calls++
		return Visitor{}, false, nil
	}), func() time.Time { return time.Unix(1000, 0) })
	remote := func(i int) netip.AddrPort {
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte{100, 64, byte(i >> 8), byte(i)}), 1234)
	}
	for i := 0; i < 4096; i++ {
		_, _, _ = identity.Who(context.Background(), remote(i))
	}
	for i := 0; i < 4096; i++ {
		_, _, _ = identity.Who(context.Background(), remote(i))
	}
	if calls != 4096 {
		t.Fatalf("cache reset before cap: calls %d", calls)
	}
	_, _, _ = identity.Who(context.Background(), remote(4096))
	cache := identity.(*cachedIdentity)
	if len(cache.entries) != 1 {
		t.Fatalf("after full reset: entries %d, want 1", len(cache.entries))
	}
	if _, ok := cache.entries[remote(4096).Addr()]; !ok {
		t.Fatal("new entry missing after reset")
	}
	for i := 0; i < 4096; i++ {
		_, _, _ = identity.Who(context.Background(), remote(i))
		if calls != 4098+i {
			t.Fatalf("entry %d retained after reset: calls %d", i, calls)
		}
	}
	if len(cache.entries) != 1 {
		t.Fatalf("after second reset: entries %d, want 1", len(cache.entries))
	}
}

func TestCachedIdentityConcurrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		started, release := make(chan struct{}), make(chan struct{})
		identity := NewCachedIdentity(visitorIdentityFunc(func(context.Context, netip.AddrPort) (Visitor, bool, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			<-release
			return Visitor{Login: "alice@github"}, true, nil
		}), time.Now)
		remote := netip.MustParseAddrPort("100.64.0.1:1234")
		var wg sync.WaitGroup
		for i := 0; i < 32; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				v, ok, err := identity.Who(context.Background(), remote)
				if !ok || err != nil || v.Login != "alice@github" {
					t.Errorf("lookup = %+v, %v, %v", v, ok, err)
				}
			}()
		}
		<-started
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, _, err := identity.Who(ctx, remote); done <- err }()
		synctest.Wait()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("canceled waiter: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("canceled waiter blocked behind lookup")
		}
		close(release)
		wg.Wait()
		if calls.Load() != 1 {
			t.Fatalf("concurrent lookups: %d, want 1", calls.Load())
		}
	})
}

func TestCachedIdentityCanceledLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{})
		want := Visitor{Login: "alice@github", Node: "laptop"}
		identity := NewCachedIdentity(visitorIdentityFunc(func(ctx context.Context, _ netip.AddrPort) (Visitor, bool, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-ctx.Done()
				return Visitor{}, false, ctx.Err()
			}
			return want, true, nil
		}), time.Now)
		remote := netip.MustParseAddrPort("100.64.0.1:1234")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		leader := make(chan error, 1)
		go func() { _, _, err := identity.Who(ctx, remote); leader <- err }()
		<-started
		waiter := make(chan struct{})
		go func() {
			defer close(waiter)
			v, ok, err := identity.Who(context.Background(), remote)
			if v != want || !ok || err != nil {
				t.Errorf("waiter: %+v, %v, %v", v, ok, err)
			}
		}()
		synctest.Wait()
		cancel()
		if err := <-leader; !errors.Is(err, context.Canceled) {
			t.Errorf("leader: %v", err)
		}
		<-waiter
		v, ok, err := identity.Who(context.Background(), remote)
		if v != want || !ok || err != nil {
			t.Fatalf("later call: %+v, %v, %v", v, ok, err)
		}
		if calls.Load() != 2 {
			t.Fatalf("lookups = %d, want canceled lookup plus one retry", calls.Load())
		}
	})
}

func TestCachedIdentityPanicReleasesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		started, release := make(chan struct{}), make(chan struct{})
		want := Visitor{Login: "alice@github"}
		identity := NewCachedIdentity(visitorIdentityFunc(func(context.Context, netip.AddrPort) (Visitor, bool, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-release
				panic("lookup panic")
			}
			return want, true, nil
		}), time.Now)
		remote := netip.MustParseAddrPort("100.64.0.1:1234")
		panicked := make(chan any, 1)
		go func() {
			defer func() { panicked <- recover() }()
			_, _, _ = identity.Who(context.Background(), remote)
		}()
		<-started
		waiter := make(chan struct{})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		go func() {
			defer close(waiter)
			v, ok, err := identity.Who(ctx, remote)
			if v != want || !ok || err != nil {
				t.Errorf("waiter after panic: %+v, %v, %v", v, ok, err)
			}
		}()
		synctest.Wait()
		close(release)
		if got := <-panicked; got != "lookup panic" {
			t.Errorf("panic = %v", got)
		}
		<-waiter
		v, ok, err := identity.Who(ctx, remote)
		if v != want || !ok || err != nil {
			t.Fatalf("later call: %+v, %v, %v", v, ok, err)
		}
		if calls.Load() != 2 {
			t.Fatalf("lookups = %d, want panic plus one retry", calls.Load())
		}
	})
}

func TestAnonymousSource(t *testing.T) {
	self := netip.MustParseAddr("100.64.0.1")
	for _, tc := range []struct {
		name, remote, node string
		shared             []string
		want               bool
	}{
		{"self", "100.64.0.1", "laptop", nil, true},
		{"mapped self", "::ffff:100.64.0.1", "laptop", nil, true},
		{"shared mixed case", "100.64.0.2", "SHOP-DEV", []string{"other", "shop-dev"}, true},
		{"personal", "100.64.0.2", "laptop", []string{"shop-dev"}, false},
		{"not prefix", "100.64.0.2", "shop-dev-extra", []string{"shop-dev"}, false},
		{"not suffix", "100.64.0.2", "my-shop-dev", []string{"shop-dev"}, false},
		{"not login", "100.64.0.2", "laptop", []string{"alice@github"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := Visitor{Login: "alice@github", Node: tc.node}
			for _, local := range []netip.Addr{self, netip.MustParseAddr("::ffff:100.64.0.1")} {
				if got := anonymousSource(netip.MustParseAddr(tc.remote), local, v, tc.shared); got != tc.want {
					t.Fatalf("anonymousSource = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestCachedIdentityDeadlineFailureTTL(t *testing.T) {
	for _, lateSuccess := range []bool{false, true} {
		name := "deadline error"
		if lateSuccess {
			name = "answer after deadline"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Unix(1000, 0)
				calls := 0
				want := Visitor{Login: "alice@github"}
				identity := NewCachedIdentity(visitorIdentityFunc(func(ctx context.Context, _ netip.AddrPort) (Visitor, bool, error) {
					calls++
					if calls == 1 {
						<-ctx.Done()
						if lateSuccess {
							return want, true, nil
						}
						return Visitor{}, false, ctx.Err()
					}
					return want, true, nil
				}), func() time.Time { return now })
				remote := netip.MustParseAddrPort("100.64.0.2:1234")
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				v, ok, err := identity.Who(ctx, remote)
				if v != (Visitor{}) || ok || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("deadline = %+v, %v, %v", v, ok, err)
				}
				now = now.Add(5*time.Second - time.Nanosecond)
				v, ok, err = identity.Who(context.Background(), remote)
				if v != (Visitor{}) || ok || err != nil || calls != 1 {
					t.Fatalf("cached deadline = %+v, %v, %v; calls %d", v, ok, err, calls)
				}
				now = now.Add(time.Nanosecond)
				v, ok, err = identity.Who(context.Background(), remote)
				if v != want || !ok || err != nil || calls != 2 {
					t.Fatalf("after expiry = %+v, %v, %v; calls %d", v, ok, err, calls)
				}
			})
		})
	}
}
