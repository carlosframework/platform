package hostops

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestClassifyAppPolicyIsExact: an app's operator policy,
// control/app-policy/<acct>/<app>.json (#328, #329, spec §3), is a reviewed
// family scoped to exactly its app, put and deleted; nothing else under
// control/app-policy/ is.
func TestClassifyAppPolicyIsExact(t *testing.T) {
	ctx := context.Background()
	key := release.AppPolicyKey("bab", "shop")
	for _, c := range []struct {
		name   string
		target MutationTarget
	}{
		{"policy put", MutationTarget{Surface: "bucket", Method: "Put", Key: key, After: []byte(`{}`)}},
		{"policy put over an existing one", MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "x", Before: []byte(`{}`), After: []byte(`{}`)}},
		{"policy delete", MutationTarget{Surface: "bucket", Method: "Delete", Key: key}},
	} {
		got, err := ClassifyMutation(ctx, nil, nil, c.target)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Family != "app-policy" || got.NonApp != "" || got.MailGate ||
			len(got.Scopes) != 1 || got.Scopes[0] != (AppScope{"bab", "shop"}) {
			t.Errorf("%s: classified %+v, want family app-policy scoped to exactly {bab shop}", c.name, got)
		}
	}
	for _, c := range []struct {
		name   string
		target MutationTarget
	}{
		{"an invalid account", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/app-policy/BAB!/shop.json", After: []byte(`{}`)}},
		{"an invalid app", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/app-policy/bab/Shop!.json", After: []byte(`{}`)}},
		{"an empty app", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/app-policy/bab/.json", After: []byte(`{}`)}},
		{"a fifth segment", MutationTarget{Surface: "bucket", Method: "Put", Key: key + "/x", After: []byte(`{}`)}},
		{"another suffix", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/app-policy/bab/shop.txt", After: []byte(`{}`)}},
		{"the account alone", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/app-policy/bab", After: []byte(`{}`)}},
		{"the prefix alone", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/app-policy/", After: []byte(`{}`)}},
		{"a delete of the account", MutationTarget{Surface: "bucket", Method: "Delete", Key: "control/app-policy/bab"}},
		{"a delete-if-match", MutationTarget{Surface: "bucket", Method: "DeleteIfMatch", Key: key, ETag: "x"}},
	} {
		got, err := ClassifyMutation(ctx, nil, nil, c.target)
		if !errors.Is(err, ErrUnclassified) && !errors.Is(err, ErrIdentity) {
			t.Errorf("%s: classified %+v, err %v; want ErrUnclassified or ErrIdentity", c.name, got, err)
		}
	}
}
