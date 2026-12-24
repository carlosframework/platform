package console

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// edgesFor writes a fleet's edges files and returns the fixture's put helper
// shape, so each door test states its fleet in one place.
func putEdges(t *testing.T, fx *consoleFixture, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if _, err := fx.rel.Put(context.Background(), "control/edges/"+name+".json", []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
}

// Only a SOCKET-BACKED INSTANCE needs an armed activator on the target box.
// A static route is served from bucket bytes by every armed edge with no
// process at all, so refusing one for want of a hibernation bucket refuses a
// site that would have served perfectly. The gate ran before the record's
// kind was even read, so it applied to every kind alike.
func TestCreateDoorLetsStaticIntoANonHostingRegion(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-statictonohost")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	// uk is reachable and explicitly cannot host; ie can.
	putEdges(t, fx, map[string]string{
		"uk-box": `{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","hibernation_configured":false,"hosts":{}}`,
		"ie-box": `{"v":1,"box":"ie-box","eip":"5.6.7.8","placement":"ie","data_bucket":"carlos-ie","hibernation_configured":true,"hosts":{}}`,
	})
	u := instancesURL(fx, "bab", "titogo")

	// A static site into uk: allowed. It needs an edge, not an activator.
	code, _, out := rawReq(t, http.MethodPost, u, token,
		`{"host":"brochure.go.tito.io","region":"uk","kind":"static"}`)
	if code != http.StatusCreated {
		t.Fatalf("create static into a reachable non-hosting region = %d %s, want 201 — a static route runs no process", code, out)
	}

	// An instance into the same region: refused, and the refusal says why
	// and lists somewhere that would work.
	code, _, out = rawReq(t, http.MethodPost, u, token,
		`{"host":"app.go.tito.io","region":"uk"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("create instance into a non-hosting region = %d %s, want 400", code, out)
	}
	if !strings.Contains(out, "cannot host") || !strings.Contains(out, "ie") {
		t.Errorf("refusal %q should say the region cannot host and name one that can", out)
	}
}

// An addr-backed service proxies to a process the platform never spawns, so
// it needs the region to exist, not to host.
func TestCreateDoorLetsAddrBackedServiceIntoANonHostingRegion(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-svctonohost")
	letStateUpstreams(t, fx, "alice@keymail.dev")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	putEdges(t, fx, map[string]string{
		"uk-box": `{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","hibernation_configured":false,"hosts":{}}`,
	})
	code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token,
		`{"host":"svc.go.tito.io","region":"uk","kind":"service","addrs":["10.0.0.4:8080"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create addr-backed service into a non-hosting region = %d %s, want 201", code, out)
	}
}

// An UNREACHABLE region is refused for every kind — a box nothing can dial
// homes nothing, static included.
func TestCreateDoorRefusesEveryKindIntoAnUnreachableRegion(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-unreachable")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	putEdges(t, fx, map[string]string{
		"se-box": `{"v":1,"box":"se-box","eip":"","placement":"se","hosts":{}}`,
		"ie-box": `{"v":1,"box":"ie-box","eip":"5.6.7.8","placement":"ie","data_bucket":"carlos-ie","hibernation_configured":true,"hosts":{}}`,
	})
	code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token,
		`{"host":"brochure.go.tito.io","region":"se","kind":"static"}`)
	if code != http.StatusBadRequest || !strings.Contains(out, "not armed") {
		t.Fatalf("create static into an unreachable region = %d %s, want 400 not-armed", code, out)
	}
}

// An old writer's edges file says nothing about hosting. Unknown is not no:
// the region is reachable, so it still takes a create.
func TestCreateIntoARegionOfUnknownHosting(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-unknownhosting")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	putEdges(t, fx, map[string]string{
		"uk-box": `{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","hosts":{}}`,
		"ie-box": `{"v":1,"box":"ie-box","eip":"5.6.7.8","placement":"ie","data_bucket":"carlos-ie","hibernation_configured":true,"hosts":{}}`,
	})
	u := instancesURL(fx, "bab", "titogo")

	if code, _, out := rawReq(t, http.MethodPost, u, token,
		`{"host":"stayer.go.tito.io","region":"uk"}`); code != http.StatusCreated {
		t.Fatalf("create into an unknown-hosting region = %d %s, want 201 — unknown is not no", code, out)
	}
}
