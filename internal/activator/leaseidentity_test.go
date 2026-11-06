package activator

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/registry"
)

// lockOf is the owner and expiry of host's lock in the fixture.
func lockOf(t *testing.T, fx *locktest.LockFixture, host string) (string, time.Time) {
	t.Helper()
	var l struct {
		Owner     string    `json:"owner"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(fx.LockBody(HibernatePrefix("instances", host)), &l); err != nil {
		t.Fatalf("lock of %s: %v", host, err)
	}
	return l.Owner, l.ExpiresAt
}

// The two-box fleet test's seam (ExecBackend.LeaseIdentity and LeaseTTL)
// is inert unset: the lock an ExecBackend with neither set writes is the
// one lease.Acquire writes in this process, its owner and its term.
// Set, the lock names the identity and lasts the TTL. Not parallel: the
// lock fixture sets the environment.
func TestExecBackendLeaseIdentityDefaultsToTheProcess(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	ctx := context.Background()
	cfg := Config{Bucket: fx.Bucket, Prefix: "instances"}

	// What this process's own lease writes.
	ref, err := lease.Acquire(ctx, fx.Bucket, HibernatePrefix("instances", "ref.example.com"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release(ctx)
	wantOwner, refExpiry := lockOf(t, fx, "ref.example.com")

	plain := &ExecBackend{ServedPools: eligibleSharedPools, Cfg: cfg, DataDir: t.TempDir(), OptDir: t.TempDir()}
	l, err := plain.Acquire(ctx, registry.Route{Host: "shop.example.com", Kind: "instance"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release(ctx)
	owner, exp := lockOf(t, fx, "shop.example.com")
	if owner != wantOwner {
		t.Fatalf("unset, the lock names %q; lease.Acquire in this process names %q", owner, wantOwner)
	}
	if d := exp.Sub(refExpiry); d < -time.Minute || d > time.Minute {
		t.Fatalf("unset, the lock expires at %s; lease.Acquire's at %s (lease.LeaseTTL)", exp, refExpiry)
	}
	if plain.self() != lease.CurrentSelf() {
		t.Fatalf("unset, the backend's identity is %+v, not the process's %+v", plain.self(), lease.CurrentSelf())
	}

	id := hafresh.Self{Ref: "pi-1", IID: "i-pi-1", Account: "123456789012", Region: "eu-west-1", Boot: "boot-pi-1"}
	named := &ExecBackend{ServedPools: eligibleSharedPools, Cfg: cfg, DataDir: t.TempDir(), OptDir: t.TempDir(), LeaseIdentity: &id, LeaseTTL: 30 * time.Second}
	before := time.Now()
	l2, err := named.Acquire(ctx, registry.Route{Host: "cafe.example.com", Kind: "instance"})
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Release(ctx)
	owner, exp = lockOf(t, fx, "cafe.example.com")
	if want := hafresh.OwnerFor(id, os.Getpid(), false); owner != want {
		t.Fatalf("set, the lock names %q, want %q", owner, want)
	}
	if exp.Before(before.Add(30*time.Second)) || exp.After(time.Now().Add(30*time.Second)) {
		t.Fatalf("set, the lock expires at %s, want 30s after the take", exp)
	}
	if named.self() != id {
		t.Fatalf("set, the backend's identity is %+v, want %+v", named.self(), id)
	}
}
