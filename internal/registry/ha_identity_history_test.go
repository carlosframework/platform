package registry

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestDepartureIdentityIncarnations(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprint(remote), func(t *testing.T) {
			var r *Registry
			if remote {
				r, _ = remoteTestRegistry(t)
			} else {
				r, _ = adoptRegistry(t)
			}
			first := HABoxIdentity{Ref: "box", IID: "i-12345678", Account: "111122223333", Region: "eu-west-1", Raw: []byte("first")}
			first.Digest = fmt.Sprintf("%x", sha256.Sum256(first.Raw))
			first.Observation.EdgesETag = "old"
			second := first
			second.Raw = []byte("second")
			second.IID = "i-87654321"
			second.Digest = fmt.Sprintf("%x", sha256.Sum256(second.Raw))
			second.Observation.EdgesETag = "new"
			for _, b := range []HABoxIdentity{first, second} {
				if err := r.SaveHAIdentity(t.Context(), b); err != nil {
					t.Fatal(err)
				}
			}
			// Delayed observations cannot change historical evidence or make it latest.
			stale := first
			stale.Observation.EdgesETag = "stale"
			_ = r.SaveHAIdentity(t.Context(), stale)
			for _, q := range []struct {
				ref, iid string
				want     HABoxIdentity
			}{{"box", "", second}, {"box", first.IID, first}, {"", first.IID, first}, {"box", second.IID, second}} {
				got, ok, err := r.HAIdentity(t.Context(), q.ref, q.iid)
				if err != nil || !ok || !reflect.DeepEqual(got, q.want) {
					t.Fatalf("query %s/%s: %+v %v", q.ref, q.iid, got, err)
				}
			}
			for _, bad := range []HABoxIdentity{func() HABoxIdentity { b := first; b.Ref = "alias"; return b }(), func() HABoxIdentity { b := first; b.IID = "i-99999999"; return b }(), func() HABoxIdentity { b := first; b.Account = "999999999999"; return b }(), func() HABoxIdentity {
				b := first
				b.Raw = []byte("changed")
				b.Digest = fmt.Sprintf("%x", sha256.Sum256(b.Raw))
				return b
			}()} {
				if err := r.SaveHAIdentity(t.Context(), bad); err == nil {
					t.Fatalf("mutated binding accepted: %+v", bad)
				}
			}
		})
	}
}

func TestDepartureIdentityMigration(t *testing.T) {
	r, path := adoptRegistry(t)
	b := HABoxIdentity{Ref: "fixed", IID: "i-12345678", Account: "111122223333", Region: "eu-west-1", Raw: []byte("legacy")}
	b.Digest = fmt.Sprintf("%x", sha256.Sum256(b.Raw))
	b.Observation.EdgesETag = "retained"
	body, _ := json.Marshal(b)
	if _, err := r.sql.Exec(`DROP TABLE ha_box_identities; CREATE TABLE ha_box_identities(ref TEXT PRIMARY KEY,iid TEXT NOT NULL UNIQUE,body BLOB NOT NULL); INSERT INTO ha_box_identities(ref,iid,body) VALUES(?,?,?)`, b.Ref, b.IID, body); err != nil {
		t.Fatal(err)
	}
	r.Close()
	for range 2 {
		var err error
		r, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		got, ok, err := r.HAIdentity(t.Context(), b.Ref, b.IID)
		if err != nil || !ok || !reflect.DeepEqual(got, b) {
			t.Fatalf("migration changed evidence: %+v %v", got, err)
		}
		replacement := b
		replacement.IID = "i-87654321"
		replacement.Raw = []byte("replacement")
		replacement.Digest = fmt.Sprintf("%x", sha256.Sum256(replacement.Raw))
		if err = r.SaveHAIdentity(t.Context(), replacement); err != nil {
			t.Fatal(err)
		}
		r.Close()
	}
}
