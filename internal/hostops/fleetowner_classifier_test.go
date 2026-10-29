package hostops

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestFleetOwnerClassifier: the fleet owner record (rootfs apps Plan 4 D7)
// is a reviewed non-app family. The console creates it, so the family admits
// a create-only Put of accounts/<acct>/fleets/<fleet>.json whose body names
// that account and that fleet. A record a fleet box trusts as its ownership
// proof must never be replaced, deleted, or written for another account
// through this door; the one update admitted, the secrets key append, is
// TestFleetOwnerClassifierAdmitsTheKeyUpdate's.
func TestFleetOwnerClassifier(t *testing.T) {
	ctx := context.Background()
	key := release.FleetOwnerKey("bab", "home")
	body := []byte(`{"fleet":"home","account":"bab","created_at":1761500000}`)
	for _, c := range []struct {
		name   string
		target MutationTarget
	}{
		{"create", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: body}},
		{"create with no created_at", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`{"fleet":"home","account":"bab"}`)}},
		{"a fleet name with digits and a hyphen", MutationTarget{Surface: "bucket", Method: "Put", Key: release.FleetOwnerKey("bab", "edge-2"), After: []byte(`{"fleet":"edge-2","account":"bab"}`)}},
	} {
		got, err := ClassifyMutation(ctx, nil, nil, c.target)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Family != "fleet-owner" || got.NonApp == "" || len(got.Scopes) != 0 || got.MailGate {
			t.Errorf("%s: classified %+v, want non-app family fleet-owner with no scopes", c.name, got)
		}
	}
	long := strings.Repeat("a", 33)
	for _, c := range []struct {
		name   string
		target MutationTarget
	}{
		{"a delete", MutationTarget{Surface: "bucket", Method: "Delete", Key: key, Before: body}},
		{"a delete of an absent record", MutationTarget{Surface: "bucket", Method: "Delete", Key: key}},
		{"a delete if match", MutationTarget{Surface: "bucket", Method: "DeleteIfMatch", Key: key, ETag: "x"}},
		{"a delete carrying a matching body", MutationTarget{Surface: "bucket", Method: "Delete", Key: key, After: body}},
		{"a put with an ETag over no read body", MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "x", After: body}},
		{"a replacing put", MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "x", Before: body, After: body}},
		{"a put over an existing record", MutationTarget{Surface: "bucket", Method: "Put", Key: key, Before: body, After: body}},
		{"a body naming another account", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`{"fleet":"home","account":"cdef"}`)}},
		{"a body naming another fleet", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`{"fleet":"away","account":"bab"}`)}},
		{"a body naming no account", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`{"fleet":"home"}`)}},
		{"a body naming no fleet", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`{"account":"bab"}`)}},
		{"no body", MutationTarget{Surface: "bucket", Method: "Put", Key: key}},
		{"a body that is not JSON", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`home bab`)}},
		{"a body with an unknown field", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`{"fleet":"home","account":"bab","apps":["shop"]}`)}},
		{"a body with a trailing value", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`{"fleet":"home","account":"bab"} {}`)}},
		{"a body that is an array", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`[{"fleet":"home","account":"bab"}]`)}},
		{"a key with a subdirectory", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/x/home.json", After: body}},
		{"a key below the record", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/home.json/x", After: body}},
		{"the fleets prefix itself", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/", After: body}},
		{"an empty fleet name", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/.json", After: []byte(`{"fleet":"","account":"bab"}`)}},
		{"an upper-case fleet name", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/Home.json", After: []byte(`{"fleet":"Home","account":"bab"}`)}},
		{"a fleet name with a dot", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/ho.me.json", After: []byte(`{"fleet":"ho.me","account":"bab"}`)}},
		{"a fleet name of 33 characters", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/" + long + ".json", After: []byte(`{"fleet":"` + long + `","account":"bab"}`)}},
		{"no .json suffix", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/home", After: []byte(`{"fleet":"home","account":"bab"}`)}},
		{"a lookalike suffix", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleets/home.json.bak", After: body}},
		{"an invalid account", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/BAB/fleets/home.json", After: []byte(`{"fleet":"home","account":"BAB"}`)}},
		{"an account traversal", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/../fleets/home.json", After: []byte(`{"fleet":"home","account":".."}`)}},
		{"a lookalike directory", MutationTarget{Surface: "bucket", Method: "Put", Key: "accounts/bab/fleet/home.json", After: body}},
	} {
		if got, err := ClassifyMutation(ctx, nil, nil, c.target); !errors.Is(err, ErrUnclassified) {
			t.Errorf("%s: classified %+v, err %v; want ErrUnclassified", c.name, got, err)
		}
	}
	// The family's own function admits nothing outside its key, whatever
	// routed it there: an app key carrying a matching body stays refused.
	for _, k := range []string{"apps/bab/home/fleets/home.json", "accounts/bab/account.json", "accounts/bab/limits.json", "control/fleets/home.json", "control/bab/fleets/home.json", "usage/bab/fleets/home.json"} {
		if got, err := classifyFleetOwner(MutationTarget{Surface: "bucket", Method: "Put", Key: k, After: body}); !errors.Is(err, ErrUnclassified) {
			t.Errorf("classifyFleetOwner(%s): classified %+v, err %v; want ErrUnclassified", k, got, err)
		}
	}
}

// The fleet secrets key (spec §5.1, plan ruling R-4): the console appends a
// registered key's fingerprint to the owner record, under If-Match on the
// record it read. Fingerprints used below are the real shape, "sha256:" and
// 64 lowercase hex characters.
var (
	ownerFPA = "sha256:" + strings.Repeat("a", 64)
	ownerFPB = "sha256:" + strings.Repeat("b", 64)
	ownerFPC = "sha256:" + strings.Repeat("c", 64)
)

func ownerRecord(fleet, acct string, createdAt int64, fps ...string) []byte {
	b := `{"fleet":"` + fleet + `","account":"` + acct + `"`
	if createdAt != 0 {
		b += `,"created_at":` + strconv.FormatInt(createdAt, 10)
	}
	if len(fps) > 0 {
		b += `,"secrets_key_fps":["` + strings.Join(fps, `","`) + `"]`
	}
	return []byte(b + "}")
}

// TestFleetOwnerClassifierAdmitsTheKeyUpdate: the two shapes the key door
// writes. A missing record is created already listing the key, and an
// existing one gains the key at the end of its list, everything else equal.
func TestFleetOwnerClassifierAdmitsTheKeyUpdate(t *testing.T) {
	ctx := context.Background()
	key := release.FleetOwnerKey("bab", "home")
	for _, c := range []struct {
		name   string
		target MutationTarget
	}{
		{"a create listing the key", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: ownerRecord("home", "bab", 1761500000, ownerFPA)}},
		{"the first key on a record from before keys", MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "e1", Before: ownerRecord("home", "bab", 1761500000), After: ownerRecord("home", "bab", 1761500000, ownerFPA)}},
		{"a second key appended", MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "e2", Before: ownerRecord("home", "bab", 1761500000, ownerFPA), After: ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPB)}},
		{"a record with no created_at", MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "e3", Before: ownerRecord("home", "bab", 0, ownerFPA), After: ownerRecord("home", "bab", 0, ownerFPA, ownerFPB)}},
	} {
		got, err := ClassifyMutation(ctx, nil, nil, c.target)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Family != "fleet-owner" || got.NonApp == "" || len(got.Scopes) != 0 || got.MailGate {
			t.Errorf("%s: classified %+v, want non-app family fleet-owner with no scopes", c.name, got)
		}
	}
}

// TestFleetOwnerClassifierRefusesOtherChanges: an update that does anything
// but append fingerprints is refused, so the record a fleet box trusts for
// its ownership still never changes owner, and a registered key is never
// dropped from the list direct mode checks.
func TestFleetOwnerClassifierRefusesOtherChanges(t *testing.T) {
	ctx := context.Background()
	key := release.FleetOwnerKey("bab", "home")
	old := ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPB)
	put := func(before, after []byte) MutationTarget {
		return MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "e", Before: before, After: after}
	}
	for _, c := range []struct {
		name   string
		target MutationTarget
	}{
		{"the same list again", put(old, old)},
		{"a key removed", put(old, ownerRecord("home", "bab", 1761500000, ownerFPA))},
		{"every key removed", put(old, ownerRecord("home", "bab", 1761500000))},
		{"a key replaced", put(old, ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPC))},
		{"the list reordered", put(old, ownerRecord("home", "bab", 1761500000, ownerFPB, ownerFPA))},
		{"a key inserted before the others", put(old, ownerRecord("home", "bab", 1761500000, ownerFPC, ownerFPA, ownerFPB))},
		{"a key listed twice", put(old, ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPB, ownerFPA))},
		{"a fingerprint of the wrong shape", put(old, ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPB, "sha256:abc"))},
		{"an upper-case fingerprint", put(old, ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPB, "sha256:"+strings.Repeat("C", 64)))},
		{"an empty fingerprint", put(old, ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPB, ""))},
		{"the account changed", put(old, ownerRecord("home", "cdef", 1761500000, ownerFPA, ownerFPB, ownerFPC))},
		{"the fleet changed", put(old, ownerRecord("away", "bab", 1761500000, ownerFPA, ownerFPB, ownerFPC))},
		{"created_at changed", put(old, ownerRecord("home", "bab", 1761500001, ownerFPA, ownerFPB, ownerFPC))},
		{"created_at dropped", put(old, ownerRecord("home", "bab", 0, ownerFPA, ownerFPB, ownerFPC))},
		{"an old record naming another account", put(ownerRecord("home", "cdef", 1761500000, ownerFPA), ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPB))},
		{"an old record that is not a record", put([]byte(`nope`), ownerRecord("home", "bab", 1761500000, ownerFPA))},
		{"an old record with an unknown field", put([]byte(`{"fleet":"home","account":"bab","apps":["shop"]}`), ownerRecord("home", "bab", 0, ownerFPA))},
		{"a new record with an unknown field", put(old, []byte(`{"fleet":"home","account":"bab","created_at":1761500000,"secrets_key_fps":["`+ownerFPA+`","`+ownerFPB+`","`+ownerFPC+`"],"apps":["shop"]}`))},
		{"an update with no ETag", MutationTarget{Surface: "bucket", Method: "Put", Key: key, Before: old, After: ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPB, ownerFPC)}},
		{"an ETag with no old record", MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "e", After: ownerRecord("home", "bab", 1761500000, ownerFPA)}},
		{"a create listing a bad fingerprint", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: ownerRecord("home", "bab", 1761500000, "fp-a")}},
		{"a create listing a key twice", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: ownerRecord("home", "bab", 1761500000, ownerFPA, ownerFPA)}},
		{"a delete of a record with keys", MutationTarget{Surface: "bucket", Method: "Delete", Key: key, ETag: "e", Before: old}},
		{"a delete if match of a record with keys", MutationTarget{Surface: "bucket", Method: "DeleteIfMatch", Key: key, ETag: "e", Before: old}},
	} {
		if got, err := ClassifyMutation(ctx, nil, nil, c.target); !errors.Is(err, ErrUnclassified) {
			t.Errorf("%s: classified %+v, err %v; want ErrUnclassified", c.name, got, err)
		}
	}
}
