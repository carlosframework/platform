package console

// Plan 4 Task 8: the customer doors. Most tests drive the doors over HTTP
// as account opsco's owner (inferenceOpsBy); the person-only walls are also
// called directly with a service principal (R3 P1-2).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// inferenceAppStatusDoor is the one customer door that is not closed.
const inferenceAppStatusDoor = "GET /api/cli/apps/{account}/{app}/inference"

// inferenceCustomerDoors are Task 8's five patterns.
var inferenceCustomerDoors = []string{
	"POST /api/cli/apps/{account}/{app}/inference/enable",
	"POST /api/cli/apps/{account}/{app}/inference/disable",
	inferenceAppStatusDoor,
	"GET /api/cli/accounts/{account}/inference",
	"GET /api/cli/accounts/{account}/inference/models",
}

// inferenceCustFx is an inferenceOpsFx (account opsco, app shop, sealing)
// whose owner holds a CLI token and a write budget no test exhausts.
type inferenceCustFx struct {
	*inferenceOpsFx
	tok string
}

func newInferenceCustFx(t *testing.T) *inferenceCustFx {
	t.Helper()
	o := newInferenceOpsFx(t, false)
	o.srv.cli.write = newRateLimiter(1<<20, time.Minute)
	return &inferenceCustFx{inferenceOpsFx: o, tok: mintUserToken(t, o.st, inferenceOpsBy, time.Now())}
}

// inferencePath fills a customer pattern's path for sqid/app.
func inferencePath(pattern, sqid, app string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	return method, strings.NewReplacer("{account}", sqid, "{app}", app).Replace(path)
}

// door calls pattern for sqid/app over HTTP with tok.
func (f *inferenceCustFx) door(t *testing.T, tok, pattern, sqid, app string) (int, string) {
	t.Helper()
	method, path := inferencePath(pattern, sqid, app)
	body := ""
	if method == http.MethodPost {
		body = `{}`
	}
	status, _, out := rawReq(t, method, f.ts.URL+path, tok, body)
	return status, out
}

func (f *inferenceCustFx) enableDoor(t *testing.T, app string) (int, string) {
	return f.door(t, f.tok, inferenceCustomerDoors[0], f.acct.Sqid, app)
}

func (f *inferenceCustFx) disableDoor(t *testing.T, app string) (int, string) {
	return f.door(t, f.tok, inferenceCustomerDoors[1], f.acct.Sqid, app)
}

// appStatus is app status for opsco/app as the owner, decoded.
func (f *inferenceCustFx) appStatus(t *testing.T, app string) (inferenceAppStatus, string) {
	t.Helper()
	status, body := f.door(t, f.tok, inferenceAppStatusDoor, f.acct.Sqid, app)
	if status != http.StatusOK {
		t.Fatalf("app status %s = %d %s", app, status, body)
	}
	var st inferenceAppStatus
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	return st, body
}

// accountStatus is account status for sqid as tok, decoded.
func (f *inferenceCustFx) accountStatus(t *testing.T, tok, sqid string) (inferenceAccountStatus, string) {
	t.Helper()
	status, body := f.door(t, tok, inferenceCustomerDoors[3], sqid, "")
	if status != http.StatusOK {
		t.Fatalf("account status %s = %d %s", sqid, status, body)
	}
	var st inferenceAccountStatus
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	return st, body
}

// models is models for sqid as the owner, decoded.
func (f *inferenceCustFx) models(t *testing.T, sqid string) inferenceModelsAnswer {
	t.Helper()
	status, body := f.door(t, f.tok, inferenceCustomerDoors[4], sqid, "")
	if status != http.StatusOK {
		t.Fatalf("models %s = %d %s", sqid, status, body)
	}
	var ans inferenceModelsAnswer
	if err := json.Unmarshal([]byte(body), &ans); err != nil {
		t.Fatal(err)
	}
	return ans
}

// route adds a registry route of opsco/shop.
func (f *inferenceCustFx) route(t *testing.T, rt registry.Route) {
	t.Helper()
	rt.App, rt.Account, rt.Status = "shop", f.acct.Sqid, "ready"
	if rt.Kind == "" {
		rt.Kind = "service"
	}
	f.addRoute(t, rt)
}

// ack writes a config ack at schema 2 unless schema is set.
func (f *inferenceCustFx) ack(t *testing.T, a appconfig.ConfigAck) {
	t.Helper()
	if a.Schema == 0 {
		a.Schema = appconfig.ConfigAckSchema
	}
	if a.Box == "" {
		a.Box = "box1"
	}
	if a.At.IsZero() {
		a.At = time.Now()
	}
	if err := appconfig.WriteConfigAck(context.Background(), f.rel, a); err != nil {
		t.Fatal(err)
	}
}

// beat writes box's heartbeat.
func (f *inferenceCustFx) beat(t *testing.T, hb authority.Heartbeat) {
	t.Helper()
	hb.V = 1
	raw, err := json.Marshal(hb)
	if err != nil {
		t.Fatal(err)
	}
	inferencePutKey(t, f.inferenceFx, authority.HeartbeatKey(hb.Box), raw)
}

