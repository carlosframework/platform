package main

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func TestPickAccount(t *testing.T) {
	accts := []registry.Account{
		{ID: 1, Sqid: "bab", Name: "ops"},
		{ID: 2, Sqid: "bah", Name: "amadan"},
		{ID: 3, Sqid: "bad", Name: "amadan"},
		{ID: 4, Sqid: "baf", Name: "bah"}, // name collides with #2's sqid
	}
	if got, err := pickAccount(accts, "bab"); err != nil || got != "bab" {
		t.Errorf("sqid: %q, %v", got, err)
	}
	if got, err := pickAccount(accts, "ops"); err != nil || got != "bab" {
		t.Errorf("unique name: %q, %v", got, err)
	}
	if got, err := pickAccount(accts, "OPS"); err != nil || got != "bab" {
		t.Errorf("case-insensitive name: %q, %v", got, err)
	}
	// A sqid nobody has materialized passes through — a fresh box may not
	// have reconciled, and CI has no registry at all.
	if got, err := pickAccount(accts, "zzz"); err != nil || got != "zzz" {
		t.Errorf("passthrough sqid: %q, %v", got, err)
	}
	if _, err := pickAccount(accts, "not-a-sqid-or-name"); err == nil {
		t.Error("unresolvable non-sqid name must error")
	}
	// The two ambiguity shapes: a shared name, and a name/sqid collision.
	// Both must refuse, and the fix-up named must be -account-id.
	for _, want := range []string{"amadan", "bah"} {
		_, err := pickAccount(accts, want)
		if err == nil || !strings.Contains(err.Error(), "-account-id") {
			t.Errorf("pickAccount(%q) = %v, want ambiguity error naming -account-id", want, err)
		}
	}
	if _, err := pickAccount(accts, "bah"); err == nil ||
		!strings.Contains(err.Error(), "bah") || !strings.Contains(err.Error(), "baf") {
		t.Error("name/sqid conflict error must list both candidates")
	}
}

func TestApiAccountExact(t *testing.T) {
	acct, id := "ops", "bah"
	a := apiAccount(&acct, &id)
	if a.Seg != "bah" || !a.Exact {
		t.Errorf("apiAccount with -account-id = %+v, want {bah true}", a)
	}
	id = ""
	a = apiAccount(&acct, &id)
	if a.Seg != "ops" || a.Exact {
		t.Errorf("apiAccount without -account-id = %+v, want {ops false}", a)
	}
	if p := apiPath(apiAcct{Seg: "bah", Exact: true}, "web", "/channels"); !strings.HasSuffix(p, "?exact=sqid") {
		t.Errorf("apiPath exact = %q, want ?exact=sqid suffix", p)
	}
	if p := apiPath(apiAcct{Seg: "ops"}, "web", "/channels"); strings.Contains(p, "exact") {
		t.Errorf("apiPath non-exact = %q, must carry no exact param", p)
	}
}
