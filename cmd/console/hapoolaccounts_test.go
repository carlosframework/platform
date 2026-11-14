package main

import (
	"slices"
	"testing"
)

// CONSOLE_HA_POOL_ACCOUNTS reaches Config.HAPoolAccounts through
// haPoolAccounts, parsed exactly like CARLOS_SIDECAR_ACCOUNTS: trimmed,
// lower-cased, each a sqid. Unset and the empty string are nil, and nil is
// NOBODY (the opposite of the sidecar list: no account may put a record into
// a restricted pool). Any entry that is not a sqid, and any other value that
// names no sqid, is an error serve stops on (TestServeStopsOnABadHAPoolAccount
// runs that through the binary).
func TestHAPoolAccountsParsesTheList(t *testing.T) {
	for _, tc := range []struct {
		val     string
		want    []string
		wantErr bool
	}{
		{"", nil, false},
		{"  ", nil, true},  // set, but names no sqid: refused, never read as nobody
		{",", nil, true},   // the same
		{" , ", nil, true}, // ditto
		{"bab", []string{"bab"}, false},
		{" BAB , cdef ,", []string{"bab", "cdef"}, false},
		{"bab,ops", nil, true},  // a name, not a sqid: o is not in the alphabet
		{"bab,ab", nil, true},   // too short
		{"bab,b-b", nil, true},  // not a letter
		{"bab;cdef", nil, true}, // wrong separator reads as one bad entry
		{"x1234567890abcdefg", nil, true},
	} {
		got, err := haPoolAccounts(func(k string) string {
			if k != "CONSOLE_HA_POOL_ACCOUNTS" {
				t.Fatalf("read %s", k)
			}
			return tc.val
		})
		if (err != nil) != tc.wantErr {
			t.Errorf("CONSOLE_HA_POOL_ACCOUNTS=%q: err %v, want error %v", tc.val, err, tc.wantErr)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("CONSOLE_HA_POOL_ACCOUNTS=%q: %v, want %v", tc.val, got, tc.want)
		}
		// Unset is nil, not an empty slice: nil is the documented "nobody".
		if tc.val == "" && got != nil {
			t.Errorf("CONSOLE_HA_POOL_ACCOUNTS unset: %#v, want nil (nobody)", got)
		}
	}
}
