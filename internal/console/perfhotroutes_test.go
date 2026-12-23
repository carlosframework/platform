package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The hot routes (console-perf-hot-routes): the console GETs flagship's
// speed table put slowest, measured over a fixture shaped like flagship.

// perfFlagshipApp is the walk's app with many instances, placed across
// three regions; perfFlagshipInstances is how many.
const (
	perfFlagshipApp       = "shopfront"
	perfFlagshipInstances = 30
)

// perfFlagshipBoxes are the boxes perfSeedFlagship adds: two regions
// beyond the base seeds' eu-west-1, each box with an edges file, a fresh
// report carrying metrics and the system channel, and the instance hosts
// it serves.
var perfFlagshipBoxes = []struct{ label, aws, code string }{
	{"box-c", "eu-west-1", "ie"},
	{"box-d", "eu-west-2", "uk"},
	{"box-e", "eu-west-2", "uk"},
	{"box-f", "us-east-1", "us"},
}

// perfSeedFlagship adds the shape flagship has and the base seeds lack:
// boxes in three regions, an account with several apps, one of them with
// perfFlagshipInstances instances spread over the regions, and the stable
// system pointer with a bootstrap binary for `carlos system status`.
// Everything is written straight into fx.rel, so none of it is counted.
func perfSeedFlagship(t *testing.T, fx *consoleFixture) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	acct := fx.sqid

	// Two more apps beside kass, each with a release on stable, and the
	// many-instance app with instances enabled.
	for _, app := range []string{perfFlagshipApp, "blog", "docs"} {
		if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		shipVersion(t, fx, app, "v1")
		seedChannel(t, fx, app, "stable", "v1")
	}
	enableInstances(t, fx, perfFlagshipApp, provision.Manifest{Schema: 1, App: perfFlagshipApp,
		Domain: "shopfront.example.com", Channel: "stable", Regions: []string{"ie", "uk", "us"}})

	codes := []string{"ie", "uk", "us"}
	hostsBy := map[string][]string{} // region code -> hosts
	for i := 0; i < perfFlagshipInstances; i++ {
		host := fmt.Sprintf("s%02d.shopfront.example.com", i)
		code := codes[i%len(codes)]
		hostsBy[code] = append(hostsBy[code], host)
		rec := provision.Record{Schema: 1, Host: host, Slug: fmt.Sprintf("s%02d", i), App: perfFlagshipApp, Account: acct,
			Channel: "stable", Region: code, CreatedAt: now.Add(-2 * time.Hour), CreatedBy: "paul@keymail.dev"}
		if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
			t.Fatal(err)
		}
	}

	// Each region's hosts are served by its boxes, the first box of a
	// region taking the even ones and the second the odd.
	inRegion := map[string][]string{}
	for _, b := range perfFlagshipBoxes {
		inRegion[b.code] = append(inRegion[b.code], b.label)
	}
	for _, b := range perfFlagshipBoxes {
		var served []string
		peers := inRegion[b.code]
		for i, h := range hostsBy[b.code] {
			if peers[i%len(peers)] == b.label {
				served = append(served, h)
			}
		}
		hosts := map[string]any{}
		versions := map[string]string{}
		for _, h := range served {
			hosts[h] = map[string]any{"role": "home", "stamp": 1}
			versions[h] = "v1"
		}
		raw, err := json.Marshal(map[string]any{"v": 1, "box": b.label, "eip": "192.0.2.10", "region": b.aws,
			"placement": b.code, "hosts": hosts})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(ctx, "control/edges/"+b.label+".json", raw, ""); err != nil {
			t.Fatal(err)
		}
		box := status.CollectBox(nil, status.Probes{Release: "v0.28.29", Platform: "linux-arm64", SystemChannel: "stable"}, now)
		box.Label, box.Region = b.label, b.aws
		box.Metrics.RouteVersions = versions
		if err := status.WriteBox(ctx, fx.rel, box); err != nil {
			t.Fatal(err)
		}
	}

	// Stable's system pointer, and the bootstrap binary a new box boots,
	// which matches it.
	build := []byte(strings.Repeat("stable build ", 4096))
	sum := sha256.Sum256(build)
	if _, err := release.PromoteSystem(ctx, fx.rel, release.RootSigner(fx.priv), "router", "stable", release.SystemRelease{
		Version: "v0.28.29", Artifacts: map[string]release.SystemArtifact{"linux-arm64": {
			Key: release.SystemArtifactKey("v0.28.29", "linux-arm64"), SHA256: hex.EncodeToString(sum[:])}},
	}, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, bootstrapKey, build, ""); err != nil {
		t.Fatal(err)
	}
}

