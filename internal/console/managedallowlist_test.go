package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/release"
)

// Exercise the production router, bearer authentication, account resolution,
// operator PUT, generation cache, registry and SQL reservations. No provider
// call is needed to accept either request.
func TestManagedAllowAccountsHTTP(t *testing.T) {
	const member, operator = "member@example.com", "operator@example.com"
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.SystemOperators = []string{operator}
		c.ManagedCompute, c.ManagedStorage = compute.NewFake(), fleetstore.NewFake()
		c.ManagedDeployment = "test"
		c.AlertSealKeyPath = filepath.Join(t.TempDir(), "seal")
	}})
	fx.srv.managed.watch = &managedTestWatch{ok: true}
	token := cliToken(t, fx, member, "member-login")
	ops := cliToken(t, fx, operator, "operator-login")
	if err := fx.st.CreateAccount(42, "abc", "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(42, member, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}

	var etag string
	set := func(ids []string) {
		t.Helper()
		c := validManagedConfig()
		c.AllowAccounts = ids
		raw, _ := json.Marshal(c)
		req, err := http.NewRequest(http.MethodPut, fx.ts.URL+"/api/cli/system/managed-fleets", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+ops)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("If-Match", etag)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("settings: %s", res.Status)
		}
		etag = res.Header.Get("ETag")
	}
	post := func(path, body string, want int) {
		t.Helper()
		code, out := postJSON(t, fx.ts.URL+"/api/cli/fleets/shop/"+path, json.RawMessage(body), token)
		if code != want || want == 403 && out["error"] != managedAccountDenied {
			t.Fatalf("%s: %d %+v", path, code, out)
		}
	}
	create := managedAPIBody("a", 1)
	add := `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`
	const boxes = "production/managed-boxes"
	set([]string{fx.sqid})
	post("managed-plan", strings.Replace(create, `"managed":true`, `"kind":"create"`, 1), 403)
	post("new", create, 403)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := reg.GetFleet("production"); err != nil || f != nil {
		t.Fatalf("claim on refusal: %+v %v", f, err)
	}
	set([]string{"abc"})
	post("new", create, 202)
	// Model completed storage preparation and closure before the next POST.
	finish := func() {
		t.Helper()
		if _, err := fx.st.db.Exec(`UPDATE managed_ops SET state='done' WHERE state='open'`); err != nil {
			t.Fatal(err)
		}
	}
	finish()
	if _, err := fx.st.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,prepared) VALUES('production','abc','example','eu-west-1',1)`); err != nil {
		t.Fatal(err)
	}
	set([]string{fx.sqid})
	post("managed-plan", `{"name":"production","kind":"add","boxes":1}`, 403)
	post(boxes, add, 403)
	if n := preflightCount(t, fx.st, "SELECT count(*) FROM managed_boxes"); n != 1 {
		t.Fatal(n)
	}
	set([]string{"abc"})
	post(boxes, add, 202)
	set([]string{})
	post(boxes, add, 403)
	post("new", create, 403)
	finish()
	set(nil)
	post(boxes, strings.ReplaceAll(add, strings.Repeat("b", 22), strings.Repeat("c", 22)), 202)
	post("new", strings.Replace(managedAPIBody("d", 1), "production", "second", 1), 202)
	if n := preflightCount(t, fx.st, "SELECT count(*) FROM managed_boxes"); n != 4 {
		t.Fatal(n)
	}
}

func TestManagedAllowAccountsSettings(t *testing.T) {
	s := managedAPIFixture(t)
	const operator = "operator@example.com"
	s.cfg.SystemOperators = []string{operator}
	body := `{"allow_accounts":["abc"]}`
	for _, addr := range []string{"owner@example.com", "member@example.com"} {
		if w := managedCall(s, "PUT", addr, body, ""); w.Code != 404 {
			t.Fatal(w.Code, w.Body)
		}
	}
	for _, invalid := range []string{`null`, `["abc"],"allow_accounts":[]`, `["abc","abc"]`, `["shop"]`, `["abc ","abc"]`, `"abc"`} {
		if w := managedCall(s, "PUT", operator, `{"allow_accounts":`+invalid+`}`, ""); w.Code != 400 {
			t.Fatal(invalid, w.Code, w.Body)
		}
	}
	w := managedCall(s, "PUT", operator, body, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"account_names":{"abc":"shop"}`) {
		t.Fatal(w.Code, w.Body)
	}
	if err := s.store.RenameAccount(t.Context(), 42, "renamed"); err != nil {
		t.Fatal(err)
	}
	show := managedCall(s, "GET", operator, "", "")
	if show.Code != 200 || !strings.Contains(show.Body.String(), `"abc":"renamed"`) {
		t.Fatal(show.Code, show.Body)
	}
	// Replacing from a stale display cannot restore the old name or
	// change which account is admitted.
	w = managedCall(s, "PUT", operator, w.Body.String(), show.Header().Get("ETag"))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"abc":"renamed"`) {
		t.Fatal(w.Code, w.Body)
	}
	b, tag, err := s.cfg.Releases.Get(t.Context(), managedConfigKey)
	if err != nil || bytes.Contains(b, []byte("account_names")) {
		t.Fatalf("stored %s %v", b, err)
	}
	snap, err := s.managedSnapshot(t.Context())
	if err != nil || !snap.allowsAccount("abc") || snap.allowsAccount("renamed") {
		t.Fatal(snap, err)
	}
	snap.Config.AllowAccounts[0] = "xyz"
	snap, err = s.managedSnapshot(t.Context())
	if err != nil || !snap.allowsAccount("abc") {
		t.Fatal("aliased configuration", err)
	}
	for _, test := range []struct {
		body    string
		allowed bool
	}{{`{"allow_accounts":[]}`, false}, {`{"enabled":false}`, true}} {
		w = managedCall(s, "PUT", operator, test.body, tag)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		tag = w.Header().Get("ETag")
		snap, err = s.managedSnapshot(t.Context())
		if err != nil || snap.allowsAccount("abc") != test.allowed || bytes.Contains(w.Body.Bytes(), []byte("allow_accounts")) == test.allowed {
			t.Fatal(w.Body, err)
		}
	}
}

func TestManagedAllowAccountsReservations(t *testing.T) {
	s, _ := managedDB(t)
	c := validManagedConfig()
	c.AllowAccounts = []string{"xyz"}
	r := managedReq("production", "abc")
	for _, kind := range []string{"create", "add"} {
		r.Kind = kind
		_, _, _, err := reserveTest(s, r, c)
		preflightRefusal(t, err, 403)
	}
	c.AllowAccounts = []string{"abc"}
	op, bs, _, err := reserveTest(s, r, c)
	if err != nil || len(bs) != 0 {
		t.Fatal(bs, err)
	}
	if _, err = s.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,prepared) VALUES ('production','abc','bucket','eu-west-1',1)`); err != nil {
		t.Fatal(err)
	}
	c.AllowAccounts = []string{"xyz"}
	_, err = s.AllocatePreparedManaged(t.Context(), op.ID, managedConfigSnapshot{c, 8}, "deployment", time.Now(), managedHash)
	preflightRefusal(t, err, 403)
	ops, bs, err := s.ManagedFleet(t.Context(), r.Account, r.Fleet)
	if err != nil || len(bs) != 0 || len(ops) != 1 || ops[0].State != "failed" || ops[0].Error != managedAccountDenied {
		t.Fatal(ops, bs, err)
	}
	for _, change := range []func(*managedConfig){
		func(c *managedConfig) { c.Enabled = false },
		func(c *managedConfig) { c.Ceiling = 1 },
		func(c *managedConfig) { c.AccountLimit = 1 },
		func(c *managedConfig) { delete(c.Regions, "eu-west-1") },
	} {
		c = validManagedConfig()
		c.AllowAccounts = []string{"abc"}
		change(&c)
		r.RequestID = strings.Repeat("b", 22)
		if _, _, _, err = reserveTest(s, r, c); err == nil {
			t.Fatal("listed account bypassed settings")
		}
	}
}

