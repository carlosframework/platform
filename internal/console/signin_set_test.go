package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The sign-in gate's set and clear doors (#852, spec §4, §5.3, §22; plan
// Task 13), through their real handlers on a TLS console over s3fake.

// signinGateAnswerJSON is what set and clear answer (pre-flight ruling F12).
type signinGateAnswerJSON struct {
	State   string `json:"state"`
	Pending bool   `json:"pending"`
	Cause   string `json:"cause"`
	Error   string `json:"error"`
}

// signinSetFx is a newSigninFx whose app can be gated now: its password has
// been on, proven by a touch, for over 65 minutes. ownerTok and memberTok
// are the two members' CLI tokens.
type signinSetFx struct {
	*signinFx
	ownerTok, memberTok string
}

func newSigninSetFx(t *testing.T) *signinSetFx { return newSigninSetFxWith(t, signinFxOpts{TLS: true}) }

func newSigninSetFxWith(t *testing.T, o signinFxOpts) *signinSetFx {
	t.Helper()
	fx := &signinSetFx{signinFx: newSigninFx(t, o)}
	fx.ownerTok = cliToken(t, fx.consoleFixture, fx.owner, "code-signin-set-owner")
	fx.memberTok = cliToken(t, fx.consoleFixture, fx.member, "code-signin-set-member")
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	if !o.DirStore {
		fx.stampedNow(t)
	}
	fx.advance(t, 66*time.Minute)
	return fx
}

// gateURL is app's sign-in gate door.
func (fx *signinSetFx) gateURL(app string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.acct + "/" + app + "/signin-gate"
}

// door calls the API door and returns its status, headers and answer.
func (fx *signinSetFx) door(t *testing.T, method, app, token string) (int, http.Header, signinGateAnswerJSON) {
	t.Helper()
	code, hdr, body := rawReq(t, method, fx.gateURL(app), token, "")
	var a signinGateAnswerJSON
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		a.Error = strings.TrimSpace(body)
	}
	return code, hdr, a
}

// gateRow is the app's signin_gates row, nil for none.
func (fx *signinFx) gateRow(t *testing.T, app string) map[string]any {
	t.Helper()
	rows, err := fx.st.db.Query(`SELECT state, gen, gid, done_gen, announce_pending, cause, set_by FROM signin_gates WHERE account_id = ? AND app = ?`, fx.acctID, app)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil
	}
	var state, gid, cause, by string
	var gen, done, announce int64
	if err := rows.Scan(&state, &gen, &gid, &done, &announce, &cause, &by); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"state": state, "gen": gen, "gid": gid, "done_gen": done, "announce_pending": announce, "cause": cause, "set_by": by}
}

// rawRecord edits the app's stored record as JSON, outside every writer.
func (fx *signinFx) rawRecord(t *testing.T, edit func(map[string]any)) (undo func()) {
	t.Helper()
	ctx := context.Background()
	key := provision.RecordKey(fx.acct, fx.app, fx.host)
	body, etag, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	raw, _ := json.Marshal(m)
	if etag, err = fx.rel.Put(ctx, key, raw, etag); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := fx.rel.Put(ctx, key, body, etag); err != nil {
			t.Fatal(err)
		}
	}
}

// put writes an object and returns its removal.
func (fx *signinFx) put(t *testing.T, key, body string) (undo func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := fx.rel.Put(ctx, key, []byte(body), ""); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := fx.rel.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
}