// TestInferenceEnableDoorPersonOnly (R5, R3 P1-2): every service role,
// Admin included, meets the closed-door 403 at the four person-only doors;
// their handlers, called directly with a service principal, answer the
// plain 404 and change nothing; the four are closed doors and enable and
// disable are mint doors; app status keeps Allow(Admin).
func TestInferenceEnableDoorPersonOnly(t *testing.T) {
	f := newInferenceCustFx(t)
	closed := []string{inferenceCustomerDoors[0], inferenceCustomerDoors[1], inferenceCustomerDoors[3], inferenceCustomerDoors[4]}
	for _, role := range svcrole.All() {
		var tok string
		if role == svcrole.Platform {
			tok = platformRoleToken(t, f.st, "inf-platform")
		} else {
			tok = backupsToken(t, f.st, f.acct.ID, "inf-"+string(role), "shop", role)
		}
		for _, pattern := range closed {
			status, out := f.door(t, tok, pattern, f.acct.Sqid, "shop")
			if status != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
				t.Errorf("role %s at %s = %d %s, want the closed-door 403", role, pattern, status, out)
			}
		}
	}

	f.bucket.take()
	svc := Principal{Kind: PrincipalService, Address: "svc:inf-admin", AccountID: f.acct.ID, App: "shop",
		Role: svcrole.Admin, Name: "inf-admin"}
	vals := map[string]string{"account": f.acct.Sqid, "app": "shop"}
	for _, h := range []struct {
		name string
		h    http.HandlerFunc
	}{
		{"enable", f.srv.handleAPIInferenceEnable},
		{"disable", f.srv.handleAPIInferenceDisable},
		{"account status", f.srv.handleAPIInferenceAccountStatus},
		{"models", f.srv.handleAPIInferenceModels},
	} {
		status, body := inferenceDoorCall(t, h.h, svc, http.MethodPost, "/", vals, `{}`)
		if status != http.StatusNotFound || body != "404 page not found\n" {
			t.Errorf("%s called with a service principal = %d %q, want the plain 404", h.name, status, body)
		}
	}
	if n := inferenceCountRows(t, f.st); n != 0 {
		t.Fatalf("refused callers wrote %d rows", n)
	}
	if ev := f.bucket.take(); len(ev) != 0 {
		t.Fatalf("refused callers made bucket calls %v", ev)
	}

	for _, pattern := range closed {
		if !slices.Contains(closedDoors, pattern) || !slices.Contains(inferenceClosedDoors, pattern) {
			t.Errorf("%s is not in closedDoors and inferenceClosedDoors", pattern)
		}
		if set, ok := f.srv.cliRoles[pattern]; !ok || !set.Empty() {
			t.Errorf("%s: registered %v, want the zero Set", pattern, ok)
		}
	}
	for _, pattern := range closed[:2] {
		if !slices.ContainsFunc(mintDoors, func(m string) bool { return strings.Contains(pattern, m) }) {
			t.Errorf("%s matches no mintDoors entry", pattern)
		}
	}
	for _, m := range []string{"/inference/enable", "/inference/disable"} {
		if !slices.Contains(mintDoors, m) {
			t.Errorf("mintDoors lacks %s", m)
		}
	}
	if slices.Contains(closedDoors, inferenceAppStatusDoor) {
		t.Errorf("%s is closed; it keeps the relay's Allow(Admin)", inferenceAppStatusDoor)
	}
	if set := f.srv.cliRoles[inferenceAppStatusDoor]; !set.Permits(svcrole.Admin) || set.Permits(svcrole.Instance) {
		t.Errorf("%s: roles %v, want Admin only", inferenceAppStatusDoor, set)
	}

	// The person passes each.
	if status, body := f.enableDoor(t, "shop"); status != http.StatusOK {
		t.Fatalf("the owner's enable = %d %s", status, body)
	}
	f.accountStatus(t, f.tok, f.acct.Sqid)
	f.models(t, f.acct.Sqid)
	if status, body := f.disableDoor(t, "shop"); status != http.StatusOK {
		t.Fatalf("the owner's disable = %d %s", status, body)
	}
}

// TestInferenceSwitchDoors: enable and disable answer the row's public
// fields; Changed says whether the call changed anything; disable carries
// the three cut-offs; the refusals answer their approved words.
func TestInferenceSwitchDoors(t *testing.T) {
	f := newInferenceCustFx(t)
	status, body := f.enableDoor(t, "shop")
	if status != http.StatusOK {
		t.Fatalf("enable = %d %s", status, body)
	}
	var on inferenceSwitchAnswer
	if err := json.Unmarshal([]byte(body), &on); err != nil {
		t.Fatal(err)
	}
	row := inferenceRowAt(t, f.st, inferenceAppLifetime(t, f.st, f.acct.ID, "shop"))
	gen := row.Credentials[0].Generation
	if !on.Enabled || !on.Changed || on.Phase != inferencePhaseDone || on.Incarnation != row.Incarnation ||
		on.Generation != gen || on.Identity != inferenceIdentity("opsco", "shop", row.Incarnation, gen) ||
		on.EnabledAt != inferenceT0.Format(inferenceTimeLayout) || on.Message != "" || on.CutOff != nil {
		t.Fatalf("enable answered %+v", on)
	}
	if status, body = f.enableDoor(t, "shop"); status != http.StatusOK || inferenceJSON(t, body)["changed"] != false {
		t.Fatalf("repeat enable = %d %s, want 200 and changed false", status, body)
	}

	status, body = f.disableDoor(t, "shop")
	var off inferenceSwitchAnswer
	if err := json.Unmarshal([]byte(body), &off); err != nil || status != http.StatusOK {
		t.Fatalf("disable = %d %s (%v)", status, body, err)
	}
	if off.Enabled || !off.Changed || off.Phase != inferencePhaseDone || off.Identity != "" || off.Generation != "" ||
		off.CutOffTitle != inferenceCutOffTitle || !slices.Equal(off.CutOff, inferenceCutOffs()) {
		t.Fatalf("disable answered %+v", off)
	}
	if len(off.CutOff) != 3 || off.CutOff[2].Value != inferenceCutOffReplayValue {
		t.Fatalf("cut-offs %+v", off.CutOff)
	}
	if status, body = f.disableDoor(t, "shop"); status != http.StatusOK || inferenceJSON(t, body)["changed"] != false {
		t.Fatalf("repeat disable = %d %s, want 200 and changed false", status, body)
	}

	f.app(t, "blog")
	status, body = f.disableDoor(t, "blog")
	inferenceErrorIs(t, "disable of a never-enabled app", status, body, http.StatusNotFound,
		fmt.Sprintf(inferenceNotEnabledText, "blog"))
	if status, body = f.enableDoor(t, "nosuch"); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("enable of an unknown app = %d %q, want the plain 404", status, body)
	}

	// A failed publication: saved, 202, b.enabled_unpublished.
	f.bucket.hooks(nil, func(context.Context, []byte) error { return fmt.Errorf("put refused") })
	status, body = f.enableDoor(t, "blog")
	f.bucket.hooks(nil, nil)
	if status != http.StatusAccepted || inferenceJSON(t, body)["message"] != inferenceEnabledUnpubText ||
		inferenceJSON(t, body)["enabled"] != true {
		t.Fatalf("enable with a failing Put = %d %s, want 202 b.enabled_unpublished", status, body)
	}

	// Behind: enable 409 b.behind_enable; disable 202 b.disabled_unpublished.
	inferenceExec(t, f.st, `UPDATE inference_publish SET behind_since = ? WHERE id = 1`, inferenceT0.Unix())
	f.app(t, "docs")
	status, body = f.enableDoor(t, "docs")
	inferenceErrorIs(t, "enable while behind", status, body, http.StatusConflict, inferenceBehindEnableText)
	status, body = f.disableDoor(t, "blog")
	if status != http.StatusAccepted || inferenceJSON(t, body)["message"] != inferenceDisabledUnpubText {
		t.Fatalf("disable while behind = %d %s, want 202 b.disabled_unpublished", status, body)
	}
}

