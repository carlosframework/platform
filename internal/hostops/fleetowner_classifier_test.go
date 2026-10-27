package hostops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestFleetOwnerClassifier: the fleet owner record (rootfs apps Plan 4 D7)
// is a reviewed non-app family. The console only ever creates it, so the
// family admits exactly one shape: a create-only Put of
// accounts/<acct>/fleets/<fleet>.json whose body names that account and
// that fleet. A record a fleet box trusts as its ownership proof must never
// be replaced, deleted, or written for another account through this door.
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
