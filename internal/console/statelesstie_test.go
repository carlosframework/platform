package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// #1784. The stateless publisher has no binding to offer until this tie
// (TestStatelessBindingOnlyCoordinator). Exercise the owner and growth doors
// against the same record, with and without a successful start.
func TestLabelDoorStatelessGrowth(t *testing.T) {
	for _, state := range []string{"running", "never started", "failed release"} {
		t.Run(state, func(t *testing.T) {
			fx, token, reg, created := labelWorld(t, "code-sole", "pi-1")
			shipStatelessFloorRelease(t, fx, "shop", "v1")
			seedChannel(t, fx, "shop", "edge", "v1")
			if state != "never started" {
				inc, err := provision.Incarnation(fx.sqid, "shop", labelHost, created)
				if err != nil {
					t.Fatal(err)
				}
				id := replicas.Identity{Account: fx.sqid, App: "shop", Host: labelHost, Incarnation: inc}
				proof, ok := soleActiveFleetBox(reg, "pi")
				if !ok {
					t.Fatal("missing sole box")
				}
				r, err := provision.SetRecordCoordinator(t.Context(), fx.rel, id, replicas.CoordinatorChange{Op: "acquire", Box: proof.Box, BootID: "boot"}, time.Now(), proof)
				if err != nil {
					t.Fatal(err)
				}
				if state == "running" {
					storeBeat(t, fx, "pi-1", "store", nil, func(b *status.Box) { b.Metrics.RouteServing = map[string]string{labelHost: "v1"} })
				} else {
					// A failed attempt can leave a released (expired) lease behind.
					if _, err := provision.SetRecordCoordinator(t.Context(), fx.rel, id, replicas.CoordinatorChange{Op: "release", Box: proof.Box, BootID: "boot", Term: r.Coordinator.Term}, time.Now(), proof); err != nil {
						t.Fatal(err)
					}
				}
			}
			add := func() (int, string) {
				code, _, body := rawAccept(t, http.MethodPost, fleetsURL(fx, fx.sqid)+"/pi/boxes", token, `{"label":"pi-2"}`)
				return code, body
			}
			if code, body := add(); code != 409 || !strings.Contains(body, "is not tied to a box") {
				t.Fatalf("before tie: %d %s", code, body)
			}
			a := labelPost(t, fx, token, "", true)
			if !a.Eligible || a.Box != "pi-1" || a.Agree || a.Binding != nil || a.ServingBox != "" {
				t.Fatalf("preview: %+v", a)
			}
			wantNoLabel(t, shopRec(t, fx, labelHost))
			body := labelBody(a.Box, false)
			post := func() (int, string) {
				code, _, raw := rawReq(t, http.MethodPost, labelURL(fx, labelHost), token, body)
				return code, raw
			}
			if state != "running" {
				code, raw := post()
				_, accept := unsavedNamed(t, code, raw)
				wantNoLabel(t, shopRec(t, fx, labelHost))
				body = strings.TrimSuffix(body, "}") + "," + accept + "}"
			}
			code, raw := post()
			if code != 200 || json.Unmarshal([]byte(raw), &a) != nil || !a.Applied || shopRec(t, fx, labelHost).FleetBox != "pi-1" {
				t.Fatalf("tie: %d %s", code, raw)
			}
			if code, raw := add(); code >= 300 || len(unlabelledStatelessCutOff(t, fx)) != 0 {
				t.Fatalf("after tie: %d %s", code, raw)
			}
		})
	}
}

