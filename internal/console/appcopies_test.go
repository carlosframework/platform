package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

func copiesWorld(t *testing.T) (*consoleFixture, string) {
	t.Helper()
	fx, token, _ := fleetBoxWorld(t, "copies", "pi-1", "pi-2")
	// These tests drive placement passes themselves; the copies door's
	// kick (#1061) is on only where a test turns it back on.
	fx.srv.replicaKickOff = true
	// The record label floor, above the replicas floor: a create on this
	// two-box fleet is labelled, not refused (D1).
	fx.srv.consoleBuild = release.FleetRecordLabelFloor
	for i, host := range []string{"a.example.com", "b.example.com"} {
		channel := []string{"edge", "stable"}[i]
		putFleetRecord(t, fx, "shop", host, func(r *provision.Record) {
			r.Channel = channel
			r.Hibernate = new(bool)
			r.FleetBox = []string{"pi-1", "pi-2"}[i]
		})
		copiesBaseline(t, fx, host, []string{"v1", "v2"}[i])
	}
	shipStatelessFloorRelease(t, fx, "shop", "v1")
	shipStatelessFloorRelease(t, fx, "shop", "v2")
	if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "edge", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	for _, box := range []string{"pi-1", "pi-2"} {
		copiesBeat(t, fx, box, release.FleetRecordLabelFloor, time.Now())
	}
	return fx, token
}

// copiesBaseline gives host's record a legacy released deploy of ver:
// the instance's last good build (R13), so copies above 1 may be set.
func copiesBaseline(t *testing.T, fx *consoleFixture, host, ver string) {
	t.Helper()
	placementEdit(t, fx, host, func(r *provision.Record) {
		inc, err := provision.Incarnation(r.Account, r.App, r.Host, r.CreatedAt)
		if err != nil {
			t.Fatal(err)
		}
		r.ReplicaDeploy = &replicas.Deploy{ID: "deploy-" + host, Incarnation: inc, Target: replicas.Build{Version: ver, Digest: "canonical"}, Phase: "released", Revision: 1}
	})
}

func copiesManifest(t *testing.T, fx *consoleFixture, stateless, hibernate bool, swap string) {
	t.Helper()
	ctx := context.Background()
	key := release.ManifestKey(fx.sqid, "shop", "v2")
	raw, etag, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var m release.Manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.Stateless, m.Hibernate, m.Swap = stateless, hibernate, swap
	art := release.Artifact{File: "app", SHA256: strings.Repeat("a", 64), Size: 3}
	m.Kind = "binary"
	m.Processes = nil
	m.Artifacts = map[string]release.Artifact{"linux-amd64": art}
	if hibernate {
		m.Kind = release.KindRootfs
		art.File = release.RootfsArtifactFile
		m.Artifacts = map[string]release.Artifact{release.RootfsArtifactKey: art}
		m.Processes = map[string]release.Process{"web": {Command: []string{"/app"}}}
	}

	raw, _ = json.Marshal(m)
	if _, err = fx.rel.Put(ctx, key, raw, etag); err != nil {
		t.Fatal(err)
	}
	if err := release.RootSigner(fx.priv).WritePromotionRecord(ctx, fx.rel, release.PromotionRecord{Account: fx.sqid, App: "shop", Version: "v2", ManifestDigest: release.ManifestDigest(raw), Authorized: true}); err != nil {
		t.Fatal(err)
	}
}
func copiesBeat(t *testing.T, fx *consoleFixture, box, rel string, at time.Time) {
	t.Helper()
	writeCopiesBeat(t, fx, box, rel, "none", at)
}