// TestInferenceStatusAdminReaches: an Admin credential bound to app shop
// reads shop's status; app blog, inference enabled, is a 404 byte-identical
// to an app that does not exist.
func TestInferenceStatusAdminReaches(t *testing.T) {
	f := newInferenceCustFx(t)
	f.app(t, "blog")
	f.enable(t, f.acct, "shop")
	f.enable(t, f.acct, "blog")
	admin := serviceToken(t, f.st, f.acct.ID, "inf-admin", "shop", svcrole.Admin)
	status, body := f.door(t, admin, inferenceAppStatusDoor, f.acct.Sqid, "shop")
	if status != http.StatusOK || inferenceJSON(t, body)["enabled"] != true {
		t.Fatalf("admin reads shop = %d %s", status, body)
	}
	bStatus, bBody := f.door(t, admin, inferenceAppStatusDoor, f.acct.Sqid, "blog")
	nStatus, nBody := f.door(t, admin, inferenceAppStatusDoor, f.acct.Sqid, "nosuch")
	if bStatus != http.StatusNotFound || bStatus != nStatus || bBody != nBody {
		t.Fatalf("admin reads blog = %d %q, unknown app = %d %q; want the same 404", bStatus, bBody, nStatus, nBody)
	}
	other := inferenceAccount(t, f.st, "othco")
	if status, body := f.door(t, admin, inferenceAppStatusDoor, other.Sqid, "shop"); status != http.StatusNotFound {
		t.Fatalf("admin reads another account = %d %s", status, body)
	}
}

// TestInferenceStatusAdoption: each route in its state, first match as
// apirelay.go orders its own. A delivered config is not adoption: only a
// current-identity ack that restarted reads adopted.
func TestInferenceStatusAdoption(t *testing.T) {
	f := newInferenceCustFx(t)
	for _, h := range []string{"a", "b", "c", "d", "e", "f", "h"} {
		f.route(t, registry.Route{Host: h + ".shop.example.com", Unit: "shop-" + h + ".service"})
	}
	f.route(t, registry.Route{Host: "s.shop.example.com", Kind: "static"})
	f.enable(t, f.acct, "shop")
	// Added after the enable, which refuses it.
	f.route(t, registry.Route{Host: "g.shop.example.com", Addr: "10.0.0.6:8080"})
	cur, _ := f.appStatus(t, "shop")
	id := cur.Identity
	if id == "" {
		t.Fatal("no identity")
	}
	prev := inferenceIdentity("opsco", "shop", cur.Incarnation, strings.Repeat("0", 16))
	f.ack(t, appconfig.ConfigAck{Host: "a.shop.example.com", Shape: "unit", Restarted: true, InferenceIdentity: id})
	f.ack(t, appconfig.ConfigAck{Host: "b.shop.example.com", Shape: "unit", Hibernating: true, InferenceIdentity: id})
	f.ack(t, appconfig.ConfigAck{Host: "c.shop.example.com", Shape: "unit", RestartError: "exit status 1", InferenceIdentity: id})
	f.ack(t, appconfig.ConfigAck{Host: "d.shop.example.com", Shape: "unit", InferenceIdentity: id})
	f.ack(t, appconfig.ConfigAck{Host: "e.shop.example.com", Shape: "unit", Schema: 1, Restarted: true})
	f.ack(t, appconfig.ConfigAck{Host: "f.shop.example.com", Shape: "unit", Restarted: true, InferenceIdentity: prev})
	f.ack(t, appconfig.ConfigAck{Host: "g.shop.example.com", Shape: "tcp-exec-file", Restarted: true, InferenceIdentity: id})
	// An older ack of a's host from another box does not outrank the newest.
	f.ack(t, appconfig.ConfigAck{Box: "box0", Host: "a.shop.example.com", Shape: "unit", Schema: 1,
		At: time.Now().Add(-time.Hour)})

	st, _ := f.appStatus(t, "shop")
	want := []inferenceRouteAdoption{
		{Host: "a.shop.example.com", State: inferenceRouteAdopted},
		{Host: "b.shop.example.com", State: inferenceRouteHibernating},
		{Host: "c.shop.example.com", State: inferenceRouteRestartFailed, Error: "exit status 1"},
		{Host: "d.shop.example.com", State: inferenceRoutePending},
		{Host: "e.shop.example.com", State: inferenceRouteAgentTooOld},
		{Host: "f.shop.example.com", State: inferenceRoutePending},
		{Host: "g.shop.example.com", State: inferenceRouteNoDelivery},
		{Host: "h.shop.example.com", State: inferenceRoutePending},
	}
	if !slices.Equal(st.Adopted, want) {
		t.Fatalf("adoption\n got %+v\nwant %+v", st.Adopted, want)
	}

	// Account status summarises the same states.
	acct, _ := f.accountStatus(t, f.tok, f.acct.Sqid)
	if len(acct.Apps) != 1 || !slices.Equal(acct.Apps[0].Adopted, want) {
		t.Fatalf("account status apps %+v", acct.Apps)
	}

	// A disabled app reads no routes or acks.
	f.disable(t, f.acct, "shop")
	if st, _ := f.appStatus(t, "shop"); len(st.Adopted) != 0 || st.Identity != "" {
		t.Fatalf("disabled: %+v", st)
	}
}