func TestLabelDoorStatelessRefusals(t *testing.T) {
	for _, state := range []string{"stale", "future", "before enrolment", "detached", "draining", "two active", "foreign box", "other coordinator", "other stamp", "old binding", "stateful"} {
		t.Run(state, func(t *testing.T) {
			fx, token, reg, created := labelWorld(t, "code-sole-refuse", "pi-1")
			if state == "stateful" {
				shipVersion(t, fx, "shop", "v1")
			} else {
				shipStatelessFloorRelease(t, fx, "shop", "v1")
			}
			seedChannel(t, fx, "shop", "edge", "v1")
			box := "pi-1"
			switch state {
			case "stale":
				piBeat(t, fx, box, true, time.Now().Add(-time.Hour), release.FleetRecordLabelFloor)
			case "future":
				piBeat(t, fx, box, true, time.Now().Add(time.Hour), release.FleetRecordLabelFloor)
			case "before enrolment":
				piBeat(t, fx, box, true, time.Now().Add(-time.Minute), release.FleetRecordLabelFloor)
			case "detached":
				if err := reg.SetFleetBoxStatus("pi", box, "detached"); err != nil {
					t.Fatal(err)
				}
			case "draining":
				if _, err := reg.SetFleetBoxDraining("pi", box, time.Now().UnixNano()); err != nil {
					t.Fatal(err)
				}
			case "two active":
				registerFleetBox(t, reg, "pi", "pi-2")
			case "foreign box":
				box = "away"
			case "other coordinator":
				editShop(t, fx, func(r *provision.Record) {
					r.Coordinator = &replicas.Coordinator{Box: "away", Term: "term", BootID: "boot", ExpiresAt: time.Now().Add(time.Minute)}
				})
			case "other stamp":
				registerFleetBox(t, reg, "pi", "away")
				hubRow(t, fx, reg, labelHost, "away")
				if err := reg.SetFleetBoxStatus("pi", "away", "detached"); err != nil {
					t.Fatal(err)
				}
			case "old binding":
				bindTo(t, fx, labelHost, box, created.Add(-time.Minute))
			}
			a := labelPost(t, fx, token, box, false)
			if a.WhyNot == "" || a.Eligible || a.Applied || boxRow(t, reg, "pi-1").LabelledAt != 0 {
				t.Fatalf("unsafe tie: %+v", a)
			}
			wantNoLabel(t, shopRec(t, fx, labelHost))
		})
	}
}

// A managed loss stamp can precede detachment. A heartbeat alone must
// not override it, even while the registry still says active.
func TestLabelDoorStatelessManagedLoss(t *testing.T) {
	g := newLostRig(t, 1)
	ctx := t.Context()
	s := g.s
	s.consoleBuild = release.FleetRecordLabelFloor
	b := g.boxes()[0]
	m := release.Manifest{Schema: 1, App: "blog", Version: "v1", Kind: release.KindRootfs, Stateless: true,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}},
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/bin/web"}}}}
	if err := release.Ship(ctx, s.cfg.Releases, "abc", m, map[string][]byte{release.RootfsArtifactKey: []byte("hsqsv1")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, s.cfg.Releases, s.cfg.Key, "abc", "blog", "edge", "v1"); err != nil {
		t.Fatal(err)
	}
	g.recordWith(labelHost, "", func(r *provision.Record) { r.Runtime = provision.RuntimeRootfsV1 })
	readyBeatIn(t, g.st.Store, b, status.Box{Label: b.Label, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{Release: release.FleetRecordLabelFloor, RootfsReady: true, Layout: &status.LayoutReport{Mode: "nested"}}})
	preview := func() instanceLabelAnswer {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(labelBody(b.Label, true)))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("account", "abc")
		r.SetPathValue("app", "blog")
		r.SetPathValue("host", labelHost)
		r = r.WithContext(context.WithValue(ctx, cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "owner@example.com"}))
		w := httptest.NewRecorder()
		s.handleAPIInstanceLabel(w, r)
		var a instanceLabelAnswer
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &a) != nil {
			t.Fatalf("preview: %d %s", w.Code, w.Body)
		}
		return a
	}
	if a := preview(); !a.Eligible {
		t.Fatalf("ready: %+v", a)
	}
	next := b
	next.Lost = &managedLost{Since: g.now}
	if err := s.saveManagedBox(ctx, b, next, g.now); err != nil {
		t.Fatal(err)
	}
	if a := preview(); a.Eligible || a.WhyNot == "" {
		t.Fatalf("lost: %+v", a)
	}
}
