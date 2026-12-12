package apppolicy

import (
	"encoding/json"
	"errors"
	"testing"
)

// Names (#1732) validate in their stored form, sorted and unique, and
// count with the addresses toward the 8-entry limit; the column carries
// them as empty tokens after the addresses.
func TestValidateEgressNames(t *testing.T) {
	ok := Policy{V: 1, EgressAllow: []string{"10.0.40.96"}, EgressNames: []string{"a.example.com", "red.abc.euw1.cache.amazonaws.com"}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	if got, want := ok.EgressColumn(), "10.0.40.96 a.example.com= red.abc.euw1.cache.amazonaws.com="; got != want {
		t.Fatalf("EgressColumn = %q, want %q", got, want)
	}
	for name, p := range map[string]Policy{
		"upper case":       {V: 1, EgressNames: []string{"A.example.com"}},
		"trailing dot":     {V: 1, EgressNames: []string{"a.example.com."}},
		"unsorted":         {V: 1, EgressNames: []string{"b.example.com", "a.example.com"}},
		"duplicate":        {V: 1, EgressNames: []string{"a.example.com", "a.example.com"}},
		"port":             {V: 1, EgressNames: []string{"a.example.com:6379"}},
		"an address":       {V: 1, EgressNames: []string{"10.0.0.1"}},
		"nine entries":     {V: 1, EgressAllow: []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5"}, EgressNames: []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com"}},
		"single label":     {V: 1, EgressNames: []string{"redis"}},
		"names on a token": {V: 1, EgressNames: []string{"a.example.com=10.0.0.1"}},
	} {
		if err := p.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
}

// An older box's decoder has no egress_names field: it reads a policy with
// names as the same policy without them, which still validates, so the
// box keeps the app's addresses rather than failing closed.
func TestEgressNamesDecodeAwayOnAnOlderBox(t *testing.T) {
	p := Policy{V: 1, Account: "acct", App: "shop", EgressAllow: []string{"10.0.40.96"}, EgressNames: []string{"red.example.com"}}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		V           int      `json:"v"`
		EgressAllow []string `json:"egress_allow,omitempty"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	asOld := Policy{V: old.V, EgressAllow: old.EgressAllow}
	if err := asOld.Validate(); err != nil || len(asOld.EgressAllow) != 1 {
		t.Fatalf("older box's view %+v: %v", asOld, err)
	}
}