func TestManagedAllowAccountsLaunch(t *testing.T) {
	t.Run("before first dispatch", func(t *testing.T) {
		s, p, _, now := managedWorkerFixture(t)
		s.managed.snapshot.Config.AllowAccounts = []string{"xyz"}
		b := workerStep(t, s, now)
		if b.State != "terminated" || b.LastError != managedAccountDenied || managedHeld(t, s) != 0 || len(p.Calls()) != 0 {
			t.Fatal(b, p.Calls())
		}
	})
	t.Run("ambiguous retry after restart", func(t *testing.T) {
		s, p, _, now := managedWorkerFixture(t)
		p.FailLaunch = errors.New("connection lost")
		workerStep(t, s, now)
		p.FailLaunch = nil
		c := validManagedConfig()
		c.AllowAccounts = []string{"xyz"}
		putManagedTest(t, s.cfg.Releases, c)
		s = restartManagedWorker(t, s)
		b := workerStep(t, s, now.Add(time.Minute))
		if b.State != "launching" || b.RecoveryReason != managedAccountDenied || managedHeld(t, s) != 1 || p.Calls()["Launch"] != 1 || p.Calls()["Find"] != 1 || p.Calls()["Terminate"] != 0 {
			t.Fatal(b, p.Calls())
		}
	})
	t.Run("existing machine", func(t *testing.T) {
		s, p, now := managedE2E(t, 1)
		p.LoseLaunchResponse = true
		e2ePass(t, s, now)
		s.managed.snapshot.Config.AllowAccounts = release.ManagedFleetAccounts{}
		e2ePass(t, s, now.Add(10*time.Second))
		e2eEnrol(t, s, e2eBoxes(t, s)[0])
		e2eReady(t, s, now.Add(time.Minute))
		if b := e2eBoxes(t, s)[0]; b.State != "ready" || p.Calls()["Launch"] != 1 || p.Calls()["Terminate"] != 0 {
			t.Fatal(b, p.Calls())
		}
	})
}
