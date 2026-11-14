package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

const statelessFloorWant = "this box needs platform v0.34.0 or later to run a stateless release. update the box and try again"

func statelessFloorPointer(t *testing.T, fx *consoleFixture, channel, version string) {
	t.Helper()
	if version == "" {
		return
	}
	rel := release.SystemRelease{Version: version, Source: "release:" + version, ReleaseTag: version, Artifacts: map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey(version, "linux-amd64"), SHA256: strings.Repeat("a", 64)}}}
	if version == "dev" {
		raw, err := release.SignRootEnvelope(release.RootSigner(fx.priv), release.SystemPointer{Schema: 1, Component: "router", Channel: channel, Current: rel, Spread: "0s", PromotedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(t.Context(), release.SystemPointerKey("router", channel), raw, ""); err != nil {
			t.Fatal(err)
		}
		return
	}

	if _, err := release.PromoteSystem(t.Context(), fx.rel, release.RootSigner(fx.priv), "router", channel, rel, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestStatelessRuntimeFloorAPIMutations(t *testing.T) {
	for _, action := range []string{"promote", "rollback"} {
		for _, tc := range []struct {
			name, platform     string
			stateless, refused bool
		}{
			{"below", "v0.33.9", true, true}, {"unreadable", "", true, true}, {"unparseable", "dev", true, true},
			{"at-floor", "v0.34.0", true, false}, {"stateful", "", false, false},
		} {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				fx := newConsoleFixture(t)
				statelessFloorReports(t, fx, "stable")
				if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
					t.Fatal(err)
				}
				m := release.Manifest{Schema: 1, Kind: "binary", App: "shop", Version: "v1", Stateless: tc.stateless, Artifacts: map[string]release.Artifact{"linux-amd64": {File: "app"}}}
				if err := release.Ship(t.Context(), fx.rel, "bab", m, map[string][]byte{"linux-amd64": []byte("app")}); err != nil {
					t.Fatal(err)
				}
				const channel = "canary/shop"
				statelessFloorReports(t, fx, "canary")
				statelessFloorPointer(t, fx, "canary", tc.platform)
				// The app channel is independent of both platform channels.
				statelessFloorPointer(t, fx, "stable", "v0.34.0")
				store := &statelessPointerReads{Store: fx.rel, failList: tc.name == "unreadable"}
				fx.srv.cfg.Releases = store
				if action == "rollback" {
					if err := release.Promote(t.Context(), fx.rel, fx.priv, "bab", "shop", channel, "v1"); err != nil {
						t.Fatal(err)
					}
					shipVersion(t, fx, "shop", "v2")
					if err := release.Promote(t.Context(), fx.rel, fx.priv, "bab", "shop", channel, "v2"); err != nil {
						t.Fatal(err)
					}
				}
				token := cliToken(t, fx, "paul@keymail.dev", "floor-"+action+"-"+tc.name)
				code, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/shop/"+action, map[string]string{"version": "v1", "channel": channel}, token)
				if tc.refused {
					if code != http.StatusConflict || out["error"] != statelessFloorWant {
						t.Fatalf("%d %v", code, out)
					}
					p, err := release.Channel(context.Background(), fx.rel, fx.srv.cfg.ReleasePub, "bab", "shop", channel)
					if action == "promote" && err == nil {
						t.Fatalf("refused promote wrote %+v", p)
					}
					if action == "rollback" && (err != nil || p.Version != "v2") {
						t.Fatalf("refused rollback changed pointer: %+v %v", p, err)
					}
				} else if code != http.StatusOK {
					t.Fatalf("%d %v", code, out)
				}
				wantLists := 0
				if tc.stateless {
					wantLists = 1
				}
				if store.lists != wantLists {
					t.Fatalf("platform listings = %d, want %d", store.lists, wantLists)
				}
			})
		}
	}
}

type statelessPointerReads struct {
	release.Store
	reads    int
	lists    int
	fail     bool
	failList bool
}

func (s *statelessPointerReads) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == "status/boxes/" {
		s.lists++
		if s.failList {
			return nil, context.DeadlineExceeded
		}
	}
	return s.Store.List(ctx, prefix)
}

func (s *statelessPointerReads) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, "control/system/") {
		s.reads++
		if s.fail {
			return nil, "", context.DeadlineExceeded
		}
	}
	return s.Store.Get(ctx, key)
}