// perfHotRoute is one hot route: its path, whether it is asked with the
// CLI's bearer token rather than the browser's session, and the S3
// requests one view makes, cold (no cross-request cache holds anything for
// it) and warm (asked again at once).
type perfHotRoute struct {
	Name       string
	Path       string
	CLI        bool
	Cold, Warm int
}

// perfHotRoutes are the hot routes over newPerfFixture with lifetimes on.
// Their counts, by what they read:
//
//   - the instance list: the record listing and, per instance, its record
//     and its lifetime slot (1 + 2x30); instances.json; the edges listing
//     and six files; the platform's box reports (two listing pages, seven
//     reports) and fleet-a's (one listing, one report). 80, cold or warm:
//     a CLI read keeps nothing between requests.
//   - system status: the canary and stable pointers, bootstrap/carlos (a
//     conditional read once its ETag is known), and the same box reports.
//     14.
//   - the account home, warm: nothing (every app's frame and records are
//     held). Cold, it reads every app's frame and records, the box reports,
//     the metrics sweep (two listings and each box's newest chunk, behind
//     the page after appsReadTimeout) and the edge-address fold: see TestPerfHotRoutesReadEachObjectOnce
//     for the one read it repeats.
//   - Dashboard and Boxes: status/fleet.json, the platform's box reports
//     and the storage queue (a listing and one entitlement). 12.
func perfHotRoutes(fx *consoleFixture) []perfHotRoute {
	return []perfHotRoute{
		{"instances list", "/api/cli/apps/" + fx.sqid + "/" + perfFlagshipApp + "/instances", true, 80, 80},
		{"system status", "/api/cli/system/status", true, 14, 14},
		{"account home", fx.path("/"), false, 117, 0},
		{"fleet", "/fleet", false, 12, 12},
		{"fleet boxes", "/fleet/boxes", false, 12, 12},
	}
}

// s3Summary is a recorder's requests one per line, a repeated request with
// its count, and the requests made more than once.
func s3Summary(reqs []s3Req) (summary string, repeated []string) {
	counts := map[string]int{}
	for _, q := range reqs {
		counts[s3ReqName(q)]++
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(counts)) {
		if counts[k] > 1 {
			fmt.Fprintf(&b, "  %dx %s\n", counts[k], k)
			repeated = append(repeated, k)
		} else {
			fmt.Fprintf(&b, "  %s\n", k)
		}
	}
	return b.String(), repeated
}

// s3ReqName names one request: its method and key, or its listing's
// prefix and page.
func s3ReqName(q s3Req) string {
	if q.Key != "" {
		return q.Method + " " + q.Key
	}
	if q.Token != "" {
		return q.Method + " list " + q.Prefix + " (page 2+)"
	}
	return q.Method + " list " + q.Prefix
}

// perfFullyCold forgets everything the console holds across requests that a
// hot route reads: the app frames and account manifests (perfColdReset),
// the page views' box reports and records, and the edge-address fold.
func perfFullyCold(fx *consoleFixture) {
	perfColdReset(fx)
	fx.srv.boxReports.invalidate()
	fx.srv.edgeFold.mu.Lock()
	fx.srv.edgeFold.at = time.Time{}
	fx.srv.edgeFold.mu.Unlock()
}