func (fx *signinFx) sql(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := fx.st.db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// TestSigninSetRefusals is §4's refusal list, item by item, through the
// door: the status and the reviewed sentence, no row written and the record
// unchanged. Each case is undone, so one console serves them all and the
// final set proves nothing else was refusing.
func TestSigninSetRefusals(t *testing.T) {
	fx := newSigninSetFx(t)
	cfg := &fx.srv.cfg
	claim := func(c domains.Claim) func() {
		b, _ := json.Marshal(c)
		return fx.put(t, domains.ClaimKey(c.Host), string(b))
	}
	two := "two." + fx.acct + "." + fx.appsDomain
	sqlUndo := func(do, undo string) func(*testing.T) func() {
		return func(t *testing.T) func() {
			fx.sql(t, do, fx.acctID, fx.app)
			return func() { fx.sql(t, undo, fx.acctID, fx.app) }
		}
	}
	const (
		oneRecord = "a sign-in gate needs an app with exactly one instance and no sidecars"
		busyRec   = "the app's instance is moving, still being seeded or in maintenance. try again when it has finished"
		shape     = "a sign-in gate needs a single instance on the platform's own boxes, with no fixed address, fleet or copies"
		pendingW  = "the app has an instance being created, removed or migrated. try again when it has finished"
		domainsM  = "a domain or path map points at this app. a sign-in gate works only at the app's own address, so remove it first"
		temporary = "the app is temporary, in the trash or being restored. a sign-in gate needs a permanent app"
		notConf   = "this deployment is not set up for sign-in gates: the console must be on https and set CONSOLE_RESERVE_PLATFORM_DOMAINS"
		noKeys    = "the console has no signing key, deployment bucket or mesh key, so it cannot run a sign-in gate"
		consoleAp = "the console's own app cannot have a sign-in gate"
		finishing = "the last change to this app's sign-in gate is still finishing. try again in a minute"
	)
	for _, c := range []struct {
		name   string
		status int
		msg    string
		do     func(t *testing.T) (undo func())
	}{
		{"1 a second instance", 409, oneRecord, func(t *testing.T) func() {
			return fx.put(t, provision.RecordKey(fx.acct, fx.app, two), `{"schema":1,"host":"`+two+`","app":"`+fx.app+`","account":"`+fx.acct+`"}`)
		}},
		{"1 a sidecar", 409, oneRecord, func(t *testing.T) func() {
			return fx.put(t, provision.SidecarRecordKey(fx.acct, fx.app, "bot"), `{"schema":1,"name":"bot","app":"`+fx.app+`","account":"`+fx.acct+`"}`)
		}},
		{"2 an upstream address", 409, shape, func(t *testing.T) func() {
			return fx.rawRecord(t, func(m map[string]any) { m["addr"] = "127.0.0.1:9" })
		}},
		{"2 a fleet box", 409, shape, func(t *testing.T) func() {
			return fx.rawRecord(t, func(m map[string]any) { m["fleet_box"] = "b" })
		}},
		{"2 ha", 409, shape, func(t *testing.T) func() {
			return fx.rawRecord(t, func(m map[string]any) { m["ha"] = true })
		}},
		{"2 a move in flight", 409, busyRec, func(t *testing.T) func() {
			return fx.rawRecord(t, func(m map[string]any) { m["move"] = map[string]any{"state": "prepare", "to": "us"} })
		}},
		{"2 an unfinished seed", 409, busyRec, func(t *testing.T) func() {
			return fx.rawRecord(t, func(m map[string]any) { m["seed"] = map[string]any{"kind": "file", "state": "ready"} })
		}},
		{"3 a pending allocation", 409, pendingW, func(t *testing.T) func() {
			if err := fx.st.BeginAllocation(Allocation{OpID: "al", Account: fx.acct, App: fx.app, Host: two, Incarnation: 1}); err != nil {
				t.Fatal(err)
			}
			return func() { fx.sql(t, `DELETE FROM host_allocations WHERE op_id = 'al'`) }
		}},
		{"3 a pending retirement", 409, pendingW, func(t *testing.T) func() {
			if err := fx.st.BeginRetirement(Retirement{OpID: "re", Kind: retireNormal, Account: fx.acct, App: fx.app, Host: two, Incarnation: 1}); err != nil {
				t.Fatal(err)
			}
			return func() { fx.sql(t, `DELETE FROM record_retirements WHERE op_id = 're'`) }
		}},
		{"3 a pending migration", 409, pendingW, func(t *testing.T) func() {
			if err := fx.st.BeginMigration(Migration{OpID: "mi", Account: fx.acct, App: fx.app, Host: two}); err != nil {
				t.Fatal(err)
			}
			return func() { fx.sql(t, `DELETE FROM record_migrations WHERE op_id = 'mi'`) }
		}},
		{"4 a claim names the app", 409, domainsM, func(t *testing.T) func() {
			return claim(domains.Claim{Schema: 1, Host: "tickets.example.com", Account: fx.acct, App: fx.app})
		}},
		{"4 another account's path map targets its host", 409, domainsM, func(t *testing.T) func() {
			return claim(domains.Claim{Schema: 1, Host: "maps.example.com", Account: "kqm", App: "x", Paths: map[string]string{"shop": fx.host}})
		}},
		{"4 an unread claim", 503, "the console could not read every domain. try again in a minute", func(t *testing.T) func() {
			return fx.put(t, domains.ClaimKey("secret.example.com"), `{not json`)
		}},
		{"5 the control-plane app", 409, consoleAp,
			sqlUndo(`UPDATE apps SET control_plane = 1 WHERE account_id = ? AND app = ?`, `UPDATE apps SET control_plane = 0 WHERE account_id = ? AND app = ?`)},
		{"5 a console hostname", 409, consoleAp, func(t *testing.T) func() {
			old := cfg.RedirectHosts
			cfg.RedirectHosts = []string{fx.host}
			return func() { cfg.RedirectHosts = old }
		}},
		{"6 a plain http origin", 409, notConf, func(t *testing.T) func() {
			old := cfg.Origin
			cfg.Origin = "http://console.test"
			return func() { cfg.Origin = old }
		}},
		{"6 platform domains not reserved", 409, notConf, func(t *testing.T) func() {
			cfg.ReservePlatformDomains = false
			return func() { cfg.ReservePlatformDomains = true }
		}},
		{"7 no signing key", 503, noKeys, func(t *testing.T) func() {
			old := cfg.Key
			cfg.Key = nil
			return func() { cfg.Key = old }
		}},
		{"7 no deployment bucket", 503, noKeys, func(t *testing.T) func() {
			old := cfg.Releases
			cfg.Releases = nil
			return func() { cfg.Releases = old }
		}},
		{"7 no mesh key", 503, noKeys, func(t *testing.T) func() {
			body, _, err := fx.rel.Get(context.Background(), edgeproof.MeshKeyObject)
			if err != nil {
				t.Fatal(err)
			}
			if err := fx.rel.Delete(context.Background(), edgeproof.MeshKeyObject); err != nil {
				t.Fatal(err)
			}
			return func() { fx.put(t, edgeproof.MeshKeyObject, string(body)) }
		}},
		// The edge signs vouchers with the rotation key when there is one
		// (internal/edge mesh.go), and MakeVoucher refuses a key under 32
		// bytes: a short effective key would leave every sign-in at 503.
		{"7 a short mesh key", 503, noKeys, func(t *testing.T) func() {
			body, _, err := fx.rel.Get(context.Background(), edgeproof.MeshKeyObject)
			if err != nil {
				t.Fatal(err)
			}
			if err := fx.rel.Delete(context.Background(), edgeproof.MeshKeyObject); err != nil {
				t.Fatal(err)
			}
			short := fx.put(t, edgeproof.MeshKeyObject, strings.Repeat("ab", 31))
			return func() { short(); fx.put(t, edgeproof.MeshKeyObject, string(body)) }
		}},
		{"7 a short rotation key", 503, noKeys, func(t *testing.T) func() {
			return fx.put(t, edgeproof.NextMeshKeyObject, strings.Repeat("ab", 16))
		}},
		{"8 a channel below the floor", 409, sfChannelMsg("canary/x", "v0.61.1"), func(t *testing.T) func() {
			fcPublish(t, fx.consoleFixture, "canary/x", "v0.61.1")
			return func() {
				if err := fx.rel.Delete(context.Background(), release.SystemPointerKey("router", "canary/x")); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"8 a box below the floor", 409, sfBoxMsg(signinFxBox, sfBelow), func(t *testing.T) func() {
			writeBoxReport(t, fx.rel, signinFxBox, sfBelow, sfDone, fx.clock.Now())
			return func() { fx.heartbeat(t) }
		}},
		{"8 a box with no release", 409, sfBoxMsg(signinFxBox, "no release"), func(t *testing.T) func() {
			writeBoxReport(t, fx.rel, signinFxBox, "", sfDone, fx.clock.Now())
			return func() { fx.heartbeat(t) }
		}},
		{"8 a silent box", 409, "box box-1 has not reported in 10 minutes", func(t *testing.T) func() {
			writeBoxReport(t, fx.rel, signinFxBox, release.SigninGateFloor, sfDone, fx.clock.Now().Add(-11*time.Minute))
			return func() { fx.heartbeat(t) }
		}},
		{"8 an unfinished apply", 409, "box box-1 is still finishing an update; try again when it has", func(t *testing.T) func() {
			writeBoxReport(t, fx.rel, signinFxBox, release.SigninGateFloor, sfRollback{prev: sfBelow, journal: true}, fx.clock.Now())
			return func() { fx.heartbeat(t) }
		}},
		{"11 an expiry", 409, temporary,
			sqlUndo(`UPDATE apps SET expires_at = 99999999999 WHERE account_id = ? AND app = ?`, `UPDATE apps SET expires_at = 0 WHERE account_id = ? AND app = ?`)},
		{"11 restoring", 409, temporary,
			sqlUndo(`UPDATE apps SET restoring = 1 WHERE account_id = ? AND app = ?`, `UPDATE apps SET restoring = 0 WHERE account_id = ? AND app = ?`)},
		{"11 a trash marker in the bucket", 409, temporary, func(t *testing.T) func() {
			if err := release.TrashApp(context.Background(), fx.rel, fx.acct, fx.app, "headless", fx.clock.Now()); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := release.RestoreApp(context.Background(), fx.rel, fx.acct, fx.app); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"13 an earlier change unfinished", 409, finishing, func(t *testing.T) func() {
			putSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 1, "gid-x")
			return func() { fx.sql(t, `DELETE FROM signin_gates`) }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			undo := c.do(t)
			defer undo()
			key := provision.RecordKey(fx.acct, fx.app, fx.host)
			before, _, _ := fx.rel.Get(context.Background(), key)
			row := fmt.Sprint(fx.gateRow(t, fx.app))
			code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
			if code != c.status || a.Error != c.msg {
				t.Errorf("set = %d %q\nwant  %d %q", code, a.Error, c.status, c.msg)
			}
			if got := fmt.Sprint(fx.gateRow(t, fx.app)); got != row {
				t.Errorf("the refused set left row %s, want %s", got, row)
			}
			if after, _, _ := fx.rel.Get(context.Background(), key); string(after) != string(before) {
				t.Errorf("the refused set changed the record:\n%s\n%s", before, after)
			}
		})
	}
	// Nothing else was refusing: the same app sets now.
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != http.StatusOK || a.State != "on" || !a.Pending || a.Cause != "" || a.Error != "" {
		t.Fatalf("set with nothing in the way = %d %+v, want 200 on, pending", code, a)
	}
	row := fx.gateRow(t, fx.app)
	if row == nil || row["state"] != "on" || row["gen"] != int64(1) || row["done_gen"] != int64(0) ||
		row["announce_pending"] != int64(1) || row["set_by"] != fx.owner || len(row["gid"].(string)) != 32 {
		t.Fatalf("the committed row is %v", row)
	}
}

// TestSigninSetRefusesOtherHost: the app's one record is not at
// <app>.<sqid>.<apps domain> (§4 item 1); the refusal names both hosts. A
// trashed app (item 11) meets the family's 404, as at every door.
func TestSigninSetRefusesOtherHost(t *testing.T) {
	fx := newSigninSetFx(t)
	if _, err := fx.st.CreateAppIn(fx.acctID, "blog", fx.owner, fx.clock.Now()); err != nil {
		t.Fatal(err)
	}
	code, _, a := fx.door(t, http.MethodPut, "blog", fx.ownerTok)
	if code != 409 || a.Error != signinOneRecordMsg {
		t.Fatalf("set with no instance = %d %q", code, a.Error)
	}
	host := "www-blog." + fx.appsDomain
	fx.put(t, provision.RecordKey(fx.acct, "blog", host),
		`{"schema":1,"host":"`+host+`","slug":"blog","app":"blog","account":"`+fx.acct+`","channel":"stable","kind":"static","gate":"x"}`)
	code, _, a = fx.door(t, http.MethodPut, "blog", fx.ownerTok)
	want := "a sign-in gate works only at the app's own address, blog.bah.oncarlos.com. this instance is at " + host
	if code != 409 || a.Error != want {
		t.Fatalf("set at another host = %d %q\nwant %q", code, a.Error, want)
	}
	fx.sql(t, `UPDATE apps SET deleted_at = 5 WHERE app = 'blog'`)
	ghost, _, gone := rawReq(t, http.MethodPut, fx.gateURL("nosuch"), fx.ownerTok, "")
	code, _, body := rawReq(t, http.MethodPut, fx.gateURL("blog"), fx.ownerTok, "")
	if code != 404 || code != ghost || body != gone {
		t.Fatalf("a trashed app = %d %q, want the unknown app's %d %q", code, body, ghost, gone)
	}
}

// TestSigninSetAt65Minutes: item 9 through the door. A first set starts the
// wait and says until when; one at exactly 65 minutes is refused without
// restarting it; one a second later is accepted. An app with no password is
// told so.
func TestSigninSetAt65Minutes(t *testing.T) {
	fx := &signinSetFx{signinFx: newSigninFx(t, signinFxOpts{TLS: true})}
	fx.ownerTok = cliToken(t, fx.consoleFixture, fx.owner, "code-signin-65-owner")
	fx.advance(t, time.Minute)
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 409 || a.Error != signinNoPasswordGateMsg {
		t.Fatalf("set with no password = %d %q", code, a.Error)
	}
	fx.gateApp(t, signinTestPassword)
	code, hdr, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	since := fx.stored(t).GateSince
	want := "the app needs its password gate on for 65 minutes first. the wait starts now: try again after " + signinTryAfter(since)
	if code != 409 || a.Error != want || since == 0 || hdr.Get("Retry-After") != "" {
		t.Fatalf("the first set = %d %q (since %d), want %q", code, a.Error, since, want)
	}
	fx.advance(t, time.Unix(since, 0).Add(65*time.Minute).Sub(fx.clock.Now()))
	code, _, a = fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	want = "the app needs its password gate on for 65 minutes, with nothing else changing. try again after " + signinTryAfter(since)
	if code != 409 || a.Error != want || fx.stored(t).GateSince != since {
		t.Fatalf("set at 65 minutes = %d %q, want %q and the wait kept", code, a.Error, want)
	}
	fx.advance(t, time.Second)
	if code, _, a = fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 || a.State != "on" {
		t.Fatalf("set at 65 minutes and a second = %d %+v", code, a)
	}
}

// TestSigninTooRecentRetryAfter: a removal moments ago answers 409 with a
// Retry-After of at most 32 seconds and no 65-minute message; nothing is
// written; after it, set touches and the wait it starts passes.
func TestSigninTooRecentRetryAfter(t *testing.T) {
	fx := newSigninSetFx(t)
	before := fx.stored(t)
	fx.srv.noteRecordDeletion(fx.acct, fx.app, time.Now())
	code, hdr, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	n, err := strconv.Atoi(hdr.Get("Retry-After"))
	if code != 409 || err != nil || n < 1 || n > 32 || a.Error != strings.ReplaceAll(signinTooRecentMsg, "{n}", strconv.Itoa(n)) {
		t.Fatalf("set right after a removal = %d, Retry-After %q, %q", code, hdr.Get("Retry-After"), a.Error)
	}
	if after := fx.stored(t); after.GateSince != before.GateSince || after.GateIndexGen != before.GateIndexGen {
		t.Fatalf("a too-recent set wrote the evidence: %+v", after)
	}
	fx.advance(t, time.Duration(n)*time.Second)
	if code, _, a = fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 409 || !strings.HasPrefix(a.Error, "a record of this app was removed since the wait began") {
		t.Fatalf("set after the Retry-After = %d %q", code, a.Error)
	}
	fx.advance(t, 66*time.Minute)
	if code, _, a = fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 {
		t.Fatalf("set after the new wait = %d %+v", code, a)
	}
}

// TestSigninSetCapAndServingBox: item 12, the 33rd account on a box and a
// placement no box serves.
func TestSigninSetCapAndServingBox(t *testing.T) {
	fx := newSigninSetFx(t)
	undo := fx.rawRecord(t, func(m map[string]any) { m["kind"], m["region"] = "instance", "ie" })
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 409 || a.Error != "no box serves the app's placement (ie), so there is nothing to gate" {
		t.Fatalf("set with no serving box = %d %q", code, a.Error)
	}
	undo()
	for id := int64(100); id < 132; id++ {
		sfOtherApp(t, fx.signinFx, id, "", true)
	}
	code, _, a = fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 409 || a.Error != fmt.Sprintf(signinCapMsg, signinFxBox) {
		t.Fatalf("the 33rd account = %d %q", code, a.Error)
	}
	fx.sql(t, `DELETE FROM signin_gates WHERE account_id = 131`)
	if code, _, a = fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 {
		t.Fatalf("the 32nd account = %d %+v", code, a)
	}
}

// TestSigninSetRefusesDemoApp (§22 item 1): a mark on the record alone, and
// one on the console registry's route alone, each refuse with the reviewed
// sentence; no row, and the record unchanged.
func TestSigninSetRefusesDemoApp(t *testing.T) {
	fx := newSigninSetFx(t)
	reg, err := openRegistry(fx.srv.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		mark func() (undo func())
	}{
		{"record only", func() func() {
			return fx.rawRecord(t, func(m map[string]any) { m["demo"] = map[string]any{"id": "d1"} })
		}},
		{"route only", func() func() {
			if err := reg.(*registry.Registry).Upsert(registry.Route{Host: fx.host, App: fx.app, Account: fx.acct, Kind: "static", Status: "live", DemoID: "d1"}); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := reg.(*registry.Registry).Delete(fx.host); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		undo := c.mark()
		before := fx.stored(t)
		code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
		if code != 409 || a.Error != "demo apps cannot have a sign-in gate" {
			t.Errorf("%s: set = %d %q", c.name, code, a.Error)
		}
		if row := fx.gateRow(t, fx.app); row != nil {
			t.Errorf("%s: row %v", c.name, row)
		}
		if after := fx.stored(t); after.Gate != before.Gate || after.RecordSeq != before.RecordSeq || after.SignIn != nil {
			t.Errorf("%s: the record changed", c.name)
		}
		undo()
	}
	if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 {
		t.Fatalf("with both marks gone = %d %+v", code, a)
	}
}

// TestSigninSetOnDirStore409: item 14, a store with no atomic conditional
// write refuses, and set writes nothing to it.
func TestSigninSetOnDirStore409(t *testing.T) {
	fx := newSigninSetFxWith(t, signinFxOpts{TLS: true, DirStore: true})
	before := wholeBucket(t, fx.rel)
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 409 || a.Error != signinStoreMsg || fx.gateRow(t, fx.app) != nil {
		t.Fatalf("set on a DirStore = %d %q, row %v", code, a.Error, fx.gateRow(t, fx.app))
	}
	wantSameBucket(t, "set on a DirStore", before, wholeBucket(t, fx.rel))
}

// ---- authorization -------------------------------------------------------------

// form posts the settings form as who, walking no step-up.
func (fx *signinSetFx) form(t *testing.T, c *http.Client, action string, csrf string) (int, string, string) {
	t.Helper()
	return postForm(t, c, fx.ts.URL+"/a/"+fx.acct+"/apps/"+fx.app+"/signin-gate", url.Values{"csrf": {csrf}, "action": {action}})
}

// flash follows a settings redirect and returns the page.
func (fx *signinSetFx) flash(t *testing.T, c *http.Client, loc string) string {
	t.Helper()
	if !strings.HasPrefix(loc, "/a/") {
		t.Fatalf("redirected to %q, want the settings page", loc)
	}
	_, _, body := get(t, c, fx.ts.URL+loc)
	return body
}

func (fx *signinSetFx) browser(t *testing.T, who string) (*http.Client, string) {
	t.Helper()
	fx.setUser(who)
	c := newBrowser(t)
	signUp(t, fx.consoleFixture, c, "code-signin-browser-"+who)
	return c, sessionToken(t, fx.consoleFixture, c)
}

func (fx *signinSetFx) wantState(t *testing.T, what, state string) {
	t.Helper()
	row := fx.gateRow(t, fx.app)
	got := "none"
	if row != nil {
		got = row["state"].(string)
	}
	if got != state {
		t.Fatalf("%s: the gate row is %s, want %s", what, got, state)
	}
}

func TestSigninAuthzMemberOn(t *testing.T) {
	fx := newSigninSetFx(t)
	if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.memberTok); code != 200 || a.State != "on" {
		t.Fatalf("a member's set = %d %+v", code, a)
	}
	fx.sql(t, `DELETE FROM signin_gates`)
	c, csrf := fx.browser(t, fx.member)
	code, loc, _ := fx.form(t, c, "on", csrf)
	if code != http.StatusSeeOther || !strings.Contains(fx.flash(t, c, loc), "Turning on the sign-in gate for shop.") {
		t.Fatalf("a member's form = %d %q", code, loc)
	}
	fx.wantState(t, "a member's form", "on")
}

// TestSigninAuthzMemberOffRefused: turning it off is the owner's. At the
// API a member is told so; at the form a member gets the owner gate's 404,
// the same bytes a member gets from the other owner-only forms, with no
// step-up offered.
func TestSigninAuthzMemberOffRefused(t *testing.T) {
	fx := newSigninSetFx(t)
	var code int
	var a signinGateAnswerJSON
	// With no gate, a finished off, and a gate on: the door refuses before it
	// answers any state.
	for _, state := range []string{"", "off", "on"} {
		if state != "" {
			setSigninGate(t, fx.st, fx.acctID, fx.app, state, 1, 1)
		}
		code, _, a = fx.door(t, http.MethodDelete, fx.app, fx.memberTok)
		if code != 403 || a.Error != "only an account owner can turn off a sign-in gate" {
			t.Fatalf("a member's clear (gate %q) = %d %+v", state, code, a)
		}
	}
	c, csrf := fx.browser(t, fx.member)
	code, loc, body := fx.form(t, c, "off", csrf)
	wcode, _, want := postForm(t, c, fx.ts.URL+"/a/"+fx.acct+"/members/remove", url.Values{"csrf": {csrf}, "address": {"x@y.z"}})
	if code != 404 || loc != "" || code != wcode || body != want {
		t.Fatalf("a member's off form = %d %q %q, want the owner gate's %d %q", code, loc, body, wcode, want)
	}
	fx.wantState(t, "after a member's clears", "on")
	// A stranger learns nothing: an app that exists and one that does not
	// answer alike, at both doors.
	strangerTok := cliToken(t, fx.consoleFixture, "eve@keymail.dev", "code-signin-stranger")
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		c1, _, b1 := rawReq(t, m, fx.gateURL(fx.app), strangerTok, "")
		c2, _, b2 := rawReq(t, m, fx.ts.URL+"/api/cli/apps/zzzzz/nosuch/signin-gate", strangerTok, "")
		if c1 != 404 || c1 != c2 || b1 != b2 {
			t.Errorf("%s as a stranger = %d %q, unknown account %d %q", m, c1, b1, c2, b2)
		}
	}
}

// TestSigninAuthzOwnerOffFreshAuth: the owner's form asks for a fresh
// passkey last, and nothing changes until it is given. The owner's API
// clear goes through. The post is the confirm card's (confirmed=1,
// TestSigninSettingsOffConfirms).
func TestSigninAuthzOwnerOffFreshAuth(t *testing.T) {
	fx := newSigninSetFx(t)
	setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 1, 1)
	c, csrf := fx.browser(t, fx.owner)
	code, loc, _ := postForm(t, c, fx.ts.URL+"/a/"+fx.acct+"/apps/"+fx.app+"/signin-gate",
		url.Values{"csrf": {csrf}, "action": {"off"}, "confirmed": {"1"}})
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("the owner's off form = %d %q, want a redirect to the passkey", code, loc)
	}
	fx.wantState(t, "before the passkey", "on")
	if _, loc, _ = completeStepUp(t, fx.consoleFixture, c, loc); !strings.Contains(fx.flash(t, c, loc), "Turning off the sign-in gate for shop.") {
		t.Fatalf("after the passkey: %q", loc)
	}
	row := fx.gateRow(t, fx.app)
	if row["state"] != "off" || row["gen"] != int64(2) || row["done_gen"] != int64(1) || row["gid"] == "gid-test" {
		t.Fatalf("the cleared row is %v", row)
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 3, 3)
	if code, _, a := fx.door(t, http.MethodDelete, fx.app, fx.ownerTok); code != 200 || a.State != "off" || !a.Pending {
		t.Fatalf("the owner's clear = %d %+v", code, a)
	}
}

func TestSigninAuthzBadCSRF(t *testing.T) {
	fx := newSigninSetFx(t)
	c, _ := fx.browser(t, fx.owner)
	for _, action := range []string{"on", "off"} {
		if code, _, _ := fx.form(t, c, action, "wrong"); code != http.StatusForbidden {
			t.Errorf("%s with a bad token = %d, want 403", action, code)
		}
	}
	fx.wantState(t, "bad CSRF", "none")
	// Signed out: the front page, as at every form.
	if code, loc, _ := fx.form(t, newBrowser(t), "off", "x"); code != http.StatusFound || loc != "/" {
		t.Errorf("signed out = %d %q", code, loc)
	}
}

func TestSigninAuthzLinkedAppRefused(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.sql(t, `UPDATE apps SET linked_link_id = 'l1' WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		if code, _, a := fx.door(t, m, fx.app, fx.ownerTok); code != 409 || a.Error == "" || a.State != "" {
			t.Errorf("%s on a linked app = %d %+v, want its 409", m, code, a)
		}
	}
	c, csrf := fx.browser(t, fx.owner)
	if code, _, _ := fx.form(t, c, "on", csrf); code != 409 {
		t.Errorf("the form on a linked app = %d", code)
	}
	fx.wantState(t, "a linked app", "none")
}

func TestSigninAuthzServiceCredentialClosed(t *testing.T) {
	for _, p := range []string{"PUT", "DELETE"} {
		found := false
		for _, d := range closedDoors {
			found = found || d == p+" /api/cli/apps/{account}/{app}/signin-gate"
		}
		if !found {
			t.Errorf("%s .../signin-gate is not in closedDoors, which every service role is dialled against", p)
		}
	}
}

// TestSigninAuditSetAndClear: one activity row per change, with the
// reviewed words and the person who did it; a repeat writes none.
func TestSigninAuditSetAndClear(t *testing.T) {
	fx := newSigninSetFx(t)
	details := func() []string {
		rows, err := fx.st.db.Query(`SELECT address, detail FROM audit WHERE account_id = ? AND app = ? AND detail LIKE '%sign-in gate%' ORDER BY id`, fx.acctID, fx.app)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var a, d string
			if err := rows.Scan(&a, &d); err != nil {
				t.Fatal(err)
			}
			out = append(out, a+": "+d)
		}
		return out
	}
	for range 2 {
		fx.door(t, http.MethodPut, fx.app, fx.memberTok)
	}
	for range 2 {
		fx.door(t, http.MethodDelete, fx.app, fx.ownerTok)
	}
	want := []string{fx.member + ": set sign-in gate on shop", fx.owner + ": cleared sign-in gate on shop"}
	if got := details(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("activity %q, want %q", got, want)
	}
}

// TestSigninRoutesRefuseOnClaimsConsole (§22 item 5): on a host-claim
// console both CLI doors and the form answer 409 with the one sentence,
// before any app read, so an app that does not exist answers the same.
func TestSigninRoutesRefuseOnClaimsConsole(t *testing.T) {
	cx := newClaimCase(t)
	for _, app := range []string{"titogo", "nosuch"} {
		for _, m := range []string{http.MethodPut, http.MethodDelete} {
			code, body := claimRefusedAPI(m, "/api/cli/apps/bab/"+app+"/signin-gate", "")(t, cx)
			if code != 409 || !strings.Contains(body, claimSigninUnsupportedMsg) {
				t.Errorf("%s %s = %d %s", m, app, code, body)
			}
		}
		for _, action := range []string{"on", "off"} {
			code, body := claimRefusedForm("/a/bab/apps/"+app+"/signin-gate", "action", action)(t, cx)
			if code != 409 || !strings.Contains(body, claimSigninUnsupportedMsg) {
				t.Errorf("form %s %s = %d %s", action, app, code, body)
			}
		}
	}
}