func TestStatelessRuntimeFloorSnapshotAndFleet(t *testing.T) {
	fx := newConsoleFixture(t)
	statelessFloorReports(t, fx, "stable", "canary")
	statelessFloorPointer(t, fx, "stable", "v0.34.0")
	statelessFloorPointer(t, fx, "canary", "v0.34.0")
	store := &statelessPointerReads{Store: fx.rel}
	fx.srv.cfg.Releases = store
	m := &release.Manifest{Stateless: true}
	ctx := withWriteMemo(t.Context())
	for _, tc := range []struct {
		version string
		refused bool
	}{{"v0.33.9", true}, {"dev", true}, {"", true}, {"v0.34.0", false}, {"v0.35.0", false}} {
		v := &fleetView{Boxes: []fleetBoxView{{Label: "assigned", Release: tc.version}, {Label: "other", Release: "v0.33.0"}}}
		ref := fx.srv.statelessRuntimeRefusal(ctx, "stable", m, v, "assigned")
		if (ref != nil) != tc.refused {
			t.Fatalf("%q: %v", tc.version, ref)
		}
		if ref != nil && ref.Msg != statelessFloorWant {
			t.Fatal(ref)
		}
	}
	if store.reads != 2 || store.lists != 1 {
		t.Fatalf("snapshot reads=%d lists=%d, want 2 and 1", store.reads, store.lists)
	}
	if ref := fx.srv.statelessRuntimeRefusal(ctx, "canary/shop", m, nil, ""); ref != nil || store.reads != 2 || store.lists != 1 {
		t.Fatalf("second selection reloaded snapshot: %v reads=%d lists=%d", ref, store.reads, store.lists)
	}
	store.fail = true
	if ref := fx.srv.statelessRuntimeRefusal(withWriteMemo(t.Context()), "stable", m, nil, ""); ref == nil || ref.Msg != statelessFloorWant {
		t.Fatalf("unreadable: %v", ref)
	}
	if ref := fx.srv.statelessRuntimeRefusal(withWriteMemo(t.Context()), "stable", &release.Manifest{}, nil, ""); ref != nil {
		t.Fatal(ref)
	}
	if store.reads != 3 || store.lists != 2 {
		t.Fatalf("stateful read platform pointer: %d", store.reads)
	}
}

