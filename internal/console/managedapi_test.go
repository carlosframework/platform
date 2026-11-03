package console

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func managedAPIFixture(t *testing.T) *Server {
	t.Helper()
	s, _ := managedPreparationFixture(t)
	s.cli = newCLILimits()
	if err := s.store.CreateAccount(42, "abc", "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.store.AddMember(42, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	return s
}
func managedAPICall(s *Server, door, account, fleet, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("account", account)
	r.SetPathValue("fleet", fleet)
	r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "member@example.com"}))
	w := httptest.NewRecorder()
	switch door {
	case "create":
		s.handleAPIFleetNew(w, r)
	case "add":
		s.handleAPIManagedFleetAdd(w, r)
	case "plan":
		s.handleAPIManagedFleetPlan(w, r)
	case "show":
		s.handleAPIFleetShow(w, r)
	}
	return w
}
func managedAPIBody(id string, n int) string {
	return fmt.Sprintf(`{"name":"production","managed":true,"region":"eu-west-1","size":"large","boxes":%d,"request_id":%q}`, n, strings.Repeat(id, 22))
}
func managedAPIReply(t *testing.T, w *httptest.ResponseRecorder) fleetShowReply {
	t.Helper()
	if w.Code != 202 && w.Code != 200 {
		t.Fatalf("reply %d %s", w.Code, w.Body)
	}
	var out fleetShowReply
	if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
		t.Fatal(e)
	}
	return out
}
func TestManagedAPIAnyMember(t *testing.T) {
	s := managedAPIFixture(t)
	out := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
	if !out.Managed || out.Operation == nil || out.Operation.Plan.InstanceType == "" || len(out.Boxes) != 2 {
		t.Fatalf("%+v", out)
	}
	for _, p := range [][2]string{{"abc", "absent"}, {"other", "production"}, {"other", "absent"}} {
		w := managedAPICall(s, "show", p[0], p[1], "")
		if w.Code != 404 || w.Body.String() != "404 page not found\n" {
			t.Fatal(w.Code, w.Body)
		}
	}
	managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
}
func TestManagedAPIPreview(t *testing.T) {
	s := managedAPIFixture(t)
	body := strings.Replace(managedAPIBody("a", 2), `"managed":true`, `"kind":"create"`, 1)
	w := managedAPICall(s, "plan", "abc", "", body)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var n int
	s.store.db.QueryRow(`SELECT count(*) FROM managed_ops`).Scan(&n)
	if n != 0 {
		t.Fatal("preview reserved")
	}
	s.store.db.QueryRow(`SELECT count(*) FROM managed_request_aliases`).Scan(&n)
	if n != 0 {
		t.Fatal("preview wrote alias")
	}
	out := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
	s.managed.snapshot.Config.Enabled = false
	w = managedAPICall(s, "plan", "abc", "", strings.ReplaceAll(body, strings.Repeat("a", 22), strings.Repeat("b", 22)))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var plan fleetShowPlan
	json.Unmarshal(w.Body.Bytes(), &plan)
	if plan != *out.Operation.Plan {
		t.Fatalf("plan changed: %+v", plan)
	}
	s.store.db.QueryRow(`SELECT count(*) FROM managed_request_aliases`).Scan(&n)
	if n != 1 {
		t.Fatal("preview joined by writing alias")
	}
	s.managed.snapshot.Config = validManagedConfig()
	region := s.managed.snapshot.Config.Regions["eu-west-1"]
	delete(region.Sizes, "large")
	s.managed.snapshot.Config.Regions["eu-west-1"] = region
	w = managedAPICall(s, "plan", "abc", "", body)
	if w.Code != 200 {
		t.Fatal("removed size blocked frozen preview", w.Code, w.Body)
	}
}
func TestManagedAPIRetryClosed(t *testing.T) {
	s := managedAPIFixture(t)
	out := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
	joined := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("b", 2)))
	if joined.Operation.ID != out.Operation.ID {
		t.Fatal("join changed operation")
	}
	s.store.db.Exec(`UPDATE managed_ops SET state='done'`)
	s.managed.snapshot.Config.Enabled = false
	for _, id := range []string{"a", "b"} {
		retry := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody(id, 2)))
		if retry.Operation.ID != out.Operation.ID {
			t.Fatal("replay changed operation")
		}
	}
	w := managedAPICall(s, "create", "abc", "", managedAPIBody("a", 3))
	if w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}
}
func TestManagedAPIIsolation(t *testing.T) {
	for _, field := range []string{"image", "subnet", "bucket", "client_token", "instance_type", "network"} {
		t.Run(field, func(t *testing.T) {
			s := managedAPIFixture(t)
			body := strings.TrimSuffix(managedAPIBody("a", 2), "}") + fmt.Sprintf(`,%q:"injected"}`, field)
			w := managedAPICall(s, "create", "abc", "", body)
			if w.Code != 400 {
				t.Fatal(w.Code, w.Body)
			}
			var n int
			s.store.db.QueryRow(`SELECT count(*) FROM managed_ops`).Scan(&n)
			if n != 0 {
				t.Fatal("invalid request reserved")
			}
		})
	}
}
func TestManagedAPIAddPreparation(t *testing.T) {
	s := managedAPIFixture(t)
	spy := &managedStorageSpy{Fake: fleetstore.NewFake(), fail: true}
	s.cfg.ManagedStorage = spy
	managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
	s.store.db.Exec(`UPDATE managed_ops SET state='failed',error='managed_preparation_failed'`)
	out := managedAPIReply(t, managedAPICall(s, "add", "abc", "production", `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`))
	if out.Operation.State != "open" || out.Operation.Kind != "add" || out.Operation.Plan.Boxes != 1 || out.Operation.Plan.InstanceType != "" {
		t.Fatalf("%+v", out.Operation)
	}
	var n int
	s.store.db.QueryRow(`SELECT count(*) FROM managed_boxes WHERE op_id=?`, out.Operation.ID).Scan(&n)
	if n != 0 {
		t.Fatal("allocated before preparation")
	}
	if spy.ensures != 0 || spy.rotations != 0 {
		t.Fatal("POST called provider")
	}
	ops, _, err := s.store.ManagedFleet(context.Background(), "abc", "production")
	if err != nil {
		t.Fatal(err)
	}
	var op managedOp
	for _, o := range ops {
		if o.ID == out.Operation.ID {
			op = o
		}
	}
	if err = s.prepareManagedFleet(context.Background(), op, nil); err == nil {
		t.Fatal("preparation should fail")
	}
	visible := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if visible.Operation.Error != "managed_preparation_failed" {
		t.Fatalf("hidden preparation failure %+v", visible.Operation)
	}
	spy.fail = false
	if err = s.prepareManagedFleet(context.Background(), op, nil); err != nil {
		t.Fatal(err)
	}
	boxes, err := s.store.AllocatePreparedManaged(context.Background(), op.ID, s.managed.snapshot, s.cfg.ManagedDeployment, time.Now(), managedHash)
	if err != nil || len(boxes) != 1 {
		t.Fatal("worker allocation", len(boxes), err)
	}
}

