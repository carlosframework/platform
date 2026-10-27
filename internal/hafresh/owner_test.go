package hafresh_test

import (
	"testing"

	"github.com/carlosframework/platform/internal/hafresh"
)

func TestOwnerRoundTrip(t *testing.T) {
	s := hafresh.OwnerFor(hafresh.Self{Ref: "g-0123456789abcdef0123", IID: "i-0abc"}, 4242, true)
	if s != "box/v1;ref=g-0123456789abcdef0123;iid=i-0abc;pid=4242;ha=1" {
		t.Fatal(s)
	}
	if o, ok := hafresh.ParseOwner(s); !ok || o.IID != "i-0abc" || o.PID != 4242 || !o.HA {
		t.Fatalf("%+v", o)
	}
	for _, bad := range []string{"ip-10-0-0-1:77", "moved:mv_1", "box/v1;ref=a;pid=1;extra=2", "box/v1;iid=i-1;ref=a;pid=1"} {
		if _, ok := hafresh.ParseOwner(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
	if hafresh.OwnerFor(hafresh.Self{Ref: "ie-box"}, 1, false) != "box/v1;ref=ie-box;pid=1" {
		t.Fatal("empty iid kept")
	}
}

// The strict reading beyond the plan's cases: every field has a value,
// pid is a plain positive decimal, ha is only "1", nothing repeats.
func TestParseOwnerIsStrict(t *testing.T) {
	good := map[string]hafresh.Owner{
		"box/v1;ref=ie-box;pid=1":              {Ref: "ie-box", PID: 1},
		"box/v1;ref=ie-box;iid=i-1;pid=77":     {Ref: "ie-box", IID: "i-1", PID: 77},
		"box/v1;ref=ie-box;pid=9;ha=1":         {Ref: "ie-box", PID: 9, HA: true},
		"box/v1;ref=ie-box;iid=i-1;pid=9;ha=1": {Ref: "ie-box", IID: "i-1", PID: 9, HA: true},
	}
	for s, want := range good {
		if o, ok := hafresh.ParseOwner(s); !ok || o != want {
			t.Errorf("%q: %+v %v, want %+v", s, o, ok, want)
		}
		if hafresh.OwnerFor(hafresh.Self{Ref: want.Ref, IID: want.IID}, want.PID, want.HA) != s {
			t.Errorf("%q does not round-trip", s)
		}
	}
	for _, bad := range []string{
		"", "box/v1", "box/v1;", "box/v2;ref=a;pid=1", "box/v1;ref=;pid=1", "box/v1;ref=a;iid=;pid=1",
		"box/v1;ref=a", "box/v1;pid=1", "box/v1;ref=a;pid=0", "box/v1;ref=a;pid=-1", "box/v1;ref=a;pid=+1",
		"box/v1;ref=a;pid=01", "box/v1;ref=a;pid=x", "box/v1;ref=a;pid=1;ha=0", "box/v1;ref=a;pid=1;ha=",
		"box/v1;ref=a;pid=1;ha=1;ha=1", "box/v1;ref=a;ref=b;pid=1", "box/v1;ref=a;pid=1;iid=i-1",
		"box/v1;ref=a;pid=1;", "box/v1;ref=a;;pid=1", "box/v1;ref=a=b;pid=1", "box/v1;ref;pid=1",
		"released/v1;ref=a;iid=i-1",
	} {
		if o, ok := hafresh.ParseOwner(bad); ok {
			t.Errorf("parsed %q as %+v", bad, o)
		}
	}
}

func TestSelfComplete(t *testing.T) {
	full := hafresh.Self{Ref: "a", IID: "i-a", Account: "123456789012", Region: "eu-west-2"}
	if !full.Complete() {
		t.Fatal("all four fields set is incomplete")
	}
	for name, s := range map[string]hafresh.Self{
		"ref":     {IID: "i-a", Account: "123456789012", Region: "eu-west-2"},
		"iid":     {Ref: "a", Account: "123456789012", Region: "eu-west-2"},
		"account": {Ref: "a", IID: "i-a", Region: "eu-west-2"},
		"region":  {Ref: "a", IID: "i-a", Account: "123456789012"},
	} {
		if s.Complete() {
			t.Errorf("without %s: complete", name)
		}
	}
}
