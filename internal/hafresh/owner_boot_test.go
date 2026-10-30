package hafresh_test

import (
	"testing"

	"github.com/carlosframework/platform/internal/hafresh"
)

// #451: a legacy owner names the kernel boot it was written under, so a
// box can recognise the lock its own previous boot left. An HA owner
// never does: an older binary reading an HA owner with an extra field
// would take it for a legacy one.
func TestOwnerForWritesBootOnlyWhenLegacy(t *testing.T) {
	s := hafresh.Self{Ref: "r", IID: "i-1", Boot: "b1"}
	for _, c := range []struct {
		self hafresh.Self
		ha   bool
		want string
	}{
		{s, false, "box/v1;ref=r;iid=i-1;pid=7;boot=b1"},
		{s, true, "box/v1;ref=r;iid=i-1;pid=7;ha=1"},
		{hafresh.Self{Ref: "r"}, false, "box/v1;ref=r;pid=7"},
	} {
		if got := hafresh.OwnerFor(c.self, 7, c.ha); got != c.want {
			t.Errorf("OwnerFor(%+v, ha=%v) = %q, want %q", c.self, c.ha, got, c.want)
		}
	}
}

func TestParseOwnerBoot(t *testing.T) {
	s := "box/v1;ref=r;iid=i-1;pid=7;boot=b1"
	o, ok := hafresh.ParseOwner(s)
	if want := (hafresh.Owner{Ref: "r", IID: "i-1", PID: 7, Boot: "b1"}); !ok || o != want {
		t.Fatalf("%q: %+v %v, want %+v", s, o, ok, want)
	}
	for _, bad := range []string{
		"box/v1;ref=r;pid=7;boot=b1;ha=1", // boot only on legacy owners
		"box/v1;ref=r;pid=7;ha=1;boot=b1",
		"box/v1;ref=r;pid=7;boot=",
		"box/v1;ref=r;pid=7;boot=b1;boot=b2",
		"box/v1;ref=r;boot=b1;pid=7",
	} {
		if o, ok := hafresh.ParseOwner(bad); ok {
			t.Errorf("parsed %q as %+v", bad, o)
		}
	}
	v := hafresh.View{Lock: hafresh.Lock{Owner: s}}
	if v.HAOn() {
		t.Fatal("a legacy owner with a boot reads as HA")
	}
}

func TestPreviousBoot(t *testing.T) {
	self := hafresh.Self{Ref: "r", IID: "i-1", Boot: "b2"}
	for _, c := range []struct {
		name string
		o    hafresh.Owner
		self hafresh.Self
		want bool
	}{
		{"this box, earlier boot", hafresh.Owner{Ref: "r", IID: "i-1", PID: 41, Boot: "b1"}, self, true},
		{"this boot (agent restart)", hafresh.Owner{Ref: "r", IID: "i-1", PID: 41, Boot: "b2"}, self, false},
		{"another instance", hafresh.Owner{Ref: "r", IID: "i-2", PID: 41, Boot: "b1"}, self, false},
		{"another ref", hafresh.Owner{Ref: "x", IID: "i-1", PID: 41, Boot: "b1"}, self, false},
		{"owner without iid", hafresh.Owner{Ref: "r", PID: 41, Boot: "b1"}, self, false},
		{"owner from an older binary", hafresh.Owner{Ref: "r", IID: "i-1", PID: 41}, self, false},
		{"HA owner", hafresh.Owner{Ref: "r", IID: "i-1", PID: 41, Boot: "b1", HA: true}, self, false},
		{"self without iid", hafresh.Owner{Ref: "r", IID: "i-1", PID: 41, Boot: "b1"}, hafresh.Self{Ref: "r", Boot: "b2"}, false},
		{"self without boot", hafresh.Owner{Ref: "r", IID: "i-1", PID: 41, Boot: "b1"}, hafresh.Self{Ref: "r", IID: "i-1"}, false},
	} {
		if got := hafresh.PreviousBoot(c.o, c.self); got != c.want {
			t.Errorf("%s: PreviousBoot = %v, want %v", c.name, got, c.want)
		}
	}
}
