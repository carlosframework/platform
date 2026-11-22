package console

import (
	"context"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// A private store declared under a manifest with store_versioning is born
// versioned: its bucket is versioned by the grant that makes it, before the
// instance gets a credential (store versioning spec §6.3).
func TestPrivateStoreBornVersioned(t *testing.T) {
	fx, fake, token, _ := privateStorageFixture(t, "code-priv-versioned")
	fx.srv.cfg.StoreDeployment.Versioning = true
	m := privateManifest()
	m.StoreVersioning = true
	enableInstances(t, fx, "titogo", m)

	if status, out := createInstance(t, fx, token, `{"host":"acme.go.tito.io","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", status, out)
	}
	rec := envStore(t, fx, "acme")
	if rec == nil || rec.Versioning == nil || !rec.Versioning.Enabled || rec.Versioning.KeepDays != 30 {
		t.Fatalf("acme store versioning = %+v", rec)
	}
	if b := fake.VersioningOf("carlos-bab-titogo-acme"); b.Status != "Enabled" || b.KeepDays != 30 {
		t.Fatalf("bucket = %+v, want Enabled with 30 days kept", b)
	}
}

// Without the manifest flag a private store is what it always was.
func TestPrivateStoreNotVersionedByDefault(t *testing.T) {
	fx, fake, token, _ := privateStorageFixture(t, "code-priv-unversioned")
	fx.srv.cfg.StoreDeployment.Versioning = true
	enableInstances(t, fx, "titogo", privateManifest())
	if status, out := createInstance(t, fx, token, `{"host":"acme.go.tito.io","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", status, out)
	}
	if rec := envStore(t, fx, "acme"); rec == nil || rec.Versioning != nil {
		t.Fatalf("acme store = %+v, want no versioning block", rec)
	}
	if b := fake.VersioningOf("carlos-bab-titogo-acme"); b.Status != "" {
		t.Fatalf("bucket = %+v", b)
	}
}

// A manifest asking for versioning on a deployment that can no longer give
// it refuses the create rather than handing out an unversioned store.
func TestPrivateStoreVersioningRefusedWhenSwitchedOff(t *testing.T) {
	fx, fake, token, _ := privateStorageFixture(t, "code-priv-versioned-off")
	m := privateManifest()
	m.StoreVersioning = true
	enableInstances(t, fx, "titogo", m)
	status, out := createInstance(t, fx, token, `{"host":"acme.go.tito.io","region":"ie"}`)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("create = %d %s, want 503", status, out)
	}
	if len(fake.Buckets) != 0 {
		t.Fatalf("the refused create made buckets: %v", fake.Buckets)
	}
}

// The enable door: turning store_versioning on needs a deployment that can
// version stores; turning it off never is refused; an enable that does not
// name it keeps it.
func TestEnableStoreVersioning(t *testing.T) {
	fx, _, token, _ := privateStorageFixture(t, "code-priv-enable-versioning")
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	enableInstances(t, fx, "titogo", provision.Manifest{Schema: 1, App: "titogo", Domain: "bab.oncarlos.test", PrivateStorage: true})
	manifest := func() *provision.Manifest {
		m, err := provision.GetManifest(context.Background(), fx.rel, "bab", "titogo")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	if status, _, out := rawReq(t, http.MethodPut, enableURL(fx, "bab", "titogo"), token, `{"store_versioning":true}`); status != http.StatusServiceUnavailable {
		t.Fatalf("enable on, not switched on = %d %s, want 503", status, out)
	}
	if manifest().StoreVersioning {
		t.Fatal("the refused enable wrote the flag")
	}
	fx.srv.cfg.StoreDeployment.Versioning = true
	if status, _, out := rawReq(t, http.MethodPut, enableURL(fx, "bab", "titogo"), token, `{"store_versioning":true}`); status != http.StatusOK {
		t.Fatalf("enable on = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPut, enableURL(fx, "bab", "titogo"), token, `{"channel":"beta"}`); status != http.StatusOK {
		t.Fatalf("enable channel = %d %s", status, out)
	}
	if !manifest().StoreVersioning {
		t.Fatal("a channel-only enable dropped store_versioning")
	}
	fx.srv.cfg.StoreDeployment.Versioning = false
	if status, _, out := rawReq(t, http.MethodPut, enableURL(fx, "bab", "titogo"), token, `{"store_versioning":false}`); status != http.StatusOK {
		t.Fatalf("enable off = %d %s, want 200 whatever the deployment says", status, out)
	}
	if manifest().StoreVersioning {
		t.Fatal("the flag survived being turned off")
	}
}