func TestManagedAPIJoin(t *testing.T) {
	s := managedAPIFixture(t)
	first := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
	w := managedAPICall(s, "create", "abc", "", managedAPIBody("c", 3))
	if w.Code != 409 || !strings.Contains(w.Body.String(), first.Operation.ID) {
		t.Fatal(w.Code, w.Body)
	}
	s.store.db.Exec(`UPDATE managed_ops SET state='done'`)
	s.store.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,prepared) VALUES('production','abc','fake-bucket','eu-west-1',1)`)
	add := `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`
	out := managedAPIReply(t, managedAPICall(s, "add", "abc", "production", add))
	if out.Operation.ID == first.Operation.ID || len(out.Boxes) != 3 || out.Boxes[2].Label != "box-3" {
		t.Fatalf("add %+v", out)
	}
	joined := managedAPIReply(t, managedAPICall(s, "add", "abc", "production", strings.ReplaceAll(add, "bbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccc")))
	if joined.Operation.ID != out.Operation.ID {
		t.Fatal("add did not join")
	}
	s.managed.snapshot.Config.Enabled = false
	preview := managedAPICall(s, "plan", "abc", "", `{"name":"production","kind":"add","boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`)
	if preview.Code != 200 {
		t.Fatal("disabled config blocked open add preview", preview.Code, preview.Body)
	}
	s.store.db.Exec(`UPDATE managed_ops SET state='done'`)
	s.managed.snapshot.Config.Regions = map[string]managedRegion{}
	for _, id := range []string{"bbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccc"} {
		retry := managedAPIReply(t, managedAPICall(s, "add", "abc", "production", strings.ReplaceAll(add, "bbbbbbbbbbbbbbbbbbbbbb", id)))
		if retry.Operation.ID != out.Operation.ID || len(retry.Boxes) != 3 {
			t.Fatal("closed retry allocated")
		}
	}
	s.managed.snapshot.Config = validManagedConfig()
	next := managedAPIReply(t, managedAPICall(s, "add", "abc", "production", strings.ReplaceAll(add, "bbbbbbbbbbbbbbbbbbbbbb", "dddddddddddddddddddddd")))
	if next.Operation.ID == out.Operation.ID || len(next.Boxes) != 4 || next.Boxes[3].Label != "box-4" {
		t.Fatalf("new add %+v", next)
	}
	_, bs, _ := s.store.ManagedFleet(context.Background(), "abc", "production")
	tokens := map[string]bool{}
	for _, b := range bs {
		if tokens[b.ClientToken] {
			t.Fatal("recycled token")
		}
		tokens[b.ClientToken] = true
	}
}
func TestManagedAPIAdmissionGuards(t *testing.T) {
	for _, mode := range []string{"disabled", "provider", "invalid-id"} {
		t.Run(mode, func(t *testing.T) {
			s := managedAPIFixture(t)
			body := managedAPIBody("a", 2)
			switch mode {
			case "disabled":
				s.managed.snapshot.Config.Enabled = false
			case "provider":
				s.cfg.ManagedCompute = nil
			case "invalid-id":
				body = strings.ReplaceAll(body, strings.Repeat("a", 22), "bad")
			}
			w := managedAPICall(s, "create", "abc", "", body)
			if w.Code < 400 {
				t.Fatal(w.Code, w.Body)
			}
			ops, bs, err := s.store.ManagedFleet(context.Background(), "abc", "production")
			if err != nil || len(ops) != 0 || len(bs) != 0 {
				t.Fatalf("reserved on refusal %v", err)
			}
			reg, _ := openRegistry(s.cfg.Registry)
			f, _ := reg.GetFleet("production")
			if f != nil {
				t.Fatal("left claim after refusal")
			}
		})
	}
	s := managedAPIFixture(t)
	reg, _ := openRegistry(s.cfg.Registry)
	reg.CreateFleet(registry.Fleet{Name: "production", Account: "abc", Bucket: "byo-bucket"})
	w := managedAPICall(s, "add", "abc", "production", `{"boxes":1,"request_id":"aaaaaaaaaaaaaaaaaaaaaa"}`)
	if w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}
	w = managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2))
	if w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}
}
func TestManagedAPIShow(t *testing.T) {
	s := managedAPIFixture(t)
	first := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
	_, bs, _ := s.store.ManagedFleet(context.Background(), "abc", "production")
	next := bs[0]
	next.State = "enrolled"
	next.ObservedVersion = "v0.34.0"
	next.Checks = map[string]managedCheck{"storage": {State: "pending", Reason: "waiting"}}
	if ok, err := s.store.AdvanceManagedBox(context.Background(), bs[0], next); err != nil || !ok {
		t.Fatal(ok, err)
	}
	spy := &opCountStore{Store: s.cfg.Releases}
	s.cfg.Releases = spy
	out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.Boxes[0].State != "joining" || out.Boxes[0].Version != "v0.34.0" || out.Boxes[0].Checks["storage"].State != "pending" {
		t.Fatalf("%+v", out)
	}
	if len(spy.snapshot()) != 0 {
		t.Fatal("open show used store", spy.snapshot())
	}
	_, bs, _ = s.store.ManagedFleet(context.Background(), "abc", "production")
	next = bs[1]
	next.State = "publishing"
	next.ReadyAt = time.Now()
	next.LastError = "uncertain"
	next.RecoveryReason = "uncertain"
	if ok, err := s.store.AdvanceManagedBox(context.Background(), bs[1], next); err != nil || !ok {
		t.Fatal(ok, err)
	}
	s.store.db.Exec(`UPDATE managed_ops SET state='done',error='managed_partial_failure' WHERE id=?`, first.Operation.ID)
	out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.Operation.Outcome != "failed" || out.Boxes[1].State != "publishing" || out.Boxes[1].LastError != "uncertain" || len(spy.snapshot()) != 0 {
		t.Fatalf("closed uncertain %+v calls %v", out, spy.snapshot())
	}
	raw, _ := json.Marshal(out)
	for _, secret := range []string{"Image", "Subnet", "SecurityGroups", "ClientToken", "EnrolHash", "fake-bucket"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("leaked", secret)
		}
	}
}
func TestManagedAPIPreviewChangedConfig(t *testing.T) {
	s := managedAPIFixture(t)
	body := strings.Replace(managedAPIBody("a", 2), `"managed":true`, `"kind":"create"`, 1)
	w := managedAPICall(s, "plan", "abc", "", body)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var preview fleetShowPlan
	json.Unmarshal(w.Body.Bytes(), &preview)
	region := s.managed.snapshot.Config.Regions["eu-west-1"]
	region.Sizes["large"] = "m8g.large"
	s.managed.snapshot.Config.Regions["eu-west-1"] = region
	out := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
	if out.Operation.Plan.InstanceType != "m8g.large" || *out.Operation.Plan == preview {
		t.Fatal("not the reserved plan")
	}
}

func TestManagedAPISettledShow(t *testing.T) {
	s := managedAPIFixture(t)
	managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
	_, boxes, _ := s.store.ManagedFleet(context.Background(), "abc", "production")
	for _, b := range boxes {
		next := b
		next.State = "ready"
		next.ReadyAt = time.Now()
		next.DrainClearCompleted = true
		next.ObservedVersion = "v0.34.0"
		if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
			t.Fatal(ok, err)
		}
		readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{Release: "v0.35.0"}})
	}
	s.store.db.Exec(`UPDATE managed_ops SET state='done'`)
	out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.Boxes[0].Version != "v0.35.0" {
		t.Fatal("settled heartbeat stale", out)
	}
}
