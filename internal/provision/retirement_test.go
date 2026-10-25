package provision

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

type retireSpy struct{ calls int }

func (s *retireSpy) RetireRecord(context.Context, RetireRef) error {
	s.calls++
	return errors.New("claim path")
}
func TestRetireRecordFlagOffAndRequiredProvider(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	spy := &retireSpy{}
	for _, family := range []string{"instance", "sidecar"} {
		ref := RetireRef{Family: family, Account: "bab", App: "jam", Host: "shop.bab.example.com"}
		if family == "sidecar" {
			ref.Name = "job"
			ref.Host = SidecarHost(ref.Name, ref.App, ref.Account)
		}
		if err := RetireRecord(ctx, store, ref, RetireOptions{Claims: spy}); err != nil {
			t.Fatal(err)
		}
		if spy.calls != 0 {
			t.Fatal("flag off called claims")
		}
		if err := RetireRecord(ctx, store, ref, RetireOptions{HostClaim: true}); !errors.Is(err, ErrClaimRetirer) {
			t.Fatal(err)
		}
	}
	ref := RetireRef{Family: "instance", Account: "bab", App: "jam", Host: "shop.bab.example.com"}
	if err := RetireRecord(ctx, store, ref, RetireOptions{HostClaim: true, Claims: spy}); err == nil || spy.calls != 1 {
		t.Fatal("claim path not required")
	}
}

// RetireExpectation states at most one thing; the claims-on and legacy
// branches carry it without reading it (self-serve moves plan 1, Task 4).
func TestRetireExpectationSetCountsEachField(t *testing.T) {
	for _, c := range []struct {
		e    RetireExpectation
		want int
	}{
		{RetireExpectation{}, 0},
		{RetireExpectation{Absent: true}, 1},
		{RetireExpectation{ETag: "e"}, 1},
		{RetireExpectation{Incarnation: 2}, 1},
		{RetireExpectation{Absent: true, ETag: "e"}, 2},
		{RetireExpectation{Absent: true, ETag: "e", Incarnation: 3}, 3},
	} {
		if got := c.e.Set(); got != c.want {
			t.Fatalf("%+v.Set() = %d, want %d", c.e, got, c.want)
		}
	}
}

func TestRetireRecordLegacyIgnoresTheExpectation(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	rec := Record{Schema: 1, Account: "bab", App: "shop", Host: "one.shop.example.com", Channel: "stable"}
	if err := CreateRecord(ctx, store, rec); err != nil {
		t.Fatal(err)
	}
	ref := RetireRef{Family: "instance", Account: "bab", App: "shop", Host: rec.Host, Expect: RetireExpectation{Incarnation: 9}}
	if err := RetireRecord(ctx, store, ref, RetireOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := GetRecord(ctx, store, "bab", "shop", rec.Host); err == nil {
		t.Fatal("the legacy delete read the expectation and kept the record")
	}
}