// TestInferenceStatusDrift: a member's overwrite of CARLOS_INFERENCE gives
// the D lines, recorded once: the next status reads no bundle, and account
// status shows it from the table.
func TestInferenceStatusDrift(t *testing.T) {
	f := newInferenceCustFx(t)
	f.enable(t, f.acct, "shop")
	if st, _ := f.appStatus(t, "shop"); st.Drifted || len(st.Lines) != 0 {
		t.Fatalf("before the overwrite: %+v", st)
	}
	f.overwrite(t, "shop")
	f.clock.add(time.Minute)
	f.bucket.logReads(true)
	f.bucket.take()
	st, _ := f.appStatus(t, "shop")
	at := inferenceT0.Add(time.Minute).Format(inferenceTimeLayout)
	if !st.Drifted || st.DriftedAt != at ||
		!slices.Equal(st.Lines, []string{inferenceDriftedText, fmt.Sprintf(inferenceDriftedSinceText, at)}) {
		t.Fatalf("drifted status: %+v", st)
	}
	if !slices.Contains(inferenceOps(f.bucket.take()), "read apps/opsco/shop/config.json") {
		t.Fatal("the first status did not read the bundle")
	}
	if row := inferenceRowAt(t, f.st, inferenceAppLifetime(t, f.st, f.acct.ID, "shop")); row.DriftedAt != inferenceT0.Add(time.Minute).Unix() {
		t.Fatalf("drifted_at = %d", row.DriftedAt)
	}
	f.clock.add(time.Minute)
	if st, _ := f.appStatus(t, "shop"); !st.Drifted || st.DriftedAt != at {
		t.Fatalf("second status: %+v", st)
	}
	acct, _ := f.accountStatus(t, f.tok, f.acct.Sqid)
	if slices.Contains(inferenceOps(f.bucket.take()), "read apps/opsco/shop/config.json") {
		t.Fatal("a status after the drift was recorded read the bundle")
	}
	if len(acct.Apps) != 1 || !acct.Apps[0].Drifted {
		t.Fatalf("account status apps %+v", acct.Apps)
	}
}

// inferenceTwoAccountBeat is a heartbeat carrying opsco and othco.
func inferenceTwoAccountBeat(f *inferenceCustFx, written time.Time, applied []string) authority.Heartbeat {
	return authority.Heartbeat{Box: inferenceTestBox, WrittenAt: written, ReadAt: written.Add(-30 * time.Second),
		CreditsApplied: map[string][]string{"opsco": applied, "othco": {strings.Repeat("e", 32)}},
		CreditsRefused: map[string][]string{"othco": {strings.Repeat("f", 32)}},
		Balances: map[string]authority.HeartbeatBalance{"opsco": {Currency: "eur", Available: 41_250_000},
			"othco": {Currency: "usd", Available: 99_000_000}},
		OpenGrants:           map[string]int{"opsco": 3, "othco": 7},
		AtHoldSettlements24h: 5}
}

