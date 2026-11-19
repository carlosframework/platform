package hafresh

import (
	"slices"
	"testing"
)

// Slice 0 (storage generations spec §9): a lock body's carlos_ keys this
// binary does not know are listed, sorted; keys it knows, and keys outside
// the carlos_ namespace (Litestream may add its own), are not. Storage
// generations' own carlos_generation and carlos_release_g are known.
func TestDecodeLockListsUnknownCarlosFields(t *testing.T) {
	v, err := DecodeLock([]byte(`{"generation":3,"expires_at":"2026-11-17T00:00:00Z","owner":"box/v1;ref=a;iid=i-1;pid=1;ha=1","carlos_generation":"g-00000000000000000003","carlos_future":"x","x_other":1}`), "e1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.Unknown, []string{"carlos_future"}) {
		t.Fatalf("Unknown %q, want [carlos_future]", v.Unknown)
	}
	for body, want := range map[string][]string{
		// Every key this binary knows, carlos_release included.
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"released/v1;ref=a","carlos_release":{"v":1,"box":"a"}}`: nil,
		// The storage-generations fields are this binary's own.
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"released/v1;ref=a;gen=1","carlos_release_g":{"v":1,"box":"a"}}`: nil,
		// Sorted, and a null value is still a field.
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"released/v1;ref=a;gen=1","carlos_release_g":{"v":1},"carlos_zeta":null,"carlos_future":null}`: {"carlos_future", "carlos_zeta"},
		// Prefix-exact: neither "carlos" alone nor "Carlos_x" is a carlos_ key.
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"ip-10-0-0-1:77","carlos":1,"Carlos_x":1}`: nil,
	} {
		v, err := DecodeLock([]byte(body), "")
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if !slices.Equal(v.Unknown, want) {
			t.Errorf("%s: Unknown %q, want %q", body, v.Unknown, want)
		}
	}
}