// TestPerfHotRoutesReadEachObjectOnce: over the flagship-shaped fixture with
// lifetimes on, each hot route reads each object and each listing page at
// most once per view, cold and warm, and makes the requests perfHotRoutes
// counts. The one exception is the cold account home, where two caches
// that keep for different spans (the edge-address fold and the page views'
// box reports, a minute each) both read the platform's box reports. The
// second system status read of the unchanged bootstrap binary is
// conditional, so its body is not downloaded again.
func TestPerfHotRoutesReadEachObjectOnce(t *testing.T) {
	perfCaptureLogs(t)
	clock := useLifetimesClock(t)
	fx, lat := newPerfFixture(t)
	browser := signInPaul(t, fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-perf-hot")
	turnLifetimesOn(t, fx.srv, clock)
	rec := recordS3(lat, nil)
	for _, rt := range perfHotRoutes(fx) {
		for _, pass := range []string{"cold", "warm"} {
			if pass == "cold" {
				perfFullyCold(fx)
			}
			rec.reset()
			var st int
			if rt.CLI {
				st, _ = getRaw(t, fx.ts.URL+rt.Path, token)
			} else {
				st, _, _ = get(t, browser, fx.ts.URL+rt.Path)
			}
			if !perfIdle(perfSeedsOf(fx).inflight, 2*time.Second) {
				t.Fatalf("%s: a handler was still running 2s after its response", rt.Name)
			}
			if st != http.StatusOK {
				t.Fatalf("%s %s = %d", rt.Name, rt.Path, st)
			}
			reqs := rec.all()
			summary, repeated := s3Summary(reqs)
			want := rt.Warm
			if pass == "cold" {
				want = rt.Cold
			}
			if len(reqs) != want {
				t.Errorf("%s (%s): %d S3 requests, want %d:\n%s", rt.Name, pass, len(reqs), want, summary)
			}
			for _, k := range repeated {
				if rt.Name == "account home" && pass == "cold" && strings.Contains(k, " status/boxes/") {
					continue
				}
				t.Errorf("%s (%s): %s more than once in one view:\n%s", rt.Name, pass, k, summary)
			}
			if rt.Name == "system status" && pass == "warm" {
				for _, q := range reqs {
					if q.Key == bootstrapKey && q.IfNoneMatch == "" {
						t.Errorf("system status (warm): read %s whole, want a conditional read of the binary it hashed before", bootstrapKey)
					}
				}
			}
		}
	}
}

// TestBootstrapFallsBackToStreamingWhenTheConditionalReadFails: once the
// bootstrap binary's sum is kept, a conditional read that fails (here the
// bucket refuses it) is followed by a plain streaming read, and the status
// still answers for the binary; the kept sum is never the answer to a
// failed read.
func TestBootstrapFallsBackToStreamingWhenTheConditionalReadFails(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-bootstrap-fallback")
	refuse := atomic.Bool{}
	rec := recordS3(lat, func(q s3Req) bool { return refuse.Load() && q.Key == bootstrapKey && q.IfNoneMatch != "" })
	state := func() any {
		t.Helper()
		st, out := getJSON(t, fx.ts.URL+"/api/cli/system/status", token)
		if st != http.StatusOK {
			t.Fatalf("status = %d %v", st, out)
		}
		row, _ := out["bootstrap"].(map[string]any)
		return row["state"]
	}
	bootstrapReads := func() (plain, conditional int) {
		for _, q := range rec.all() {
			if q.Key == bootstrapKey && q.Method == http.MethodGet {
				if q.IfNoneMatch != "" {
					conditional++
				} else {
					plain++
				}
			}
		}
		return plain, conditional
	}
	if got := state(); got != "current" {
		t.Fatalf("first read: bootstrap %v, want current", got)
	}
	if p, c := bootstrapReads(); p != 1 || c != 0 {
		t.Fatalf("first read: %d plain and %d conditional reads of the binary, want one plain", p, c)
	}
	rec.reset()
	refuse.Store(true)
	if got := state(); got != "current" {
		t.Errorf("conditional read refused: bootstrap %v, want current from a streaming read", got)
	}
	if p, c := bootstrapReads(); p != 1 || c != 1 {
		t.Errorf("conditional read refused: %d plain and %d conditional reads, want the refused conditional one and one plain", p, c)
	}
	rec.reset()
	refuse.Store(false)
	if got := state(); got != "current" {
		t.Errorf("after the fallback: bootstrap %v, want current", got)
	}
	if p, c := bootstrapReads(); p != 0 || c != 1 {
		t.Errorf("after the fallback: %d plain and %d conditional reads, want one conditional", p, c)
	}
}