// writeCopiesBeat is box's heartbeat at release rel with its rollback
// binary (carlos.prev) at prev: "none" when it has none, "" unknown.
// finished, when given, is the heartbeat's apply_finished.
func writeCopiesBeat(t *testing.T, fx *consoleFixture, box, rel, prev string, at time.Time, finished ...bool) {
	t.Helper()
	hosts := map[string]status.HostRollout{}
	host := "a.example.com"
	if box == "pi-2" {
		host = "b.example.com"
	}
	ver := "v1"
	if box == "pi-2" {
		ver = "v2"
	}
	hosts[host] = status.HostRollout{Account: fx.sqid, App: "shop", Serving: ver, Installed: ver, Awake: true}
	b := status.Box{Label: box, GeneratedAt: at, Metrics: &status.BoxMetrics{Release: rel, PrevRelease: prev, ApplyFinished: len(finished) > 0 && finished[0], RootfsReady: true, Rollout: &status.RolloutReport{Hosts: hosts}}}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
		t.Fatal(err)
	}
}
func copiesPut(t *testing.T, fx *consoleFixture, token, body string) (int, string) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodPut, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/copies", token, body)
	return code, out
}
func TestCopiesApplyToEveryInstance(t *testing.T) {
	fx, token := copiesWorld(t)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("set: %d %s", code, out)
	}
	m, err := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	hostACopies, hostBCopies := appconfig.CopiesOf(m), appconfig.CopiesOf(m)
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("prepare increase: %d %s", code, out)
	}
	counter := &copiesWriteCounter{Store: fx.rel, key: appconfig.Key(fx.sqid, "shop")}
	fx.srv.cfg.Releases = counter
	before, etag, _ := fx.rel.Get(context.Background(), appconfig.Key(fx.sqid, "shop"))
	copiesManifest(t, fx, false, false, "")
	if code, _ := copiesPut(t, fx, token, `{"copies":2}`); code != 409 {
		t.Fatalf("stateful: %d", code)
	}
	after, next, _ := fx.rel.Get(context.Background(), appconfig.Key(fx.sqid, "shop"))
	statefulAdmissionWrites := counter.writes
	if string(before) != string(after) || etag != next {
		statefulAdmissionWrites++
	}
	if hostACopies != 2 || hostBCopies != 2 || statefulAdmissionWrites != 0 {
		t.Fatal("app count or admission was not applied to every host")
	}
	for _, tc := range []struct {
		name      string
		hibernate bool
		swap      string
	}{{"hibernate", true, ""}, {"demand", false, release.DemandHold}} {
		t.Run(tc.name, func(t *testing.T) {
			copiesManifest(t, fx, true, tc.hibernate, tc.swap)
			if code, _ := copiesPut(t, fx, token, `{"copies":2}`); code != 409 {
				t.Fatalf("accepted: %d", code)
			}
		})
	}
	copiesManifest(t, fx, true, false, "")
	if _, err := appconfig.SetSwapPolicy(context.Background(), fx.rel, fx.sqid, "shop", "hold", 0); err != nil {
		t.Fatal(err)
	}
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 409 || !strings.Contains(out, copiesOverlap) {
		t.Fatalf("policy: %d %s", code, out)
	}
}
func TestCopiesDefaultsAndBounds(t *testing.T) {
	fx, token := copiesWorld(t)
	for _, body := range []string{`{}`, `{"copies":-1}`, `{"copies":0}`, `{"copies":1.5}`, `{"copies":999999999999999999999999}`} {
		if code, _ := copiesPut(t, fx, token, body); code != 400 {
			t.Fatalf("%s: %d", body, code)
		}
	}
	if code, out := copiesPut(t, fx, token, `{"copies":3}`); code != 409 || !strings.Contains(out, "3 copies need 3 eligible boxes") {
		t.Fatalf("capacity: %d %s", code, out)
	}
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("default: %d %s", code, out)
	}
}

