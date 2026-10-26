package lease

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease/locktest"
)

// A lock this process writes names the box SetSelf last set, through both
// of the acquire's writes (the create of an absent lock and the takeover
// of an expired one), and a later SetSelf (the instance id arriving) is
// what the next acquire writes. With no self set (a process other than
// the agent) the owner stays litestream's host:pid.
func TestAcquireWritesTheBoxOwner(t *testing.T) {
	ctx := context.Background()
	fx := locktest.NewLockFixture(t)
	t.Cleanup(func() { self.Store(nil) })

	self.Store(nil)
	h, err := Acquire(ctx, fx.Bucket, "instances/legacy", "")
	if err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	if got := fx.LockOwner("instances/legacy"); got != fmt.Sprintf("%s:%d", host, os.Getpid()) {
		t.Fatalf("no self: owner %q", got)
	}
	h.Release(ctx)

	SetSelf(hafresh.Self{Ref: "ie-box"})
	h, err = Acquire(ctx, fx.Bucket, "instances/h", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fx.LockOwner("instances/h"), fmt.Sprintf("box/v1;ref=ie-box;pid=%d", os.Getpid()); got != want {
		t.Fatalf("created lock owner %q, want %q", got, want)
	}
	h.Release(ctx)

	SetSelf(hafresh.Self{Ref: "ie-box", IID: "i-0abc"})
	fx.PutLock("instances/h", []byte(`{"generation":4,"expires_at":"2020-01-01T00:00:00Z","owner":"ip-10-0-0-1:77"}`))
	h, err = Acquire(ctx, fx.Bucket, "instances/h", "")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release(ctx)
	if got, want := fx.LockOwner("instances/h"), fmt.Sprintf("box/v1;ref=ie-box;iid=i-0abc;pid=%d", os.Getpid()); got != want {
		t.Fatalf("taken-over lock owner %q, want %q", got, want)
	}
	if got := currentOwner(true); got != fmt.Sprintf("box/v1;ref=ie-box;iid=i-0abc;pid=%d;ha=1", os.Getpid()) {
		t.Fatalf("HA owner %q", got)
	}
}

// CurrentSelf is what SetSelf last named (the keep decision's identity),
// the zero Self before any.
func TestCurrentSelfIsTheLastSetSelf(t *testing.T) {
	prev := self.Load()
	t.Cleanup(func() { self.Store(prev) })
	self.Store(nil)
	if got := CurrentSelf(); got != (hafresh.Self{}) {
		t.Fatalf("before SetSelf: %+v", got)
	}
	SetSelf(hafresh.Self{Ref: "a"})
	SetSelf(hafresh.Self{Ref: "a", IID: "i-a"})
	if got := CurrentSelf(); got != (hafresh.Self{Ref: "a", IID: "i-a"}) {
		t.Fatalf("after SetSelf: %+v", got)
	}
}