func TestStatelessRuntimeFloorPin(t *testing.T) {
	for _, platform := range []string{"", "v0.33.9", "v0.34.0"} {
		t.Run(platform, func(t *testing.T) {
			fx := updatesFixture(t)
			statelessFloorReports(t, fx.consoleFixture, "stable")
			fx.boxesEnforce(true)
			m := release.Manifest{Schema: 1, Kind: "binary", App: "km", Version: "v3", Stateless: true, Artifacts: map[string]release.Artifact{"linux-amd64": {File: "app"}}}
			if err := release.Ship(t.Context(), fx.rel, "bab", m, map[string][]byte{"linux-amd64": []byte("app")}); err != nil {
				t.Fatal(err)
			}
			seedChannel(t, fx.consoleFixture, "km", "stable", "v3")
			statelessFloorPointer(t, fx.consoleFixture, "stable", platform)
			code, out := sendJSON(t, http.MethodPut, fx.ts.URL+updURL, map[string]string{"pin": "v3"}, fx.member)
			if platform != "v0.34.0" {
				if code != http.StatusConflict || !strings.Contains(out, statelessFloorWant) || fx.record("a.example.com").Pin != "" {
					t.Fatalf("%d %s", code, out)
				}
			} else if code != http.StatusOK || fx.record("a.example.com").Pin != "v3" {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

func shipStatelessFloorRelease(t *testing.T, fx *consoleFixture, app, version string) {
	t.Helper()
	m := release.Manifest{Schema: 1, Kind: "binary", App: app, Version: version, Stateless: true, Artifacts: map[string]release.Artifact{"linux-amd64": {File: "app"}}}
	if err := release.Ship(t.Context(), fx.rel, "bab", m, map[string][]byte{"linux-amd64": []byte("app")}); err != nil {
		t.Fatal(err)
	}
}

func TestStatelessRuntimeFloorBrowserAndPending(t *testing.T) {
	for _, action := range []string{"promote", "rollback", "canary", "fasttrack", "pending-promote", "pending-fasttrack"} {
		t.Run(action, func(t *testing.T) {
			fx := newConsoleFixture(t)
			statelessFloorReports(t, fx, "stable")
			if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
			shipStatelessFloorRelease(t, fx, "shop", "v1")
			channel := "canary/shop"
			if strings.Contains(action, "fasttrack") || strings.HasPrefix(action, "pending-") {
				channel = "beta"
			}
			seedChannel(t, fx, "shop", channel, "v1")
			if action == "canary" {
				channel = "canary/new"
			}
			if action == "rollback" {
				shipVersion(t, fx, "shop", "v2")
				seedChannel(t, fx, "shop", channel, "v2")
			}
			if strings.HasPrefix(action, "pending-") {
				setPipeline(t, fx, "shop", release.PipelineChannel{Name: channel})
				acct, err := fx.st.AccountBySqid("bab")
				if err != nil {
					t.Fatal(err)
				}
				var payload []byte
				var msg string
				if action == "pending-promote" {
					payload, _ = json.Marshal(promotePayload{Version: "v1", Channel: channel, Hotfix: true})
					msg, err = fx.srv.executePendingPromote(withWriteMemo(t.Context()), acct, "shop", "paul@keymail.dev", &PendingChange{Payload: payload})
				} else {
					payload, _ = json.Marshal(fastTrackPayload{Version: "v1", Channel: channel})
					msg, err = fx.srv.executePendingFastTrack(withWriteMemo(t.Context()), acct, "shop", "paul@keymail.dev", &PendingChange{Payload: payload})
				}
				if err == nil || err.Error() != statelessFloorWant {
					t.Fatalf("%q %v", msg, err)
				}
				return
			}
			c := signInPaul(t, fx)
			csrf := sessionToken(t, fx, c)
			path := "/apps/shop/" + action
			if action == "canary" {
				path = "/apps/shop/canary"
			}
			code, _, _ := postGated(t, fx, c, fx.u(path), url.Values{"csrf": {csrf}, "channel": {channel}, "version": {"v1"}, "name": {"new"}, "confirmed": {"1"}})
			if code != http.StatusSeeOther {
				t.Fatalf("%d", code)
			}
			_, _, body := get(t, c, fx.u("/apps/shop"))
			if !strings.Contains(body, statelessFloorWant) {
				t.Fatalf("refusal absent: %s", body)
			}
		})
	}
}

// On a two-box fleet a box below the record label floor, which is above
// the stateless runtime floor, refuses the create first (D1, C39): only a
// fleet whose every box is at the record floor takes it, labelled.
func TestStatelessRuntimeFloorCreateFleet(t *testing.T) {
	for _, version := range []string{"v0.33.9", "v0.34.0", release.FleetRecordLabelFloor} {
		t.Run(version, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, "stateless-create", "pi-1", "pi-2")
			shipStatelessFloorRelease(t, fx, "shop", "v1")
			seedChannel(t, fx, "shop", "stable", "v1")
			statelessFloorPointer(t, fx, "stable", "v0.34.0")
			piBeat(t, fx, "pi-1", true, time.Now(), version)
			code, out := postJSON(t, instancesURL(fx, "bab", "shop"), map[string]any{"host": "new.example.com", "channel": "stable"}, token)
			if version != release.FleetRecordLabelFloor {
				if code != http.StatusServiceUnavailable || out["error"] != fleetCreateC39 {
					t.Fatalf("%d %v", code, out)
				}
			} else if code != http.StatusCreated || out["fleet_box"] != "pi-1" {
				t.Fatalf("%d %v", code, out)
			}
		})
	}
}

type statelessChangedPointer struct {
	release.Store
	key         string
	replacement []byte
	reads       int
}

func (s *statelessChangedPointer) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		s.reads++
		if s.reads == 2 {
			_, etag, err := s.Store.Get(ctx, key)
			if err != nil {
				return nil, "", err
			}
			if _, err := s.Store.Put(ctx, key, s.replacement, etag); err != nil {
				return nil, "", err
			}
		}
	}
	return s.Store.Get(ctx, key)
}

func TestStatelessRuntimeFloorChangedRollbackTarget(t *testing.T) {
	fx := newConsoleFixture(t)
	statelessFloorReports(t, fx, "stable")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	shipStatelessFloorRelease(t, fx, "shop", "v1")
	for _, v := range []string{"v2", "v3", "v4"} {
		shipVersion(t, fx, "shop", v)
	}
	const channel = "canary/shop"
	seedChannel(t, fx, "shop", channel, "v1")
	seedChannel(t, fx, "shop", channel, "v4")
	key := release.ChannelKey("bab", "shop", channel)
	replacement, _, err := fx.rel.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	seedChannel(t, fx, "shop", channel, "v2")
	seedChannel(t, fx, "shop", channel, "v3")
	fx.srv.cfg.Releases = &statelessChangedPointer{Store: fx.rel, key: key, replacement: replacement}
	token := cliToken(t, fx, "paul@keymail.dev", "changed-rollback")
	code, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/shop/rollback", map[string]string{"channel": channel}, token)
	if code != http.StatusConflict || out["error"] != statelessFloorWant {
		t.Fatalf("%d %v", code, out)
	}
	p, err := release.Channel(t.Context(), fx.rel, fx.pub, "bab", "shop", channel)
	if err != nil || p.Version != "v4" {
		t.Fatalf("unchecked target published: %+v %v", p, err)
	}
}

// Count manifest attempts, including failed reads of pruned releases.
type statelessManifestReads struct {
	release.Store
	reads int
	fail  bool
}

func (s *statelessManifestReads) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, "/manifest.json") {
		s.reads++
		if s.fail {
			return nil, "", context.DeadlineExceeded
		}
	}
	return s.Store.Get(ctx, key)
}