// TestInferenceAccountStatusOwnAccountOnly: from a heartbeat of two
// accounts, only the caller's facts; the other account's sqid, figures and
// credit ids appear nowhere, nor does the deployment-wide at-hold count.
func TestInferenceAccountStatusOwnAccountOnly(t *testing.T) {
	f := newInferenceCustFx(t)
	inferenceAccount(t, f.st, "othco")
	inferenceExec(t, f.st, `INSERT INTO inference_accounts (account_sqid, currency) VALUES ('opsco', 'eur')`)
	f.beat(t, inferenceTwoAccountBeat(f, inferenceT0.Add(-2*time.Minute), nil))
	st, body := f.accountStatus(t, f.tok, "opsco")
	if st.Account != "opsco" || st.Currency != "eur" || st.Balance != "41.250000" || st.OpenGrants != 3 ||
		st.HeartbeatAge != "2 min" || st.HeartbeatStale || st.LastReadAge != "2 min" || !st.LeaseLive ||
		st.Deployment.BoxSeen != inferenceTestBox {
		t.Fatalf("account status %+v", st)
	}
	for _, leak := range []string{"othco", "99.000000", strings.Repeat("e", 32), strings.Repeat("f", 32), "at_hold", "settlement"} {
		if strings.Contains(body, leak) {
			t.Errorf("the body carries %q: %s", leak, body)
		}
	}
	// The other account's owner, asking for opsco, is a stranger.
	if err := f.st.AddMember(inferenceAccount(t, f.st, "thirdco").ID, "third@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	third := mintUserToken(t, f.st, "third@example.com", time.Now())
	if status, out := f.door(t, third, inferenceCustomerDoors[3], "opsco", ""); status != http.StatusNotFound {
		t.Fatalf("a stranger's account status = %d %s", status, out)
	}
}

// TestInferenceAccountStatusUnapplied: an applied credit, one not applied,
// one refused and one older than 90 days; Unapplied names the second only,
// Refused the third (controller ruling, Task 8 r1), Unknown is 1. With no
// heartbeat, the three recent ones are unapplied and the balance state is
// no-heartbeat; a heartbeat that does not list the account is not-listed.
func TestInferenceAccountStatusUnapplied(t *testing.T) {
	f := newInferenceCustFx(t)
	applied := inferenceCreditRow(t, f.st, "opsco", "eur", 5_000_000, inferenceT0.Add(-time.Hour))
	refused := inferenceCreditRow(t, f.st, "opsco", "eur", 4_000_000, inferenceT0.Add(-30*time.Minute))
	pending := inferenceCreditRow(t, f.st, "opsco", "eur", 6_000_000, inferenceT0.Add(-time.Minute))
	inferenceCreditRow(t, f.st, "opsco", "eur", 7_000_000, inferenceT0.Add(-91*24*time.Hour))
	st, _ := f.accountStatus(t, f.tok, "opsco")
	if st.Balance != "" || st.BalanceState != inferenceBalanceNoHeartbeat || st.HeartbeatAge != "" ||
		!slices.Equal(st.Unapplied, []string{applied, refused, pending}) || len(st.Refused) != 0 || st.Unknown != 1 {
		t.Fatalf("no heartbeat: %+v", st)
	}
	f.beat(t, authority.Heartbeat{Box: inferenceTestBox, WrittenAt: inferenceT0,
		Balances: map[string]authority.HeartbeatBalance{"othco": {Currency: "usd", Available: 1}}})
	st, _ = f.accountStatus(t, f.tok, "opsco")
	if st.Balance != "" || st.BalanceState != inferenceBalanceNotListed || st.HeartbeatAge != "0 s" {
		t.Fatalf("a heartbeat without the account: %+v", st)
	}
	hb := inferenceTwoAccountBeat(f, inferenceT0, []string{applied})
	hb.CreditsRefused["opsco"] = []string{refused}
	f.beat(t, hb)
	st, _ = f.accountStatus(t, f.tok, "opsco")
	if !slices.Equal(st.Unapplied, []string{pending}) || !slices.Equal(st.Refused, []string{refused}) || st.Unknown != 1 ||
		st.Currency != "eur" || st.Balance != "41.250000" || st.BalanceState != inferenceBalanceKnown {
		t.Fatalf("with a heartbeat: %+v", st)
	}
}

// TestInferenceStatusPublishedIsTheLastGoodPut (Astra Task 8 r1-1): after a
// good publication at revision N, an unchanged-content re-sign records N+1
// and its Put fails; both status doors still say revision N at N's time,
// with a publication owed. The next good Put (its own revision) moves them.
func TestInferenceStatusPublishedIsTheLastGoodPut(t *testing.T) {
	f := newInferenceCustFx(t)
	f.enable(t, f.acct, "shop")
	good := inferenceState(t, f.st)
	if good.Revision == 0 || good.PublishedRevision != good.Revision {
		t.Fatalf("after enable: %+v", good)
	}
	at := inferenceT0.Format(inferenceTimeLayout)
	f.clock.add(inferenceResignEvery)
	f.bucket.hooks(nil, func(context.Context, []byte) error { return fmt.Errorf("put refused") })
	if err := inferenceTickOn(f.srv); err == nil {
		t.Fatal("the re-sign with a failing Put succeeded")
	}
	f.bucket.hooks(nil, nil)
	failed := inferenceState(t, f.st)
	if failed.Revision != good.Revision+1 || failed.ContentHash != failed.PublishedHash {
		t.Fatalf("the failed re-sign did not record revision %d over unchanged content: %+v", good.Revision+1, failed)
	}
	check := func(what string, rev uint64, at string, owed bool) {
		t.Helper()
		app, _ := f.appStatus(t, "shop")
		acct, _ := f.accountStatus(t, f.tok, "opsco")
		for _, d := range []inferenceDeploymentStatus{app.Deployment, acct.Deployment} {
			if d.PublishedRevision != rev || d.PublishedAt != at || d.PublishOwed != owed {
				t.Fatalf("%s: published %d at %q, owed %v; want %d at %q, owed %v",
					what, d.PublishedRevision, d.PublishedAt, d.PublishOwed, rev, at, owed)
			}
		}
	}
	check("after the failed re-sign", good.Revision, at, true)
	f.clock.add(time.Minute)
	if err := inferenceTickOn(f.srv); err != nil {
		t.Fatal(err)
	}
	next := inferenceState(t, f.st)
	if next.PublishedRevision != next.Revision || next.Revision <= failed.Revision {
		t.Fatalf("the next tick did not publish past the failed revision: %+v", next)
	}
	check("after the next good Put", next.Revision, f.clock.Now().Format(inferenceTimeLayout), false)
}

// TestInferenceStatusHeartbeatStale (preflight F9): a heartbeat 10 or 15
// minutes old is fresh; 15 minutes and 1 s is stale, and only then does the
// door list the other heartbeats.
func TestInferenceStatusHeartbeatStale(t *testing.T) {
	f := newInferenceCustFx(t)
	for _, tc := range []struct {
		age   time.Duration
		stale bool
	}{{10 * time.Minute, false}, {15 * time.Minute, false}, {15*time.Minute + time.Second, true}} {
		f.beat(t, inferenceTwoAccountBeat(f, inferenceT0.Add(-tc.age), nil))
		st, _ := f.accountStatus(t, f.tok, "opsco")
		if st.HeartbeatStale != tc.stale || st.Balance != "41.250000" || st.Deployment.BoxSeen != inferenceTestBox {
			t.Errorf("heartbeat %v old: stale %v, balance %q, box seen %q; want stale %v",
				tc.age, st.HeartbeatStale, st.Balance, st.Deployment.BoxSeen, tc.stale)
		}
	}
}

// TestInferenceStatusBehind: behind with a last recover and a detected
// restore; both status doors carry the D line and the three times.
func TestInferenceStatusBehind(t *testing.T) {
	f := newInferenceCustFx(t)
	f.enable(t, f.acct, "shop")
	inferenceExec(t, f.st, `UPDATE inference_publish SET behind_since = ?, behind_seen_at = ?, recovered_at = ? WHERE id = 1`,
		inferenceT0.Add(time.Hour).Unix(), inferenceT0.Add(2*time.Hour).Unix(), inferenceT0.Add(-time.Hour).Unix())
	app, _ := f.appStatus(t, "shop")
	acct, _ := f.accountStatus(t, f.tok, "opsco")
	for _, d := range []inferenceDeploymentStatus{app.Deployment, acct.Deployment} {
		if !d.Behind || d.BehindSince != inferenceT0.Add(time.Hour).Format(inferenceTimeLayout) ||
			d.LastDetectedRestore != inferenceT0.Add(2*time.Hour).Format(inferenceTimeLayout) ||
			d.LastRecover != inferenceT0.Add(-time.Hour).Format(inferenceTimeLayout) ||
			!slices.Equal(d.Lines, []string{inferenceBehindText}) {
			t.Fatalf("behind deployment %+v", d)
		}
	}
	if inferenceBehindText != "console behind the bucket: run carlos inference authority recover" {
		t.Fatalf("d.behind = %q", inferenceBehindText)
	}
}

// TestInferenceStatusCleanupAndTooLarge: a row whose config removal failed
// carries the failure; an unsignable_hash equal to the projection's gives
// b.unsignable with the reason, and one the content has moved past does not.
func TestInferenceStatusCleanupAndTooLarge(t *testing.T) {
	f := newInferenceCustFx(t)
	f.enable(t, f.acct, "shop")
	if st, _ := f.appStatus(t, "shop"); st.Deployment.PublishedRevision == 0 || st.Deployment.PublishedAt == "" ||
		st.Deployment.PublishOwed || st.Deployment.TooLarge {
		t.Fatalf("after enable: %+v", st.Deployment)
	}
	lt := inferenceAppLifetime(t, f.st, f.acct.ID, "shop")
	inferenceExec(t, f.st, `UPDATE inference_apps SET enabled = 0, phase = 'config', credentials = '[]',
  resume_error = 'bundle unreadable', resume_failed_at = ? WHERE lifetime = ?`, inferenceT0.Unix(), lt)
	st, _ := f.appStatus(t, "shop")
	if st.CleanupError != "bundle unreadable" || st.CleanupFailedAt != inferenceT0.Format(inferenceTimeLayout) ||
		st.Phase != inferencePhaseConfig || st.Enabled {
		t.Fatalf("cleanup failing: %+v", st)
	}

	hash := inferenceContentHash(inferenceProject(t, f.st, f.clock.Now()))
	inferenceExec(t, f.st, `UPDATE inference_publish SET unsignable_hash = ?, unsignable_reason = 'object too large',
  publish_due = 1 WHERE id = 1`, hash)
	st, _ = f.appStatus(t, "shop")
	line := fmt.Sprintf(inferenceUnsignableText, "object too large")
	if !st.Deployment.TooLarge || !st.Deployment.PublishOwed || !slices.Contains(st.Deployment.Lines, line) {
		t.Fatalf("too large: %+v", st.Deployment)
	}
	inferenceExec(t, f.st, `UPDATE inference_publish SET unsignable_hash = 'aa' WHERE id = 1`)
	if st, _ := f.appStatus(t, "shop"); st.Deployment.TooLarge || slices.Contains(st.Deployment.Lines, line) {
		t.Fatalf("moved past the unsignable content: %+v", st.Deployment)
	}
}

// inferenceReadCounter logs the heartbeat reads and listings a door makes.
// It lists by page through the store's List, so the bounded request is the
// one this counter sees.
type inferenceReadCounter struct {
	release.Store
	mu     sync.Mutex
	events []string
}

func (c *inferenceReadCounter) log(e string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *inferenceReadCounter) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.events
	c.events = nil
	return out
}

