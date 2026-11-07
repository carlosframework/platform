package console

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Use the serving constructor and observer startup, with a local deployment
// bucket and a test certificate as the only cloud substitutes.
func g3StatusWorld(t *testing.T, mode string) (*consoleFixture, string, string) {
	t.Helper()
	root := t.TempDir()
	var store release.Store = release.NewDirStore(root)
	ref := haGroupReference(moveTestAccount, groupTestInstance)
	if mode == "fixed" {
		ref = "fixed"
	}
	cfg := haTestConfig
	if mode == "pinned" {
		cfg = strings.Replace(cfg, `"fixed_boxes":{`, `"fixed_boxes":{"`+ref+`":{"region_code":"ie","instance_id":"`+groupTestInstance+`"},`, 1)
	}
	options := consoleFixtureOptions{WithKey: true, Releases: store, Tweak: func(c *Config) {
		c.HARegions, c.HomeRegion = []string{"ie"}, "ie"
		c.HACapacityConfig, c.HACapacityDirectory = cfg, root
		c.AWSAccount, c.SecretsPub = moveTestAccount, testKeyPub
	}}
	if strings.HasPrefix(mode, "s3-") {
		options.Releases = nil
		options.S3 = &perfLatency{}
	}
	fx := newConsoleFixtureWith(t, options)
	if strings.HasPrefix(mode, "s3-") {
		store = fx.rel
		root = fx.rel.(*deletableStore).root
	}
	signer := boxidtest.NewSigner(t)
	fx.srv.boxCerts = signer.Certs()
	instance := groupTestInstance
	if mode == "wrong-binding" {
		instance = "i-0123456789abcdef0"
	}
	_, raw := signer.Record(t, ref, moveTestAccount, "eu-west-1", instance)
	switch mode {
	case "no-proof":
	case "identity-read-error":
		if err := os.MkdirAll(filepath.Join(root, boxid.Key(ref)), 0700); err != nil {
			t.Fatal(err)
		}
	case "invalid-proof":
		haPut(t, store, boxid.Key(ref), []byte(`{"v":1}`))
	default:
		haPut(t, store, boxid.Key(ref), raw)
	}
	if mode == "edges-present" || mode == "s3-edges-present" {
		putMemberEdges(t, store, ref, "", "test-data")
	}
	if mode == "edges-read-error" {
		if err := os.MkdirAll(filepath.Join(root, edgesfile.Key(ref)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if mode != "no-observer" {
		ctx, cancel := context.WithCancel(context.Background())
		done := fx.srv.StartHACapacityObservation(ctx)
		t.Cleanup(func() { cancel(); haAwait(t, done) })
		haAwait(t, fx.srv.haCapacity.Load().ready)
	}
	return fx, ref, root
}

func TestG3StatusReadersRetainUncertainRows(t *testing.T) {
	for _, mode := range []string{"retired", "s3-retired", "s3-edges-present", "no-proof", "fixed", "pinned", "wrong-binding", "invalid-proof", "identity-read-error", "edges-read-error", "edges-present", "no-observer"} {
		t.Run(mode, func(t *testing.T) {
			fx, ref, _ := g3StatusWorld(t, mode)
			owner := cliToken(t, fx, "paul@keymail.dev", "g3-status")
			b := status.Box{Label: ref, GeneratedAt: time.Now().Add(-time.Hour), Metrics: &status.BoxMetrics{Release: "v0.25.0", Layout: &status.LayoutReport{Mode: "flat"}}}
			if err := status.WriteBox(context.Background(), fx.rel, b); err != nil {
				t.Fatal(err)
			}
			ignored := mode == "retired" || mode == "s3-retired"
			st, out := getJSON(t, fx.ts.URL+"/api/cli/system/geoip", owner)
			rows, _ := out["boxes"].([]any)
			wantRows := 1
			if ignored {
				wantRows = 0
			}
			wantReady := mode != "edges-present" && mode != "s3-edges-present"
			if st != http.StatusOK || out["ready"] != wantReady || len(rows) != wantRows {
				t.Fatalf("GeoIP = %d %v, ignored=%v", st, out, ignored)
			}
			st, out = postJSON(t, fx.ts.URL+"/api/cli/system/layout", map[string]string{"mode": "nested"}, owner)
			want := http.StatusConflict
			if ignored {
				want = http.StatusOK
			}
			if st != want {
				t.Fatalf("migrate = %d %v, want %d", st, out, want)
			}
			if !ignored && !strings.Contains(str(t, out, "error"), ref+" is stale") {
				t.Fatalf("wrong migrate refusal: %v", out)
			}
			// Seed the real signed pointer history, then use the rollback door.
			for _, version := range []string{"v0.19.0", "v0.25.0"} {
				if _, err := release.PromoteSystem(context.Background(), fx.rel, release.RootSigner(fx.priv), "router", "canary", release.SystemRelease{Version: version, Artifacts: map[string]release.SystemArtifact{"linux-arm64": {Key: release.SystemArtifactKey(version, "linux-arm64"), SHA256: strings.Repeat("a", 64)}}}, release.SystemPromoteOptions{}); err != nil {
					t.Fatal(err)
				}
				if version == "v0.19.0" {
					time.Sleep(1100 * time.Millisecond)
				}
			}
			st, out = postJSON(t, fx.ts.URL+"/api/cli/system/rollback", map[string]string{"channel": "canary"}, owner)
			if st != want {
				t.Fatalf("rollback = %d %v, want %d", st, out, want)
			}
			if !ignored && !strings.Contains(str(t, out, "error"), ref+" is stale") {
				t.Fatalf("wrong rollback refusal: %v", out)
			}
			if ignored {
				st, out = postJSON(t, fx.ts.URL+"/api/cli/system/layout", map[string]string{"mode": "nested", "box": ref}, owner)
				if st != http.StatusConflict || !strings.Contains(str(t, out, "error"), "has not reported") {
					t.Fatalf("named retired migrate = %d %v", st, out)
				}
			}
			ef := &engineFixture{notifyFixture: newNotifyFixtureOn(t, fx)}
			ef.heartbeat(t, ref, alertT0.Add(-time.Hour), nil)
			ef.passesTo(t, 0, 5*time.Minute)
			count := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'box_silent'`)
			wantCount := 1
			if ignored {
				wantCount = 0
			}
			if count != wantCount {
				t.Fatalf("box_silent incidents = %d, want %d", count, wantCount)
			}
		})
	}
}

func TestG3RetiredHeartbeatClosesIncident(t *testing.T) {
	fx, ref, root := g3StatusWorld(t, "edges-present")
	ef := &engineFixture{notifyFixture: newNotifyFixtureOn(t, fx)}
	ef.operator(t, opA)
	ef.heartbeat(t, ref, alertT0.Add(-time.Hour), nil)
	ef.passesTo(t, 0, 5*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'box_silent'`); n != 1 {
		t.Fatalf("open incidents = %d", n)
	}
	if err := os.Remove(filepath.Join(root, edgesfile.Key(ref))); err != nil {
		t.Fatal(err)
	}
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule = 'box_silent' AND close_reason = 'box gone'`); n != 1 {
		t.Fatalf("closed as box gone = %d", n)
	}
	if _, _, err := fx.rel.Get(context.Background(), "status/boxes/"+ref+".json"); err != nil {
		t.Fatalf("status record changed: %v", err)
	}
	got := ef.mailsTo(opA)
	if len(got) != 2 || !strings.Contains(got[1], "No further reports of box silent on "+ref) {
		t.Fatalf("mail = %v", got)
	}
}

func TestG3RetiredPlatformProofDoesNotHideFleetRow(t *testing.T) {
	fx, ref, _ := g3StatusWorld(t, "retired")
	owner := cliToken(t, fx, "paul@keymail.dev", "g3-fleet-status")
	sizeFleet(t, fx, "same-label", fx.sqid)
	_, fleets, err := fx.srv.systemFleets()
	if err != nil || len(fleets) == 0 {
		t.Fatalf("fleets = %v %v", fleets, err)
	}
	b, err := json.Marshal(status.Box{Label: ref, GeneratedAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	haPut(t, fx.rel, "fleets/"+fleets[0].Name+"/status/boxes/"+ref+".json", b)
	st, out := getJSON(t, fx.ts.URL+"/api/cli/system/geoip", owner)
	rows, _ := out["boxes"].([]any)
	if st != http.StatusOK || out["ready"] != true || len(rows) != 1 {
		t.Fatalf("fleet GeoIP = %d %v", st, out)
	}
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/layout", map[string]string{"mode": "nested"}, owner)
	if st != http.StatusConflict || !strings.Contains(str(t, out, "error"), ref+" is stale") {
		t.Fatalf("fleet migrate = %d %v", st, out)
	}
}
