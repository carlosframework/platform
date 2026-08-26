package edge

import (
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/registry"
)

// #300: the home map exposes the deployment's exact names, and a changed
// name set wakes whoever asked (the wildcard manager).
func TestHomeMapHostsAndWakeOnChange(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"own.acct.apps.test":{"role":"home"}}}`)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"cribado.bad.apps.test":{"role":"home"},"*.catch.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	woke := 0
	m.setHostsWake(func() { woke++ })
	refreshHomeMap(t, m)
	if got, want := m.Hosts(), []string{"cribado.bad.apps.test"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Hosts = %v; want %v (own box excluded, catch-all excluded)", got, want)
	}
	if woke != 1 {
		t.Fatalf("first fold woke %d times; want 1", woke)
	}
	refreshHomeMap(t, m) // unchanged: no wake
	if woke != 1 {
		t.Fatalf("an unchanged refresh woke the manager (%d)", woke)
	}
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"3.3.3.3","hosts":{"cribado.bad.apps.test":{"role":"home"},"*.catch.test":{"role":"home"}}}`)
	refreshHomeMap(t, m) // home moved, names did not: no wake
	if woke != 1 {
		t.Fatalf("a moved home woke the manager (%d)", woke)
	}
	putJSON(t, s, "control/edges/carol.json", `{"v":1,"box":"carol","eip":"4.4.4.4","hosts":{"new.bae.apps.test":{"role":"home"}}}`)
	refreshHomeMap(t, m)
	if woke != 2 {
		t.Fatalf("a new remote host did not wake the manager (%d)", woke)
	}
	var nilMap *homeMap
	if nilMap.Hosts() != nil {
		t.Fatal("nil map must report no hosts")
	}
	nilMap.setHostsWake(func() {}) // no panic
}

// deploymentHosts is this box's routes plus the home map's names, deduped.
func TestDeploymentHostsUnionsTheHomeMap(t *testing.T) {
	e, _, _ := remoteHomedEdge(t, []string{"own.acct.apps.test"}, "cribado.bad.apps.test", "own.acct.apps.test")
	got := e.deploymentHosts()
	sort.Strings(got)
	if want := []string{"cribado.bad.apps.test", "own.acct.apps.test"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("deploymentHosts = %v; want %v", got, want)
	}
	lone := testIssuerEdge("own.acct.apps.test")
	if got := lone.deploymentHosts(); !reflect.DeepEqual(got, lone.currentHosts()) {
		t.Fatalf("no home map: deploymentHosts %v != currentHosts %v", got, lone.currentHosts())
	}
}

// The manager built from env derives the parent of an app it only ever
// backhauls to — the region-edge shape that failed on tito stage 6.
func TestWildcardParentsIncludeRemoteHomedAccounts(t *testing.T) {
	e, _, _ := remoteHomedEdge(t, []string{"static.bdj.apps.test"}, "cribado.bad.apps.test", "foreign.report")
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	e.reg = reg
	t.Setenv("CARLOS_WILDCARD_DOMAINS", "")
	t.Setenv("PLATFORM_APPS_DOMAIN", "apps.test")
	t.Setenv("CARLOS_DNS_PROVIDER", "route53")
	t.Setenv("CARLOS_ACME_DELEGATION_ZONE", "")
	w := newWildcardFromEnv(e, autocert.DirCache(t.TempDir()))
	if w == nil {
		t.Fatal("want a manager")
	}
	w.refresh()
	// testIssuerEdge's own rows carry no trust flag, so currentHosts (#290,
	// pinned in wildcard_test.go) contributes nothing here: what is left is
	// exactly the remote account — and never the foreign domain.
	if got, want := w.currentParents(), []string{"bad.apps.test"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parents = %v; want %v (remote account included, foreign domain not)", got, want)
	}
}