func TestStatelessRuntimeFloorManifestReadFailureAdmits(t *testing.T) {
	fx := newConsoleFixture(t)
	statelessFloorReports(t, fx, "stable")
	store := &statelessManifestReads{Store: fx.rel, fail: true}
	fx.srv.cfg.Releases = store
	ctx := withWriteMemo(t.Context())
	for range 2 {
		if ref := fx.srv.statelessVersionRefusal(ctx, "bab", "shop", "canary/shop", "v1"); ref != nil {
			t.Fatal(ref)
		}
	}
	if store.reads != 1 {
		t.Fatalf("failed target read attempts = %d, want 1", store.reads)
	}
}

func statelessFloorReports(t *testing.T, fx *consoleFixture, channels ...string) {
	t.Helper()
	for _, channel := range channels {
		b := status.Box{Label: channel, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{SystemChannel: channel, UpdateSettings: status.UpdateSettingsProtocol}}
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(t.Context(), "status/boxes/"+strings.ReplaceAll(channel, "/", "-")+".json", raw, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStatelessRuntimeFloorFollowedChannels(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		followed                         string
		failReports, failPointer, refuse bool
	}{
		{name: "followed-below", followed: "v0.33.9", refuse: true},
		{name: "abandoned-below-ignored", followed: "v0.34.0"},
		{name: "all-followed-at-floor", followed: "v0.34.0"},
		{name: "reports-unreadable", followed: "v0.34.0", failReports: true, refuse: true},
		{name: "pointer-unreadable", followed: "v0.34.0", failPointer: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			statelessFloorReports(t, fx, "stable", "canary/live")
			statelessFloorPointer(t, fx, "stable", "v0.34.0")
			statelessFloorPointer(t, fx, "canary/live", tc.followed)
			statelessFloorPointer(t, fx, "canary/abandoned", "v0.1.0")
			store := &statelessPointerReads{Store: fx.rel, failList: tc.failReports, fail: tc.failPointer}
			fx.srv.cfg.Releases = store
			ctx := withWriteMemo(t.Context())
			for range 2 {
				ref := fx.srv.statelessRuntimeRefusal(ctx, "app-channel", &release.Manifest{Stateless: true}, nil, "")
				if (ref != nil) != tc.refuse {
					t.Fatalf("refusal=%v", ref)
				}
			}
			if store.lists != 1 {
				t.Fatalf("report listings=%d", store.lists)
			}
			if !tc.refuse && store.reads != 2 {
				t.Fatalf("pointer reads=%d; want followed channels only, once each", store.reads)
			}
		})
	}
}
