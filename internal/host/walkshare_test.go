package host

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// failSerialStore refuses every Get: the serial read before the boot walk
// fails.
type failSerialStore struct{ release.Store }

func (failSerialStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("get refused")
}

// takeBootWalk's rules (walkshare.go): the boot walk goes to the first hold
// that looks at it, only once, only when it holds a listing, only when the
// first tick seeded the serial read before it (confirmBootWalk), and only
// when no reconcile hold was running when it was set up or has begun since
// (S3 change-index §4.3: a pass's listing is never older than the previous
// pass's). Not parallel: reconcileEpoch is the process's.
func TestTakeBootWalkRules(t *testing.T) {
	withWalkSharing(t, true)
	store := release.NewDirStore(t.TempDir()) // no serial object: it reads as 0
	fill := func(ctx context.Context) {
		t.Helper()
		if _, _, err := provision.ListAllRecordsStrictJudgedShared(ctx, store, nil, bootWalkShare(ctx)); err != nil {
			t.Fatal(err)
		}
		if _, ok := bootWalkShare(ctx).ListedAt(); !ok {
			t.Fatal("fixture: the boot walk holds no listing")
		}
	}
	// boot is a filled boot walk over store, confirmed by a first tick that
	// seeds seed.
	boot := func(seed int64) context.Context {
		t.Helper()
		ctx := withBootWalk(context.Background(), store)
		fill(ctx)
		confirmBootWalk(ctx, seed)
		return ctx
	}

	if takeBootWalk(context.Background()) != nil {
		t.Fatal("a hold outside the boot took a boot walk")
	}

	empty := withBootWalk(context.Background(), store)
	confirmBootWalk(empty, 0)
	if takeBootWalk(empty) != nil {
		t.Error("a boot walk with no listing was taken")
	}

	ok := boot(0)
	if got := takeBootWalk(ok); got == nil || got != bootWalkShare(ok) {
		t.Error("the first hold after a clean, confirmed boot walk did not take it")
	}
	if takeBootWalk(ok) != nil {
		t.Error("the boot walk was taken twice")
	}

	unconfirmed := withBootWalk(context.Background(), store)
	fill(unconfirmed) // no first-tick seed (a held or unread serial)
	if takeBootWalk(unconfirmed) != nil {
		t.Error("the boot walk was taken with no serial seed to confirm it")
	}

	if takeBootWalk(boot(1)) != nil {
		t.Error("the boot walk was taken though the serial moved since it began")
	}

	unread := withBootWalk(context.Background(), failSerialStore{store})
	fill(unread)
	confirmBootWalk(unread, 0)
	if takeBootWalk(unread) != nil {
		t.Error("the boot walk was taken though the serial before it could not be read")
	}

	after := boot(0)
	reconcileEpoch.Add(2) // a hold began and ended since the boot walk began
	if takeBootWalk(after) != nil {
		t.Error("the boot walk was taken after another hold ran")
	}

	reconcileEpoch.Add(1) // a hold is running as the boot walk begins
	during := boot(0)
	if takeBootWalk(during) != nil {
		t.Error("the boot walk was taken though a hold ran while it was read")
	}
	reconcileEpoch.Add(1)

	withWalkSharing(t, false)
	if bootWalkShare(withBootWalk(context.Background(), store)) != nil {
		t.Error("sharing off, the boot still carries a walk")
	}
}

func withWalkSharing(t *testing.T, on bool) {
	t.Helper()
	prev := shareRecordWalks
	t.Cleanup(func() { shareRecordWalks = prev })
	shareRecordWalks = on
}
