package registry

import (
	"context"
	"errors"
	"testing"
)

// The account write lands only on the row the caller listed: the same
// hostname, app and account. Anything else about it may have moved on.
func TestSetAccountIfUnchanged(t *testing.T) {
	reg := openTestRegistry(t)
	mustUpsert(t, reg, legacyRow())
	stored := mustRoute(t, reg, importHost)
	for name, change := range map[string]func(*Route){
		"another app":     func(r *Route) { r.App = "other" },
		"another account": func(r *Route) { r.Account = "cac" },
		"no account":      func(r *Route) { r.Account = "" },
		"from a record":   func(r *Route) { r.Provisioned = true },
		"another host":    func(r *Route) { r.Host = "nobody.example.com" },
	} {
		listed := stored
		change(&listed)
		if changed, err := reg.SetAccountIfUnchanged(context.Background(), listed, "bbw"); err != nil || changed {
			t.Errorf("%s: changed %v err %v, want neither", name, changed, err)
		}
	}
	if got := mustRoute(t, reg, importHost); got != stored {
		t.Fatalf("the row changed: %+v", got)
	}
	listed := stored
	listed.Version, listed.DNSStatus = "v0", "elsewhere"
	if changed, err := reg.SetAccountIfUnchanged(context.Background(), listed, "bbw"); err != nil || !changed {
		t.Fatalf("the row as listed: changed %v err %v", changed, err)
	}
	want := stored
	want.Account = "bbw"
	if got := mustRoute(t, reg, importHost); got != want {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	remote, _ := remoteTestRegistry(t)
	if _, err := remote.SetAccountIfUnchanged(context.Background(), stored, "bbw"); !errors.Is(err, errRemoteMethod) {
		t.Fatalf("through root's child = %v, want errRemoteMethod", err)
	}
}