func TestCopiesSingleBoxCapacity(t *testing.T) {
	for _, unread := range []bool{false, true} {
		t.Run(map[bool]string{false: "readable", true: "unreadable"}[unread], func(t *testing.T) {
			fx, token := copiesWorld(t)
			reg := openTestReg(t, fx)
			defer reg.Close()
			if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
				t.Fatal(err)
			}
			if unread {
				key := "fleets/pi/status/boxes/pi-1.json"
				_, tag, err := fx.rel.Get(context.Background(), key)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := fx.rel.Put(context.Background(), key, []byte("broken"), tag); err != nil {
					t.Fatal(err)
				}
			}
			wantCode, want := http.StatusConflict, "2 copies need 2 eligible boxes. this fleet has 1"
			if unread {
				wantCode, want = http.StatusServiceUnavailable, copiesUnread
			}
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != wantCode || !strings.Contains(out, want) {
				t.Fatalf("got %d %s; want %d %s", code, out, wantCode, want)
			}
		})
	}
}
func TestCopiesReleaseFloorComplete(t *testing.T) {
	for _, v := range []string{"v0.34.0", "", "dev", release.StatelessReplicasFloor} {
		t.Run("box-"+v, func(t *testing.T) {
			fx, token := copiesWorld(t)
			at := time.Now()
			if v == release.StatelessReplicasFloor {
				at = at.Add(-time.Hour)
			}
			copiesBeat(t, fx, "pi-2", v, at)
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 409 || !strings.Contains(out, "copies above 1") {
				t.Fatalf("floor: %d %s", code, out)
			}
		})
	}
	for _, v := range []string{"v0.34.0", "dev", ""} {
		t.Run("console-"+v, func(t *testing.T) {
			fx, token := copiesWorld(t)
			fx.srv.consoleBuild = v
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 409 || !strings.Contains(out, "copies above 1") {
				t.Fatalf("floor: %d %s", code, out)
			}
		})
	}
}

type copiesWriteCounter struct {
	release.Store
	key    string
	writes int
}

func (s *copiesWriteCounter) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if key == s.key {
		s.writes++
	}
	return s.Store.Put(ctx, key, body, etag)
}

func TestCopiesRefusesUnsupportedInstances(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*provision.Record)
		want string
	}{
		{"shared-region", func(r *provision.Record) { r.Region = "ie" }, copiesManaged},
		{"ha", func(r *provision.Record) { r.HA = true }, copiesManaged},
		{"static", func(r *provision.Record) { r.Kind = "static" }, copiesManaged},

		{"service", func(r *provision.Record) { r.Kind = "service" }, copiesManaged},
		{"addr", func(r *provision.Record) { r.Addr = "127.0.0.1:8080" }, copiesManaged},
		{"addrs", func(r *provision.Record) { r.Addrs = []string{"127.0.0.1:8080"} }, copiesManaged},
		{"move", func(r *provision.Record) { r.Move = &provision.MoveState{} }, copiesMoving},
		{"import", func(r *provision.Record) {
			r.Seed = &provision.SeedSource{Kind: seeds.KindImport, State: seeds.StateAwaitingUpload}
		}, copiesMoving},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token := copiesWorld(t)
			ctx := context.Background()
			key := provision.RecordKey(fx.sqid, "shop", "b.example.com")
			raw, etag, err := fx.rel.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			var r provision.Record
			if err = json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			tc.mut(&r)
			raw, _ = json.Marshal(r)
			if _, err = fx.rel.Put(ctx, key, raw, etag); err != nil {
				t.Fatal(err)
			}
			counter := &copiesWriteCounter{Store: fx.rel, key: appconfig.Key(fx.sqid, "shop")}
			fx.srv.cfg.Releases = counter
			code, out := copiesPut(t, fx, token, `{"copies":2}`)
			if code < 400 || !strings.Contains(out, tc.want) || counter.writes != 0 {
				t.Fatalf("refusal: %d %s, %d writes", code, out, counter.writes)
			}
		})
	}
}