func (c *inferenceReadCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, authority.HeartbeatPrefix) {
		c.log("get " + strings.TrimPrefix(key, authority.HeartbeatPrefix))
	}
	return c.Store.Get(ctx, key)
}

func (c *inferenceReadCounter) List(ctx context.Context, prefix string) ([]string, error) {
	c.log("list " + prefix)
	return c.Store.List(ctx, prefix)
}

func (c *inferenceReadCounter) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	c.log(fmt.Sprintf("page %s %d", prefix, limit))
	keys, err := c.Store.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	slices.Sort(keys)
	return keys[:min(len(keys), limit)], nil
}

// TestInferenceStatusBoxSeen (preflight F25): with the box set and its
// heartbeat fresh, one Get; absent or stale, that Get and one listing of
// at most 10 keys; with no box set, the listing and no Get.
func TestInferenceStatusBoxSeen(t *testing.T) {
	f := newInferenceCustFx(t)
	c := &inferenceReadCounter{Store: f.srv.cfg.Releases}
	f.srv.cfg.Releases = c
	page := "page " + authority.HeartbeatPrefix + " 10"
	expected := "get " + inferenceTestBox + ".json"
	check := func(what string, wantSeen string, want ...string) {
		t.Helper()
		c.take()
		st, _ := f.accountStatus(t, f.tok, "opsco")
		if got := c.take(); !slices.Equal(got, want) {
			t.Errorf("%s: reads %q, want %q", what, got, want)
		}
		if st.Deployment.BoxSeen != wantSeen {
			t.Errorf("%s: box seen %q, want %q", what, st.Deployment.BoxSeen, wantSeen)
		}
	}
	check("box set, no heartbeat at all", "", expected, page)
	f.beat(t, authority.Heartbeat{Box: inferenceTestBox, WrittenAt: inferenceT0})
	check("box set, fresh", inferenceTestBox, expected)
	f.beat(t, authority.Heartbeat{Box: inferenceTestBox, WrittenAt: inferenceT0.Add(-time.Hour)})
	check("box set, stale, no other", inferenceTestBox, expected, page)
	var others []string
	for i := 1; i <= 12; i++ {
		label := fmt.Sprintf("hb-%02d", i)
		others = append(others, label)
		f.beat(t, authority.Heartbeat{Box: label, WrittenAt: inferenceT0})
	}
	check("box set, stale, twelve others", strings.Join(others[:9], ", "), expected, page)
	f.srv.cfg.InferenceBox = ""
	check("box unset", strings.Join(append([]string{inferenceTestBox}, others[:9]...), ", "), page)
	st, _ := f.accountStatus(t, f.tok, "opsco")
	if st.Balance != "" || st.HeartbeatAge != "" || !slices.Contains(st.Deployment.Lines, inferenceNoBoxText) {
		t.Fatalf("box unset: %+v", st)
	}
}

// TestInferenceModelsCurrency: an alias priced in eur only is listed for an
// eur account and an account with no inference currency whose billing
// currency is eur, not for a usd one; an account with neither gets an empty
// list and models.no_currency. Each model carries its max_tokens default and
// cap.
func TestInferenceModelsCurrency(t *testing.T) {
	f := newInferenceCustFx(t)
	inferenceAliasRow(t, f.st, "fast", 100000)
	inferenceAliasRow(t, f.st, "deep", 100000)
	inferenceExec(t, f.st, `UPDATE inference_aliases SET reasoning = 1, reasoning_efforts = '["low","high"]',
  reasoning_in_cap = 1 WHERE name = 'deep'`)
	inferencePriceRow(t, f.st, "fast", "eur", 150_000, 1)
	inferencePriceRow(t, f.st, "fast", "vendor", 100_000, 2)
	inferencePriceRow(t, f.st, "deep", "usd", 1_250_000, 3)
	eur := inferenceAccount(t, f.st, "eurco")
	usd := inferenceAccount(t, f.st, "usdco")
	bill := inferenceAccount(t, f.st, "billco")
	none := inferenceAccount(t, f.st, "noneco")
	inferenceExec(t, f.st, `INSERT INTO inference_accounts (account_sqid, currency) VALUES ('eurco', 'eur'), ('usdco', 'usd')`)
	inferenceBilling(t, f.st, bill, "eur")
	inferenceBilling(t, f.st, usd, "eur") // the inference currency wins
	fast := inferenceModel{Alias: "fast", Input: "0.150000", CachedInput: "0.000000", Output: "0.600000",
		MaxTokensDefault: 1000, MaxTokensCap: 4000, ReasoningEfforts: []string{}}
	deep := inferenceModel{Alias: "deep", Input: "1.250000", CachedInput: "0.000000", Output: "5.000000",
		MaxTokensDefault: 1000, MaxTokensCap: 4000, ReasoningEfforts: []string{"low", "high"}}
	for _, tc := range []struct {
		acct     *Account
		currency string
		standIn  bool
		want     []inferenceModel
		msg      string
	}{
		{eur, "eur", false, []inferenceModel{fast}, ""},
		{usd, "usd", false, []inferenceModel{deep}, ""},
		{bill, "eur", true, []inferenceModel{fast}, ""},
		{none, "", false, []inferenceModel{}, inferenceModelsNoCurrencyText},
	} {
		ans := f.models(t, tc.acct.Sqid)
		if ans.Currency != tc.currency || ans.BillingStandIn != tc.standIn || ans.Message != tc.msg ||
			!slices.EqualFunc(ans.Models, tc.want, func(a, b inferenceModel) bool {
				return a.Alias == b.Alias && a.Input == b.Input && a.CachedInput == b.CachedInput && a.Output == b.Output &&
					a.MaxTokensDefault == b.MaxTokensDefault && a.MaxTokensCap == b.MaxTokensCap &&
					slices.Equal(a.ReasoningEfforts, b.ReasoningEfforts)
			}) {
			t.Errorf("models for %s = %+v", tc.acct.Sqid, ans)
		}
	}
}

