package hostops

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestMutationBoundaryRefusesEveryWriteWithoutAuthority(t *testing.T) {
	ctx := t.Context()
	raw := release.NewDirStore(t.TempDir())
	key := "apps/bab/demo/deleted.json"
	tag, err := raw.Put(ctx, key, []byte("old"), "")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	guarded, err := NewMutationBoundary(true, raw, func(context.Context, MutationTarget) error { calls++; return ErrPending })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = guarded.Put(ctx, key, []byte("new"), tag); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	if err = guarded.Delete(ctx, key); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	if err = release.DeleteIfMatch(ctx, guarded, key, tag); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	if err = guarded.Delete(ctx, "apps/bab/demo/absent.json"); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	if calls != 4 {
		t.Fatalf("only %d writes reached the boundary", calls)
	}
	body, after, err := raw.Get(ctx, key)
	if err != nil || string(body) != "old" || after != tag {
		t.Fatalf("refused write changed storage: %q %q %v", body, after, err)
	}
}
func TestMutationBoundaryDeleteCannotEraseSuccessor(t *testing.T) {
	ctx := t.Context()
	raw := release.NewDirStore(t.TempDir())
	key := "domains/one.example.json"
	tag, err := raw.Put(ctx, key, []byte("old"), "")
	if err != nil {
		t.Fatal(err)
	}
	guarded, err := NewMutationBoundary(true, raw, func(_ context.Context, m MutationTarget) error {
		if string(m.Before) != "old" || m.ETag != tag {
			t.Fatal("not the inspected incarnation")
		}
		_, e := raw.Put(ctx, key, []byte("successor"), tag)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = guarded.Delete(ctx, key); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("successor delete: %v", err)
	}
	body, _, err := raw.Get(ctx, key)
	if err != nil || string(body) != "successor" {
		t.Fatalf("successor: %q %v", body, err)
	}
}
func TestMutationBoundaryDisabledIsOriginalHandle(t *testing.T) {
	raw := release.NewDirStore(t.TempDir())
	s, err := NewMutationBoundary(false, raw, func(context.Context, MutationTarget) error { t.Fatal("flag-off check"); return nil })
	if err != nil || s != raw {
		t.Fatal("flag-off was wrapped")
	}
	if _, err = NewMutationBoundary(true, raw, nil); !errors.Is(err, ErrContract) {
		t.Fatal("enabled without production authority")
	}
}
