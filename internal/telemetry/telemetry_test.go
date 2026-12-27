package telemetry

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestResolveAppThenAccountThenDefault(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	r, err := Resolve(ctx, s, "bab", "web")
	if err != nil {
		t.Fatal(err)
	}
	if r.LogLevel != LogLevelError || r.LogLevelFrom != "default" || r.Count != CountOff || r.CountFrom != "default" || r.Door != DoorOn {
		t.Fatalf("defaults = %+v", r)
	}
	if err := Update(ctx, s, AccountKey("bab"), func(st *Settings) {
		st.Errors = &Errors{LogLevel: LogLevelWarn}
		st.Analytics = &Analytics{Count: CountEdge}
	}); err != nil {
		t.Fatal(err)
	}
	r, _ = Resolve(ctx, s, "bab", "web")
	if r.LogLevel != LogLevelWarn || r.LogLevelFrom != "account" || r.Count != CountEdge || r.CountFrom != "account" || r.Door != DoorOn || r.DoorFrom != "default" {
		t.Fatalf("account level = %+v", r)
	}
	if err := Update(ctx, s, AppKey("bab", "web"), func(st *Settings) {
		st.Analytics = &Analytics{Count: CountOff}
	}); err != nil {
		t.Fatal(err)
	}
	r, _ = Resolve(ctx, s, "bab", "web")
	if r.LogLevel != LogLevelWarn || r.Count != CountOff || r.CountFrom != "app" {
		t.Fatalf("app override = %+v", r)
	}
	// An empty app is the account level alone, on a store that refuses the
	// "apps/bab//telemetry.json" key a read of AppKey("bab", "") would name.
	r, err = Resolve(ctx, s, "bab", "")
	if err != nil || r.Count != CountEdge || r.CountFrom != "account" || r.LogLevel != LogLevelWarn {
		t.Fatalf("account alone = %+v %v", r, err)
	}
	// Update preserves the other key.
	if err := Update(ctx, s, AppKey("bab", "web"), func(st *Settings) { st.Errors = &Errors{LogLevel: LogLevelError} }); err != nil {
		t.Fatal(err)
	}
	got, _, _ := Read(ctx, s, AppKey("bab", "web"))
	if got.Analytics == nil || got.Analytics.Count != CountOff || got.Errors == nil || got.Errors.LogLevel != LogLevelError {
		t.Fatalf("read back = %+v", got)
	}
}

// The record-only switch is per app (probe-burst plan Task 5): the app's own
// setting turns it on, and a protection block at the account level is never
// read, so it can never turn every app of an account to record only.
func TestResolveRecordOnly(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if r, err := Resolve(ctx, s, "bab", "shop"); err != nil || r.RecordOnly {
		t.Fatalf("default = %+v %v, want record-only off", r, err)
	}
	if err := Update(ctx, s, AccountKey("bab"), func(st *Settings) { st.Protection = &Protection{Mode: ProtectRecordOnly} }); err != nil {
		t.Fatal(err)
	}
	if r, _ := Resolve(ctx, s, "bab", "shop"); r.RecordOnly {
		t.Fatal("an account-level protection mode turned an app to record only")
	}
	if err := Update(ctx, s, AppKey("bab", "shop"), func(st *Settings) { st.Protection = &Protection{Mode: ProtectRecordOnly} }); err != nil {
		t.Fatal(err)
	}
	if r, _ := Resolve(ctx, s, "bab", "shop"); !r.RecordOnly {
		t.Fatal("the app's own record-only setting did not resolve")
	}
	if r, _ := Resolve(ctx, s, "bab", "blog"); r.RecordOnly {
		t.Fatal("one app's switch reached a sibling")
	}
	// Any other mode is not record only: a value no box knows never stops
	// protection.
	if r := Fold(Settings{}, Settings{Protection: &Protection{Mode: "nonsense"}}); r.RecordOnly {
		t.Fatal("an unknown mode resolved to record only")
	}
	// Turning it off leaves no protection block behind, and the other halves
	// stand.
	if err := Update(ctx, s, AppKey("bab", "shop"), func(st *Settings) {
		st.Analytics = &Analytics{Count: CountEdge}
		st.Protection = nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.Get(ctx, AppKey("bab", "shop"))
	if err != nil || string(raw) != `{"analytics":{"count":"edge"}}` {
		t.Fatalf("stored %s %v", raw, err)
	}
}

// The block-probes switch is the app's own, as record only is: an account
// cannot set it for every app. It stands beside the mode, so each is read
// without the other, and a value no box knows is off.
func TestResolveBlockProbes(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if err := Update(ctx, s, AccountKey("bab"), func(st *Settings) { st.Protection = &Protection{Probes: ProbesBlock} }); err != nil {
		t.Fatal(err)
	}
	if r, err := Resolve(ctx, s, "bab", "shop"); err != nil || r.BlockProbes {
		t.Fatalf("an account-level switch resolved %+v (%v), want off", r, err)
	}
	for _, c := range []struct {
		p                       *Protection
		blockProbes, recordOnly bool
	}{
		{&Protection{Probes: ProbesBlock}, true, false},
		{&Protection{Mode: ProtectRecordOnly, Probes: ProbesBlock}, true, true},
		{&Protection{Mode: ProtectRecordOnly}, false, true},
		{&Protection{Probes: "tarpit"}, false, false},
		{nil, false, false},
	} {
		if err := Update(ctx, s, AppKey("bab", "shop"), func(st *Settings) { st.Protection = c.p }); err != nil {
			t.Fatal(err)
		}
		r, err := Resolve(ctx, s, "bab", "shop")
		if err != nil || r.BlockProbes != c.blockProbes || r.RecordOnly != c.recordOnly {
			t.Fatalf("%+v resolved %+v (%v)", c.p, r, err)
		}
	}
}