// TestInferenceNoGatewayDoors (preflight F8): with CONSOLE_INFERENCE_URL
// unset only enable refuses (503 b.no_gateway, nothing written); disable
// retires the key (202 b.disabled_unpublished); both status doors and
// models answer 200, status with Gateway "" and the b.no_gateway line.
func TestInferenceNoGatewayDoors(t *testing.T) {
	f := newInferenceCustFx(t)
	f.app(t, "blog")
	f.enable(t, f.acct, "shop")
	f.srv.cfg.InferenceURL = ""
	status, body := f.enableDoor(t, "blog")
	inferenceErrorIs(t, "enable with no gateway", status, body, http.StatusServiceUnavailable, inferenceNoGatewayText)
	if _, lt, _ := f.st.inferenceAppByName(context.Background(), f.acct.ID, "blog"); inferenceRowCount(t, f.st, lt) != 0 {
		t.Fatal("enable with no gateway wrote a row")
	}
	status, body = f.disableDoor(t, "shop")
	if status != http.StatusAccepted || inferenceJSON(t, body)["message"] != inferenceDisabledUnpubText ||
		inferenceJSON(t, body)["enabled"] != false {
		t.Fatalf("disable with no gateway = %d %s", status, body)
	}
	if row := inferenceRowAt(t, f.st, inferenceAppLifetime(t, f.st, f.acct.ID, "shop")); row.Enabled || len(row.Credentials) != 0 {
		t.Fatalf("the key was not retired: %+v", row)
	}
	app, _ := f.appStatus(t, "shop")
	acct, _ := f.accountStatus(t, f.tok, "opsco")
	for _, d := range []inferenceDeploymentStatus{app.Deployment, acct.Deployment} {
		if d.Gateway != "" || d.Host != "" || !slices.Contains(d.Lines, inferenceNoGatewayText) {
			t.Fatalf("no gateway deployment %+v", d)
		}
	}
	f.models(t, "opsco")
}

// TestInferenceDisableWithPublisherOff (Fable final P2-1): with no gateway
// or no box the publisher never runs, so a disable finishes in the door:
// the var leaves the bundle and the row is done in the same transaction,
// rename goes through and status reads disabled. A failed removal leaves
// the row unfinished with the run-disable-again answer and status, and
// running disable again finishes it. Switching the publisher back on still
// publishes the list without the app.
func TestInferenceDisableWithPublisherOff(t *testing.T) {
	for _, tc := range []struct {
		name string
		off  func(c *Config)
		on   func(c *Config)
	}{
		{"no gateway", func(c *Config) { c.InferenceURL = "" }, func(c *Config) { c.InferenceURL = "https://inference.example.com" }},
		{"no box", func(c *Config) { c.InferenceBox = "" }, func(c *Config) { c.InferenceBox = inferenceTestBox }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInferenceCustFx(t)
			f.app(t, "blog")
			lt := f.app(t, "cart")
			for _, app := range []string{"shop", "blog", "cart"} {
				f.enable(t, f.acct, app)
			}
			tc.off(&f.srv.cfg)

			status, body := f.disableDoor(t, "shop")
			if status != http.StatusAccepted || inferenceJSON(t, body)["message"] != inferenceDisabledUnpubText {
				t.Fatalf("disable with the publisher off = %d %s", status, body)
			}
			if row := inferenceRowAt(t, f.st, inferenceAppLifetime(t, f.st, f.acct.ID, "shop")); row.Enabled ||
				row.Phase != inferencePhaseDone || len(row.Credentials) != 0 {
				t.Fatalf("row after disable %+v, want disabled and done", row)
			}
			if _, _, ok := inferenceDelivered(t, f.rel, f.priv, "opsco", "shop"); ok {
				t.Fatalf("%s is still in the bundle", inferenceVar)
			}
			if st, _ := f.appStatus(t, "shop"); st.Enabled || st.Phase != inferencePhaseDone || st.Deployment.PublisherOff != true {
				t.Fatalf("status after disable %+v, want disabled, done, publisher off", st)
			}
			if err := f.st.RenameAppIn(f.acct.ID, "shop", "store"); err != nil {
				t.Fatalf("rename after disable with the publisher off: %v", err)
			}

			// A removal that fails: unfinished, the rerun answer, and rename
			// refuses until disable runs again.
			blogKey := appconfig.Key("opsco", "blog")
			f.bucket.mu.Lock()
			f.bucket.otherPut = func(_ context.Context, key string) error {
				if key == blogKey {
					return errors.New("store unavailable")
				}
				return nil
			}
			f.bucket.mu.Unlock()
			status, body = f.disableDoor(t, "blog")
			head, _, _ := strings.Cut(inferenceDisabledCleanRerunText, "%s")
			_, tail, _ := strings.Cut(inferenceDisabledCleanRerunText, "%s")
			if got, _ := inferenceJSON(t, body)["message"].(string); status != http.StatusAccepted ||
				!strings.HasPrefix(got, head) || !strings.Contains(got, "store unavailable") || !strings.HasSuffix(got, tail) {
				t.Fatalf("disable with a failing removal = %d %s, want 202 %q", status, body, inferenceDisabledCleanRerunText)
			}
			if st, _ := f.appStatus(t, "blog"); st.Enabled || st.Phase == inferencePhaseDone || st.CleanupError == "" {
				t.Fatalf("status after a failed removal %+v, want disabled, unfinished, with the error", st)
			}
			if err := f.st.RenameAppIn(f.acct.ID, "blog", "diary"); err == nil {
				t.Fatal("rename went through while the removal had failed")
			}
			f.bucket.mu.Lock()
			f.bucket.otherPut = nil
			f.bucket.mu.Unlock()
			if status, body = f.disableDoor(t, "blog"); status != http.StatusAccepted {
				t.Fatalf("disable again = %d %s", status, body)
			}
			if row := inferenceRowAt(t, f.st, inferenceAppLifetime(t, f.st, f.acct.ID, "blog")); row.Phase != inferencePhaseDone || row.ResumeError != "" {
				t.Fatalf("row after disable again %+v, want done", row)
			}
			if _, _, ok := inferenceDelivered(t, f.rel, f.priv, "opsco", "blog"); ok {
				t.Fatalf("%s is still in blog's bundle", inferenceVar)
			}
			if err := f.st.RenameAppIn(f.acct.ID, "blog", "diary"); err != nil {
				t.Fatalf("rename after disable again: %v", err)
			}

			// A disable that reached publish just before the publisher went
			// off: disable again finishes it.
			if _, err := f.st.db.Exec(`UPDATE inference_apps SET enabled = 0, op = op + 1, phase = ?, credentials = '[]'
WHERE lifetime = ?`, inferencePhasePublish, lt); err != nil {
				t.Fatal(err)
			}
			if status, body = f.disableDoor(t, "cart"); status != http.StatusAccepted {
				t.Fatalf("disable of a row left in publish = %d %s", status, body)
			}
			if row := inferenceRowAt(t, f.st, lt); row.Phase != inferencePhaseDone {
				t.Fatalf("row left in publish after disable again: %+v, want done", row)
			}

			// Switched back on: the list without any of the apps is published.
			tc.on(&f.srv.cfg)
			f.clock.add(time.Minute)
			f.bucket.take()
			if err := inferenceTickOn(f.srv); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(inferenceOps(f.bucket.take()), "put") {
				t.Fatal("the first tick after switching on did not publish")
			}
			if names := inferenceAppNames(inferenceObject(t, f.inferenceFx)); len(names) != 0 {
				t.Fatalf("the published list names %q, want no app", names)
			}
		})
	}
}

