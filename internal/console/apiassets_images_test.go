package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// The image columns of the assets status door: each instance's declared
// sizes, from the builds its box reports, and the key ids on its record
// (edge image resize spec §11).

func imgStatusCells(t *testing.T, fx *consoleFixture, token string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, in := range getAssetStatus(t, fx, token).Instances {
		sizes, err := json.Marshal(in.Sizes)
		if err != nil {
			t.Fatal(err)
		}
		got[in.Host] = fmt.Sprintf("%s %v", sizes, in.ImageKids)
	}
	return got
}

func imgWriteBox(t *testing.T, fx *consoleFixture, label string, at time.Time, m *status.BoxMetrics) {
	t.Helper()
	b := status.CollectBox(nil, status.Probes{MachineID: label}, at)
	b.Metrics = m
	if err := status.WriteBox(context.Background(), fx.rel, b); err != nil {
		t.Fatal(err)
	}
}

func TestAssetsStatusShowsSizesAndKeys(t *testing.T) {
	hosts := []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com"}
	fx, token := imgFixture(t, "code-img-status", hosts...)
	u := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/releases"
	for v, sizes := range map[string][]int{"v1": {112, 48}, "v2": {64, 48}, "v3": nil} {
		if code, out := postShip(t, u, token, []shipPart{metaPartSizes(t, v, []string{"/media/"}, sizes), {name: "linux-arm64", body: randomBytes(t, 64)}}); code != http.StatusCreated {
			t.Fatalf("ship %s = %d %v", v, code, out)
		}
	}
	imgWriteBox(t, fx, "box1", time.Now(), &status.BoxMetrics{
		RouteVersions: map[string]string{hosts[0]: "v1", hosts[1]: "v2", hosts[2]: "v3", hosts[3]: "gone"},
		RouteServing:  map[string]string{hosts[0]: "v1", hosts[1]: "v1"},
	})
	imgWriteBox(t, fx, "box2", time.Now().Add(-time.Hour), &status.BoxMetrics{RouteVersions: map[string]string{hosts[4]: "v1"}})

	want := map[string]string{
		hosts[0]: "[48,112] []",
		hosts[1]: "[48,64,112] []", // a rollout under way: both builds
		hosts[2]: "[] []",          // reported, declaring none
		hosts[3]: "null []",        // its manifest cannot be read
		hosts[4]: "null []",        // its box's report is stale
		hosts[5]: "null []",        // no box reports it
	}
	if got := imgStatusCells(t, fx, token); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("status = %v\nwant %v", got, want)
	}

	first := imgMint(t, fx, token).Kid
	_, r, _ := imgDo(t, fx, token, http.MethodPost, "rotate-key")
	for host, cell := range imgStatusCells(t, fx, token) {
		if w := want[host][:len(want[host])-len("[]")] + "[" + r.Kid + " " + first + "]"; cell != w {
			t.Fatalf("%s = %s, want %s", host, cell, w)
		}
	}
}

// A customer's fleet box names its instances' builds only in its rollout
// report, and only its own account's and app's word is taken.
func TestReportedBuildsTakesAFleetBoxsRollout(t *testing.T) {
	t.Parallel()
	var j boxJoin
	b := status.CollectBox(nil, status.Probes{MachineID: "home"}, time.Now())
	b.Metrics = &status.BoxMetrics{Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
		"a.example.com": {Account: "abc", App: "shop", Installed: "v2", Serving: "v1"},
		"b.example.com": {Account: "other", App: "shop", Installed: "v2"},
	}}}
	j.joinFleet("home", []status.Box{b}, time.Now())
	if got := fmt.Sprint(j.reportedBuilds("a.example.com", "abc", "shop")); got != "[v2 v1]" {
		t.Fatalf("builds = %s", got)
	}
	for _, host := range []string{"b.example.com", "c.example.com"} {
		if got := j.reportedBuilds(host, "abc", "shop"); got != nil {
			t.Fatalf("%s: builds = %v, want none", host, got)
		}
	}
}
