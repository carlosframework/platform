package console

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoCannotMoveWithoutData(t *testing.T) {
	if movable(provision.Record{Demo: &demo.Descriptor{ID: "partial"}}) {
		t.Error("demo classified movable")
	}
	if !movable(provision.Record{}) {
		t.Error("ordinary record no longer movable")
	}
	fx, token, reg := fleetBoxWorld(t, "code-demo-data", "pi-1", "pi-2")
	host := "bright-otter-42.example.com"
	app := "tmp-demo-bright-otter-42"
	if _, err := fx.st.CreateAppIn(OpsAccountID, app, "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetAppPlacement(OpsAccountID, app, "fleet/pi"); err != nil {
		t.Fatal(err)
	}
	putFleetRecord(t, fx, app, host, func(r *provision.Record) {
		r.FleetBox = "pi-1"
		r.FleetBoxAt = time.Now().UTC().Format(time.RFC3339Nano)
		r.Demo = &demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: host, Lifetime: "life-1", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	})
	for _, door := range []string{"move", "import/stopped"} {
		u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/" + app + "/instances/" + host + "/" + door
		code, body := postJSON(t, u, map[string]string{"region": "other"}, token)
		if code != http.StatusConflict || body["error"] != demoCopy["DEMO-DATA"] {
			t.Errorf("%s: status=%d body=%v", door, code, body)
		}
	}
	stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil)
	if err != nil || len(stuck) != 1 || stuck[0] != app {
		t.Errorf("drain: stuck=%v err=%v", stuck, err)
	}
	if boxRow(t, reg, "pi-1").DrainingSince != 0 {
		t.Error("demo box marked draining")
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor)
	relabelPass(t, fx)
	if n := cs.recordPuts(); n != 0 {
		t.Errorf("demo relabel attempted %d writes", n)
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, app, host)
	if err != nil || rec.FleetBox != "pi-1" {
		t.Fatalf("demo moved: %+v %v", rec, err)
	}
	if err = provision.SetRecordFleetBox(context.Background(), fx.rel, fx.sqid, app, host, provision.FleetBoxExpect{Region: rec.Region, Label: rec.FleetBox, CreatedAt: rec.CreatedAt}, "pi-2", time.Now()); err == nil {
		t.Error("direct move to another box accepted")
	}
}

func TestDemoCannotMoveWithoutDataAPIGuards(t *testing.T) {
	rec := provision.Record{Demo: &demo.Descriptor{ID: "partial"}}
	if got := dbClassRefusal(rec); got == "" {
		t.Error("demo database source accepted")
	}
	if ref := seedPlacementRefusal(seedCreate{rec: rec, m: &provision.Manifest{}}); ref == nil {
		t.Error("demo seed/import placement accepted")
	}
	s := &Server{}
	if ref := s.haCreateShapeRefusal(rec); ref == nil {
		t.Error("demo HA create accepted")
	}
}
