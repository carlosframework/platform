package edge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/doorkey"
)

func (s *BackhaulHolderScene) ownerRequest(t *testing.T, account, app string) *http.Request {
	t.Helper()
	fx := newDoorKeyFixture(t)
	raw, entry := fx.mint(t, account, app)
	putJSON(t, s.store, doorkey.RecordKey(account, app), string(fx.record(t, account, app, 1, entry)))
	s.sender.edge.doorKeys = fx.mirror(s.store)
	refreshDoorKeys(t, s.sender.edge.doorKeys)
	s.sender.edge.doorAddr = doorTestAddr
	r := httptest.NewRequest(http.MethodPost, "http://"+HAForwardHost+"/", nil)
	r.RemoteAddr = "@"
	r.Header.Set(doorkey.Header, raw)
	return r
}

func (s *BackhaulHolderScene) DoorRequest(t *testing.T, account, app string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	s.sender.edge.serveDoor(w, s.ownerRequest(t, account, app))
	return w.Code, w.Body.String()
}

func (s *BackhaulHolderScene) SetBackhaulOwner(t *testing.T, box, field string, value any) {
	t.Helper()
	key := "control/edges/" + box + ".json"
	data, _, err := s.store.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	hosts := f["hosts"].(map[string]any)
	claim := hosts[HAForwardHost].(map[string]any)
	if field == "name" {
		delete(hosts, HAForwardHost)
		hosts[value.(string)] = claim
	} else {
		claim[field] = value
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	putJSON(t, s.store, key, string(b))
	refreshHomeMap(t, s.sender.homes)
}

// DoorAfterOwnerRefresh pauses at the production Owner/backhaulTo boundary.
// The request has passed real door-key verification before the publication changes.
func (s *BackhaulHolderScene) DoorAfterOwnerRefresh(t *testing.T, account, app, field string, value any, suspect bool) (int, string) {
	t.Helper()
	r, ok := s.sender.edge.doorRequest(s.ownerRequest(t, account, app))
	if !ok {
		t.Fatal("door key refused")
	}
	owner, ok := s.sender.homes.Owner(HAForwardHost)
	if !ok || owner.Account != account || owner.App != app {
		t.Fatalf("owner=%s/%s, want %s/%s", owner.Account, owner.App, account, app)
	}
	s.SetBackhaulOwner(t, "annie", field, value)
	s.SetBackhaulOwner(t, "betty", field, value)
	if suspect {
		s.sender.homes.markBackhaulSuspect(owner.Box, time.Now())
	}
	w := httptest.NewRecorder()
	if !s.sender.edge.backhaulTo(w, r, HAForwardHost, owner.Dial, owner.Box, backhaulOwnerOf(owner)) {
		t.Fatal("backhaul refused")
	}
	return w.Code, w.Body.String()
}

func (s *BackhaulHolderScene) SetBackhaulRouteOwner(t *testing.T, holder bool, account, app string) {
	t.Helper()
	be := s.first
	if holder {
		be = s.holder
	}
	rt, err := be.reg.Get(HAForwardHost)
	if err != nil {
		t.Fatal(err)
	}
	rt.Account, rt.App = account, app
	if err := be.reg.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	if err := be.edge.Reload(); err != nil {
		t.Fatal(err)
	}
}

func (s *BackhaulHolderScene) FarForwardAfterOwnerRefresh(t *testing.T) (int, string) {
	t.Helper()
	_, box, ok := s.sender.homes.Home(HAForwardHost)
	if !ok || box != "annie" {
		t.Fatal("home missing")
	}
	// Retire the old destination between the asset lookup and its bypass.
	s.SetBackhaulOwner(t, "annie", "name", "retired.forward.test")
	s.SetBackhaulOwner(t, "betty", "app", "other")
	r := httptest.NewRequest(http.MethodGet, "https://"+HAForwardHost+"/", nil)
	w := httptest.NewRecorder()
	s.sender.edge.farForward(w, r, HAForwardHost)
	return w.Code, w.Body.String()
}