func inferenceRowCount(t *testing.T, st *Store, lifetime string) int {
	t.Helper()
	return inferenceCount(t, st, `SELECT COUNT(*) FROM inference_apps WHERE lifetime = ?`, lifetime)
}

// TestInferenceDoorsNeverReturnKey: no enable, status or disable body
// carries the delivered key, any cik1. token or the key's hash.
func TestInferenceDoorsNeverReturnKey(t *testing.T) {
	f := newInferenceCustFx(t)
	f.route(t, registry.Route{Host: "a.shop.example.com", Unit: "shop-a.service"})
	_, enableBody := f.enableDoor(t, "shop")
	val, _, ok := inferenceDelivered(t, f.rel, f.priv, "opsco", "shop")
	if !ok || !strings.HasPrefix(val.Key, "cik1.") {
		t.Fatalf("no key delivered: %+v", val)
	}
	hash := inferenceRowAt(t, f.st, inferenceAppLifetime(t, f.st, f.acct.ID, "shop")).Credentials[0].Hash
	f.ack(t, appconfig.ConfigAck{Host: "a.shop.example.com", Shape: "unit", Restarted: true, InferenceIdentity: val.Identity})
	_, appBody := f.appStatus(t, "shop")
	_, acctBody := f.accountStatus(t, f.tok, "opsco")
	_, disableBody := f.disableDoor(t, "shop")
	for name, body := range map[string]string{"enable": enableBody, "app status": appBody, "account status": acctBody,
		"disable": disableBody} {
		for _, secret := range []string{val.Key, "cik1.", hash} {
			if strings.Contains(body, secret) {
				t.Errorf("%s body carries %q: %s", name, secret, body)
			}
		}
	}
	if !strings.Contains(enableBody, val.Identity) || !strings.Contains(appBody, `"state":"adopted"`) {
		t.Fatalf("the answers lost their public fields: %s / %s", enableBody, appBody)
	}
}

// TestInferenceStatusReadsBounded: a heartbeat read that never answers ends
// on its own deadline, and the door answers with the heartbeat unknown.
func TestInferenceStatusReadsBounded(t *testing.T) {
	f := newInferenceCustFx(t)
	f.srv.inferenceHeartbeatBudget = 100 * time.Millisecond
	f.beat(t, authority.Heartbeat{Box: inferenceTestBox, WrittenAt: inferenceT0})
	f.bucket.mu.Lock()
	f.bucket.otherGet = func(ctx context.Context, key string) error {
		if strings.HasPrefix(key, authority.HeartbeatPrefix) {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	f.bucket.mu.Unlock()
	status, body := inferenceWithin(t, "account status with a hung heartbeat", func() (int, string) {
		return f.door(t, f.tok, inferenceCustomerDoors[3], "opsco", "")
	})
	if status != http.StatusOK || inferenceJSON(t, body)["heartbeat_age"] != "" {
		t.Fatalf("account status with a hung heartbeat = %d %s", status, body)
	}
}

// TestInferenceEnableDoorBounded: a bundle write that never answers ends
// with the door's budget, 503 b.enable_timeout; the row is left for the
// worker to finish.
func TestInferenceEnableDoorBounded(t *testing.T) {
	f := newInferenceCustFx(t)
	f.srv.inferenceDoorBudget = 200 * time.Millisecond
	f.bucket.hooksOther(func(ctx context.Context, key string) error {
		if strings.HasSuffix(key, "/config.json") {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}, nil)
	status, body := inferenceWithin(t, "enable with a hung bundle", func() (int, string) { return f.enableDoor(t, "shop") })
	inferenceErrorIs(t, "enable with a hung bundle", status, body, http.StatusServiceUnavailable,
		fmt.Sprintf(inferenceEnableTimeoutText, "shop"))
	if row := inferenceRowAt(t, f.st, inferenceAppLifetime(t, f.st, f.acct.ID, "shop")); row.Phase != inferencePhaseConfig || !row.Enabled {
		t.Fatalf("row %+v, want enabled in config for the worker", row)
	}
}