func TestCopiesMissingUnreadableAndDrainingFloor(t *testing.T) {
	for _, kind := range []string{"missing", "unreadable", "draining-old", "draining-current"} {
		t.Run(kind, func(t *testing.T) {
			fx, token := copiesWorld(t)
			ctx := context.Background()
			key := "fleets/pi/status/boxes/pi-2.json"
			want := copiesUnread
			switch kind {
			case "missing":
				if err := fx.rel.Delete(ctx, key); err != nil {
					t.Fatal(err)
				}
				want = "copies above 1"
			case "unreadable":
				_, etag, _ := fx.rel.Get(ctx, key)
				if _, err := fx.rel.Put(ctx, key, []byte("broken"), etag); err != nil {
					t.Fatal(err)
				}
			default:
				reg := openTestReg(t, fx)
				defer reg.Close()
				if _, err := reg.SetFleetBoxDraining("pi", "pi-2", time.Now().UnixNano()); err != nil {
					t.Fatal(err)
				}
				want = "2 copies need 2 eligible boxes"
				if kind == "draining-old" {
					copiesBeat(t, fx, "pi-2", "v0.34.0", time.Now())
					want = "copies above 1"
				}
			}
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code < 400 || !strings.Contains(out, want) {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

func TestCopiesEvidenceAndEligibility(t *testing.T) {
	t.Run("unreadable release", func(t *testing.T) {
		fx, token := copiesWorld(t)
		key := release.ManifestKey(fx.sqid, "shop", "v2")
		if err := fx.rel.Delete(context.Background(), key); err != nil {
			t.Fatal(err)
		}
		if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 503 || !strings.Contains(out, copiesUnread) {
			t.Fatalf("%d %s", code, out)
		}
	})
	t.Run("canonical digest", func(t *testing.T) {
		fx, token := copiesWorld(t)
		key := release.ManifestKey(fx.sqid, "shop", "v2")
		raw, etag, _ := fx.rel.Get(context.Background(), key)
		raw = append(raw, ' ')
		if _, err := fx.rel.Put(context.Background(), key, raw, etag); err != nil {
			t.Fatal(err)
		}
		if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 503 || !strings.Contains(out, copiesUnread) {
			t.Fatalf("%d %s", code, out)
		}
	})
	v := fleetView{}
	b := fleetBoxView{Fresh: true, AtLabelFloor: true, AtReplicaFloor: true, AtRootfsFloor: true, RootfsReady: true}
	if !v.replicaEligible(b, false) || !v.replicaEligible(b, true) {
		t.Fatal("eligible refused")
	}
	b.RootfsReady = false
	if v.replicaEligible(b, true) || !v.replicaEligible(b, false) {
		t.Fatal("rootfs readiness ignored")
	}
}

func TestCopiesSidecarsAndSharedPlacement(t *testing.T) {
	for _, kind := range []string{"sidecar", "shared"} {
		t.Run(kind, func(t *testing.T) {
			fx, token := copiesWorld(t)
			if kind == "shared" {
				if err := fx.st.SetAppPlacement(OpsAccountID, "shop", "ie"); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := provision.CreateSidecarRecord(context.Background(), fx.rel, provision.SidecarRecord{Schema: 1, Name: "bot", Host: provision.SidecarHost("bot", "shop", fx.sqid), App: "shop", Account: fx.sqid, Region: "fleet/pi", Channel: "edge", CreatedAt: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
			}
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 409 || !strings.Contains(out, copiesManaged) {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

func TestCopiesRefusesDemoAppsAndFleets(t *testing.T) {
	for _, name := range []string{"app", "account", "fleet"} {
		t.Run(name, func(t *testing.T) {
			fx, _ := copiesWorld(t)
			acct, err := fx.srv.store.AccountBySqid(fx.sqid)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "app":
				if _, err := fx.srv.store.db.Exec(`UPDATE apps SET demo_id='marked' WHERE account_id=? AND app='shop'`, acct.ID); err != nil {
					t.Fatal(err)
				}
			case "account":
				fx.srv.cfg.Demo.Account = fx.sqid
			case "fleet":
				fx.srv.cfg.Demo.Fleet = "pi"
			}
			if ref := fx.srv.copiesRefusal(t.Context(), acct, "shop", 2, nil); ref == nil {
				t.Fatal("demo admitted multiple copies")
			}
			if ref := fx.srv.copiesRefusal(t.Context(), acct, "shop", 1, nil); ref != nil {
				t.Fatalf("single-copy count changed: %v", ref)
			}
		})
	}
}
