package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// TestCoordinatorStoreRefusalCarriesRecord is #511 F11 at the trusted store
// adapter: a step the writer refuses comes back with the record's attempt
// as the same call read it, still ErrFenced to every caller.
func TestCoordinatorStoreRefusalCarriesRecord(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	rec := provision.Record{Schema: 1, Account: "acme", App: "shop", Host: "shop.example.com", Slug: "shop", Pool: "shop", Channel: "stable", Region: "ie", CreatedAt: time.Now(), CreatedBy: "test"}
	if err := provision.CreateRecord(ctx, store, rec); err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
	adapter := &replicaCoordinatorStore{store: store}
	reply, err := adapter.coordinator(ctx, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"})
	if err != nil {
		t.Fatal(err)
	}
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	var deploy replicas.Deploy
	for _, op := range []string{"begin", "releasing", "released"} {
		if deploy, err = adapter.releaseState(ctx, id, replicas.ReleaseChange{Op: op, ID: "deploy", Term: reply.Lease.Term, Revision: deploy.Revision, Target: target}); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
	}
	for _, change := range []replicas.ReleaseChange{
		{Op: "begin", ID: "deploy", Term: reply.Lease.Term, Target: target},                                  // a nil observation
		{Op: "unknown", ID: "deploy", Term: reply.Lease.Term, Target: target, Revision: deploy.Revision - 1}, // a releasing one
	} {
		_, err = adapter.releaseState(ctx, id, change)
		var refused *replicas.ReleaseRefused
		if !errors.As(err, &refused) || !errors.Is(err, replicas.ErrFenced) && !errors.Is(err, replicas.ErrInvalid) {
			t.Fatalf("%s refusal: %v", change.Op, err)
		}
		if refused.Current == nil || refused.Current.Phase != "released" || refused.Current.Revision != deploy.Revision {
			t.Fatalf("%s refusal record: %+v", change.Op, refused.Current)
		}
	}
}

// TestCoordinatorAPIRefusalCarriesRecord: the console API adapter reads the
// record a 409 names; a 409 without one (an older console) is ErrFenced.
func TestCoordinatorAPIRefusalCarriesRecord(t *testing.T) {
	current := replicas.Deploy{ID: "deploy", Incarnation: "life", Phase: "released", Revision: 3, Target: replicas.Build{Version: "v1", Digest: "d"}}
	for _, tc := range []struct {
		name string
		body any
		want bool
	}{
		{"names the record", map[string]any{"error": "changed", "refused": true, "replica_deploy": current}, true},
		{"older console", map[string]any{"error": "changed"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Carlos-Version", "test")
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(tc.body)
			}))
			defer server.Close()
			api := &replicaCoordinatorAPI{base: server.URL, client: server.Client()}
			_, err := api.releaseState(context.Background(), replicas.Identity{Account: "acme", App: "shop", Host: "shop.example.com", Incarnation: "life"}, replicas.ReleaseChange{Op: "begin", ID: "deploy"})
			var refused *replicas.ReleaseRefused
			if !errors.Is(err, replicas.ErrFenced) || errors.As(err, &refused) != tc.want {
				t.Fatalf("%v", err)
			}
			if tc.want && (refused.Current == nil || refused.Current.ID != current.ID || refused.Current.Phase != current.Phase || refused.Current.Revision != current.Revision || refused.Current.Target != current.Target) {
				t.Fatalf("record %+v", refused.Current)
			}
		})
	}
}
