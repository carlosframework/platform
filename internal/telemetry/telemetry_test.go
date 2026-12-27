package telemetry

import (
	"context"
	"errors"
	"os"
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

// Exceptions are stored so that a box or console from v0.73.0, which knows
// block probes but not exceptions, lets every probe through rather than
// refuse a page the owner excepted: with any, Probes holds a value it
// doesn't know. If such a console rewrites the file it drops the list, and
// a list that has gone missing blocks nothing either.
func TestProtectionProbesExceptions(t *testing.T) {
	for _, c := range []struct {
		name     string
		p        Protection
		block    bool
		except   string
		v073Does bool
	}{
		{"on, no exceptions", Protection{Probes: ProbesBlock}, true, "", true},
		{"on, with exceptions", Protection{Probes: ProbesBlockExcept, ProbesExcept: "/wordpress"}, true, "/wordpress", false},
		{"on, the list dropped", Protection{Probes: ProbesBlockExcept}, false, "", false},
		{"off, with exceptions kept", Protection{Probes: ProbesOffExcept, ProbesExcept: "/wordpress"}, false, "/wordpress", false},
		{"off, the list dropped", Protection{Probes: ProbesOffExcept}, false, "", false},
		{"a value no box knows", Protection{Probes: "tarpit", ProbesExcept: "/wordpress"}, false, "/wordpress", false},
	} {
		st := Settings{Protection: &c.p}
		if got := BlockProbes(st); got != c.block {
			t.Errorf("%s: BlockProbes %v, want %v", c.name, got, c.block)
		}
		if got := ProbesExcept(st); got != c.except {
			t.Errorf("%s: ProbesExcept %q, want %q", c.name, got, c.except)
		}
		if got := c.p.Probes == "block"; got != c.v073Does {
			t.Errorf("%s: v0.73.0 blocks %v, want %v", c.name, got, c.v073Does)
		}
	}
	if ProbesExcept(Settings{}) != "" {
		t.Error("no protection block has exceptions")
	}
}

// SetProbes keeps the stored pair in that form whichever half changes.
func TestProtectionSetProbes(t *testing.T) {
	var p Protection
	step := func(name string, change func(), want Protection) {
		t.Helper()
		if change(); p != want {
			t.Fatalf("%s: %+v, want %+v", name, p, want)
		}
	}
	step("exceptions first", func() { p.SetProbesExcept("/wordpress") }, Protection{Probes: ProbesOffExcept, ProbesExcept: "/wordpress"})
	step("then on", func() { p.SetProbes(true) }, Protection{Probes: ProbesBlockExcept, ProbesExcept: "/wordpress"})
	step("on again", func() { p.SetProbes(true) }, Protection{Probes: ProbesBlockExcept, ProbesExcept: "/wordpress"})
	step("another list", func() { p.SetProbesExcept("/blog") }, Protection{Probes: ProbesBlockExcept, ProbesExcept: "/blog"})
	step("off keeps the list", func() { p.SetProbes(false) }, Protection{Probes: ProbesOffExcept, ProbesExcept: "/blog"})
	step("on", func() { p.SetProbes(true) }, Protection{Probes: ProbesBlockExcept, ProbesExcept: "/blog"})
	step("none", func() { p.SetProbesExcept("") }, Protection{Probes: ProbesBlock})
	step("off", func() { p.SetProbes(false) }, Protection{})
	// The list went missing, so nothing is blocked. Clearing a list that isn't
	// there must not start blocking.
	p = Protection{Probes: ProbesBlockExcept}
	step("clearing a dropped list", func() { p.SetProbesExcept("") }, Protection{})
	// Nor does turning the switch on or off forget that there was a list.
	for _, lost := range []Protection{{Probes: ProbesBlockExcept}, {Probes: ProbesOffExcept}} {
		p = lost
		if !ExceptionsLost(Settings{Protection: &p}) {
			t.Fatalf("%+v: the list is not reported lost", p)
		}
		step("on with the list dropped", func() { p.SetProbes(true) }, Protection{Probes: ProbesBlockExcept})
		step("off with the list dropped", func() { p.SetProbes(false) }, Protection{Probes: ProbesOffExcept})
		step("a new list", func() { p.SetProbesExcept("/blog") }, Protection{Probes: ProbesOffExcept, ProbesExcept: "/blog"})
	}
	for _, kept := range []Protection{{}, {Probes: ProbesBlock}, {Probes: ProbesBlockExcept, ProbesExcept: "/a"}, {Probes: ProbesOffExcept, ProbesExcept: "/a"}} {
		if ExceptionsLost(Settings{Protection: &kept}) {
			t.Fatalf("%+v: reported lost", kept)
		}
	}
	if ExceptionsLost(Settings{}) {
		t.Fatal("no protection block: reported lost")
	}
}

func TestUpdateIfRefusedWritesNothing(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	key, refused := AppKey("bab", "web"), errors.New("refused")
	refuse := func(st *Settings) error {
		st.Protection = &Protection{Mode: ProtectRecordOnly}
		return refused
	}
	if err := UpdateIf(ctx, s, key, refuse); err != refused {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := s.Get(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused update made the object: %v", err)
	}
}
