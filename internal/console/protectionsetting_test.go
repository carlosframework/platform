package console

// The record-only switch (probe-burst plan Task 5, spec §5a): the Protection
// tab's control and notice, its owner-only form door, and the CLI's telemetry
// PUT and GET carrying the protection half. Every word checked here is the
// approved burst copy deck's.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/telemetry"
)

// pbCopy is a burst deck row's approved text with its placeholders filled.
func pbCopy(t *testing.T, id string) string {
	t.Helper()
	for _, r := range parseBurstCopyDeck(t) {
		if r.ID == id {
			return r.New
		}
	}
	t.Fatalf("no deck row %s", id)
	return ""
}

// psSerial is the deployment serial boxes converge on.
func psSerial(t *testing.T, fx *consoleFixture) int64 {
	t.Helper()
	doc, _, err := release.ReadSerial(context.Background(), fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	return doc.Serial
}

// psStored is shop's stored app-level telemetry settings.
func psStored(t *testing.T, fx *consoleFixture) telemetry.Settings {
	t.Helper()
	st, _, err := telemetry.Read(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "shop"))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// psAudits is the account's protection-setting audit rows, newest first.
func psAudits(t *testing.T, fx *consoleFixture) []FeedRow {
	t.Helper()
	rows, err := fx.st.ActivityFeed(ActivityFilter{AccountID: OpsAccountID, Actions: []string{"protection-setting"}}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// psPost sends the tab's form as c, with c's own CSRF token unless csrf is
// given.
func psPost(t *testing.T, fx *consoleFixture, c *http.Client, mode string, csrf ...string) (int, string) {
	t.Helper()
	tok := sessionToken(t, fx, c)
	if len(csrf) > 0 {
		tok = csrf[0]
	}
	status, loc, _ := postForm(t, c, fx.u("/apps/shop/protection/setting"), url.Values{"csrf": {tok}, "mode": {mode}})
	return status, loc
}

// psMember adds kim to the ops account as a member and signs her in.
func psMember(t *testing.T, fx *consoleFixture) *http.Client {
	t.Helper()
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	c, _ := signInAs(t, fx, "kim@keymail.dev", "code-ps-kim")
	return c
}

// The form door is the analytics setting's: CSRF first, then the bare 404
// for anyone who is not an owner, and nothing written either way.
func TestProtectionSettingOwnerOnly(t *testing.T) {
	fx, paul := ptFixture(t)
	kim := psMember(t, fx)
	serial := psSerial(t, fx)

	if status, loc := psPost(t, fx, kim, telemetry.ProtectRecordOnly); status != http.StatusNotFound || loc != "" {
		t.Fatalf("member = %d -> %q, want the owner gate's 404", status, loc)
	}
	if status, _ := psPost(t, fx, paul, telemetry.ProtectRecordOnly, "not-the-token"); status != http.StatusForbidden {
		t.Fatalf("owner without the CSRF token = %d, want 403", status)
	}
	if st := psStored(t, fx); st.Protection != nil {
		t.Fatalf("a refused post wrote %+v", st.Protection)
	}
	if got := psSerial(t, fx); got != serial {
		t.Fatalf("a refused post moved the serial %d -> %d", serial, got)
	}
	if rows := psAudits(t, fx); len(rows) != 0 {
		t.Fatalf("a refused post was audited: %+v", rows)
	}
	// A non-member gets the 404 every app page gives.
	fx.setUser("bob@keymail.dev")
	bob := newBrowser(t)
	signUp(t, fx, bob, "code-ps-bob")
	if status, _ := psPost(t, fx, bob, telemetry.ProtectRecordOnly); status != http.StatusNotFound {
		t.Fatalf("non-member = %d, want 404", status)
	}
}

// On and off each write the app's own telemetry.json (leaving its other
// halves alone), audit, move the serial so boxes converge within seconds,
// and come back to the tab with the deck's flash.
func TestProtectionSettingWritesAndBumps(t *testing.T) {
	fx, paul := ptFixture(t)
	ctx := context.Background()
	if err := telemetry.Update(ctx, fx.rel, telemetry.AppKey(fx.sqid, "shop"), func(st *telemetry.Settings) {
		st.Analytics = &telemetry.Analytics{Count: telemetry.CountEdge}
	}); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		mode, flash string
		on          bool
	}{
		{telemetry.ProtectRecordOnly, "PB-C08", true},
		{"", "PB-C09", false},
	} {
		serial := psSerial(t, fx)
		status, loc := psPost(t, fx, paul, c.mode)
		if want := fx.path("/apps/shop/protection"); status != http.StatusSeeOther || loc != want {
			t.Fatalf("mode %q = %d -> %q, want 303 to %q", c.mode, status, loc, want)
		}
		st := psStored(t, fx)
		if telemetry.RecordOnly(st) != c.on || st.Analytics == nil || st.Analytics.Count != telemetry.CountEdge {
			t.Fatalf("mode %q stored %+v", c.mode, st)
		}
		if !c.on && st.Protection != nil {
			t.Fatalf("off left a protection block behind: %+v", st.Protection)
		}
		if got := psSerial(t, fx); got <= serial {
			t.Fatalf("mode %q did not move the serial (%d -> %d)", c.mode, serial, got)
		}
		rows := psAudits(t, fx)
		if len(rows) != i+1 || rows[0].App != "shop" || rows[0].Address != "paul@keymail.dev" {
			t.Fatalf("mode %q audit rows %+v", c.mode, rows)
		}
		if _, _, body := get(t, paul, fx.ts.URL+loc); !strings.Contains(body, pbCopy(t, c.flash)) {
			t.Fatalf("mode %q: the tab does not show %s", c.mode, c.flash)
		}
	}
	// A mode no box knows is refused and writes nothing.
	serial := psSerial(t, fx)
	if status, _ := psPost(t, fx, paul, "block"); status != http.StatusBadRequest {
		t.Fatalf("an unknown mode = %d, want 400", status)
	}
	if st := psStored(t, fx); st.Protection != nil || psSerial(t, fx) != serial {
		t.Fatalf("an unknown mode wrote %+v", st.Protection)
	}
}

// The tab says when the switch is on, to everyone who can see the tab, and
// shows the control to owners only, its button naming what it will do.
func TestProtectionTabShowsRecordOnly(t *testing.T) {
	fx, paul := ptFixture(t)
	kim := psMember(t, fx)
	heading, explain, on, off, notice := pbCopy(t, "PB-C03"), pbCopy(t, "PB-C04"), pbCopy(t, "PB-C05"), pbCopy(t, "PB-C06"), pbCopy(t, "PB-C07")

	page := ptPage(t, fx, paul, "")
	ptWant(t, page, heading, explain, on, `action="`+fx.path("/apps/shop/protection/setting")+`"`, `name="mode" value="record"`)
	ptRefuse(t, page, off, notice)
	ptRefuse(t, ptPage(t, fx, kim, ""), heading, explain, on, off, notice, "/protection/setting")

	if status, _ := psPost(t, fx, paul, telemetry.ProtectRecordOnly); status != http.StatusSeeOther {
		t.Fatalf("turn on = %d", status)
	}
	page = ptPage(t, fx, paul, "")
	ptWant(t, page, heading, explain, off, notice, `name="mode" value=""`)
	ptRefuse(t, page, on)
	page = ptPage(t, fx, kim, "")
	ptWant(t, page, notice)
	ptRefuse(t, page, heading, explain, on, off, "/protection/setting")

	// The notice stands above counts too.
	ptSeed(t, fx, 10, 2, 0, map[string]int64{"hard/secrets": 2})
	ptWant(t, ptPage(t, fx, paul, ""), notice)
}

// The CLI's telemetry PUT takes the protection half on its own: an owner's
// on and off each write, audit and move the serial exactly as an analytics
// write does, and answer what was set.
func TestAPITelemetryProtectionOnlyBumps(t *testing.T) {
	fx, _ := ptFixture(t)
	putURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/telemetry"
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ps-owner")
	for i, c := range []struct {
		body, mode string
	}{
		{`{"protection":{"mode":"record"}}`, "record"},
		{`{"protection":{"mode":""}}`, ""},
	} {
		serial := psSerial(t, fx)
		status, _, body := rawReq(t, http.MethodPut, putURL, owner, c.body)
		if status != http.StatusOK {
			t.Fatalf("%s = %d %s", c.body, status, body)
		}
		var resp map[string]string
		if err := json.Unmarshal([]byte(body), &resp); err != nil || resp["protection_mode"] != c.mode {
			t.Fatalf("%s answered %s (%v)", c.body, body, err)
		}
		if got := telemetry.RecordOnly(psStored(t, fx)); got != (c.mode == "record") {
			t.Fatalf("%s stored record-only %v", c.body, got)
		}
		if got := psSerial(t, fx); got <= serial {
			t.Fatalf("%s did not move the serial (%d -> %d)", c.body, serial, got)
		}
		if rows := psAudits(t, fx); len(rows) != i+1 || rows[0].App != "shop" {
			t.Fatalf("%s audit rows %+v", c.body, rows)
		}
	}
	if status, _, body := rawReq(t, http.MethodPut, putURL, owner, `{"protection":{"mode":"block"}}`); status != http.StatusBadRequest {
		t.Fatalf("an unknown mode = %d %s, want 400", status, body)
	}
	// A member may not, as for every half of this PUT.
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "kim@keymail.dev", "code-ps-member")
	if status, _, body := rawReq(t, http.MethodPut, putURL, member, `{"protection":{"mode":"record"}}`); status != http.StatusForbidden {
		t.Fatalf("member PUT = %d %s, want 403", status, body)
	}
	if telemetry.RecordOnly(psStored(t, fx)) {
		t.Fatal("a refused PUT wrote")
	}
}

// The Activity line a protection-only PUT writes (deck PB-C15 and PB-C16): an
// on and then an off each leave one row, and the row names what that call set.
func TestAPITelemetryProtectionAuditLine(t *testing.T) {
	fx, _ := ptFixture(t)
	putURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/telemetry"
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ps-audit")
	for _, body := range []string{`{"protection":{"mode":"record"}}`, `{"protection":{"mode":""}}`} {
		if status, _, resp := rawReq(t, http.MethodPut, putURL, owner, body); status != http.StatusOK {
			t.Fatalf("%s = %d %s", body, status, resp)
		}
	}
	// The feed is newest first: the off, then the on.
	rows := psAudits(t, fx)
	if len(rows) != 2 {
		t.Fatalf("audit rows %+v, want 2", rows)
	}
	if rows[0].Detail != "set protection to block again" {
		t.Fatalf("off row detail %q", rows[0].Detail)
	}
	if rows[1].Detail != "set protection to record only" {
		t.Fatalf("on row detail %q", rows[1].Detail)
	}
}

// The block-probes switch's Activity lines, on its own and beside record
// only (PB-C20, PB-C21): each names the switches its call named.
func TestAPITelemetryBlockProbesAuditLine(t *testing.T) {
	fx, _ := ptFixture(t)
	putURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/telemetry"
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ps-probes-audit")
	for _, c := range []struct{ body, want string }{
		{`{"protection_probes":"block"}`, "set protection to block probes"},
		{`{"protection_probes":""}`, "set protection to let probes through"},
		{`{"protection":{"mode":"record"},"protection_probes":"block"}`, "set protection to record only and protection to block probes"},
		{`{"protection_probes_except":"/wordpress"}`, "set protection to let probes through under /wordpress"},
		{`{"protection_probes_except":"/wordpress,/blog"}`, "set protection to let probes through under /wordpress, /blog"},
		{`{"protection_probes_except":""}`, "set protection to make no exceptions for probes"},
	} {
		if status, _, resp := rawReq(t, http.MethodPut, putURL, owner, c.body); status != http.StatusOK {
			t.Fatalf("%s = %d %s", c.body, status, resp)
		}
		if got := psAudits(t, fx)[0].Detail; got != c.want {
			t.Fatalf("%s: audit detail %q, want %q", c.body, got, c.want)
		}
	}
}

// The read beside the PUT: the app's stored settings as stored, for an
// Operate credential or an owner. A member reads the protection half alone,
// as the Protection tab shows it to them (#491).
func TestAPITelemetryGet(t *testing.T) {
	fx, _ := ptFixture(t)
	getURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/telemetry"
	op := serviceToken(t, fx.st, OpsAccountID, "ops", "shop", svcrole.Operate)
	makeOwner(t, fx, "paul@example.test") // the gate holds a service to its minter's role
	status, _, body := rawReq(t, http.MethodGet, getURL, op, "")
	if status != http.StatusOK || strings.TrimSpace(body) != "{}" {
		t.Fatalf("nothing stored = %d %s, want {}", status, body)
	}
	if err := telemetry.Update(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "shop"), func(st *telemetry.Settings) {
		st.Protection = &telemetry.Protection{Mode: telemetry.ProtectRecordOnly}
		st.Errors = &telemetry.Errors{LogLevel: telemetry.LogLevelWarn}
	}); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ps-get-owner")
	for _, tok := range []string{op, owner} {
		status, _, body := rawReq(t, http.MethodGet, getURL, tok, "")
		var st telemetry.Settings
		if status != http.StatusOK || json.Unmarshal([]byte(body), &st) != nil || !telemetry.RecordOnly(st) ||
			st.Errors == nil || st.Errors.LogLevel != telemetry.LogLevelWarn {
			t.Fatalf("GET = %d %s", status, body)
		}
	}
	inst := serviceToken(t, fx.st, OpsAccountID, "router", "shop", svcrole.Instance)
	if status, _, body := rawReq(t, http.MethodGet, getURL, inst, ""); status != http.StatusForbidden && status != http.StatusNotFound {
		t.Fatalf("instance token GET = %d %s", status, body)
	}
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "kim@keymail.dev", "code-ps-get-member")
	status, _, body = rawReq(t, http.MethodGet, getURL, member, "")
	var st telemetry.Settings
	if status != http.StatusOK || json.Unmarshal([]byte(body), &st) != nil || !telemetry.RecordOnly(st) ||
		st.Errors != nil || st.Analytics != nil || strings.Contains(body, "log_level") {
		t.Fatalf("member GET = %d %s, want the protection half alone", status, body)
	}
	// Nothing stored for protection: a member sees nothing at all.
	if err := telemetry.Update(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "shop"), func(st *telemetry.Settings) {
		st.Protection = nil
	}); err != nil {
		t.Fatal(err)
	}
	if status, _, body := rawReq(t, http.MethodGet, getURL, member, ""); status != http.StatusOK || strings.TrimSpace(body) != "{}" {
		t.Fatalf("member GET with no protection stored = %d %s, want {}", status, body)
	}
	// A stranger to the account gets nothing.
	stranger := cliToken(t, fx, "sam@keymail.dev", "code-ps-get-stranger")
	if status, _, body := rawReq(t, http.MethodGet, getURL, stranger, ""); status == http.StatusOK {
		t.Fatalf("non-member GET = %d %s, want a refusal", status, body)
	}
}

// The block-probes switch (discussion 2177) shares the protection half with
// the record-only switch, and each PUT moves only the one it names: turning
// record only on and off again, by the API or by the tab's button, leaves
// probes blocked.
func TestAPITelemetryProtectionSwitchesAreSeparate(t *testing.T) {
	fx, paul := ptFixture(t)
	putURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/telemetry"
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ps-probes")
	put := func(body string) map[string]string {
		t.Helper()
		serial := psSerial(t, fx)
		status, _, resp := rawReq(t, http.MethodPut, putURL, owner, body)
		var out map[string]string
		if status != http.StatusOK || json.Unmarshal([]byte(resp), &out) != nil {
			t.Fatalf("%s = %d %s", body, status, resp)
		}
		if got := psSerial(t, fx); got <= serial {
			t.Fatalf("%s did not move the serial (%d -> %d)", body, serial, got)
		}
		return out
	}
	want := func(when string, recordOnly, blockProbes bool) {
		t.Helper()
		st := psStored(t, fx)
		if telemetry.RecordOnly(st) != recordOnly || telemetry.BlockProbes(st) != blockProbes {
			t.Fatalf("%s stored %+v, want record only %v, block probes %v", when, st.Protection, recordOnly, blockProbes)
		}
	}
	resp := put(`{"protection_probes":"block"}`)
	if _, named := resp["protection_mode"]; named || resp["protection_probes"] != "block" {
		t.Fatalf("probes on answered %v", resp)
	}
	want("probes on", false, true)
	put(`{"protection":{"mode":"record"}}`)
	want("record only on", true, true)
	put(`{"protection":{"mode":""}}`)
	want("record only off", false, true)
	for _, mode := range []string{telemetry.ProtectRecordOnly, ""} {
		if status, _ := psPost(t, fx, paul, mode); status != http.StatusSeeOther {
			t.Fatalf("the tab's mode %q = %d", mode, status)
		}
		want("the tab's mode "+mode, mode != "", true)
	}
	put(`{"protection":{"mode":"record"},"protection_probes":""}`)
	want("both at once", true, false)
	// The protection half reads as it did before the second switch had a key
	// of its own: null and an empty half are the default mode, a null after a
	// value leaves the value, and a key it doesn't know is ignored.
	put(`{"protection":{"mode":null},"protection_probes":"block"}`)
	want("a null mode", false, true)
	put(`{"protection":{"mode":"record","mode":null}}`)
	want("a null after a value", true, true)
	put(`{"protection":{}}`)
	want("an empty half", false, true)
	put(`{"protection":{"mode":"record","probes":""}}`)
	want("a key the half doesn't know", true, true)
	put(`{"protection":{"mode":"record"},"protection_probes":null}`)
	want("null probes, which name nothing", true, true)
	put(`{"protection":{"mode":""},"protection_probes":""}`)
	if st := psStored(t, fx); st.Protection != nil {
		t.Fatalf("both off left a protection block behind: %+v", st.Protection)
	}

	serial := psSerial(t, fx)
	if status, _, body := rawReq(t, http.MethodPut, putURL, owner, `{"protection_probes":"tarpit"}`); status != http.StatusBadRequest {
		t.Fatalf("an unknown probes value = %d %s, want 400", status, body)
	}
	if st := psStored(t, fx); st.Protection != nil || psSerial(t, fx) != serial {
		t.Fatalf("a refused PUT wrote %+v", st.Protection)
	}
}

// The exceptions have a key of their own, a comma-separated list that each
// PUT replaces. They outlive the switch being turned off and on, are stored
// as the edge compares them, and a bad list changes nothing.
func TestAPITelemetryProbesExceptions(t *testing.T) {
	fx, _ := ptFixture(t)
	putURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/telemetry"
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ps-except")
	for _, c := range []struct {
		body   string
		echo   string
		stored *telemetry.Protection
	}{
		{`{"protection_probes_except":"/WordPress/, /blog/old"}`, "/wordpress,/blog/old", &telemetry.Protection{Probes: telemetry.ProbesOffExcept, ProbesExcept: "/wordpress,/blog/old"}},
		{`{"protection_probes":"block"}`, "", &telemetry.Protection{Probes: telemetry.ProbesBlockExcept, ProbesExcept: "/wordpress,/blog/old"}},
		{`{"protection":{"mode":"record"}}`, "", &telemetry.Protection{Mode: "record", Probes: telemetry.ProbesBlockExcept, ProbesExcept: "/wordpress,/blog/old"}},
		{`{"protection":{"mode":""},"protection_probes_except":"/blog"}`, "/blog", &telemetry.Protection{Probes: telemetry.ProbesBlockExcept, ProbesExcept: "/blog"}},
		{`{"protection_probes":""}`, "", &telemetry.Protection{Probes: telemetry.ProbesOffExcept, ProbesExcept: "/blog"}},
		{`{"protection_probes":"block","protection_probes_except":""}`, "", &telemetry.Protection{Probes: telemetry.ProbesBlock}},
		{`{"protection_probes":""}`, "", nil},
	} {
		serial := psSerial(t, fx)
		status, _, resp := rawReq(t, http.MethodPut, putURL, owner, c.body)
		var out map[string]string
		if status != http.StatusOK || json.Unmarshal([]byte(resp), &out) != nil {
			t.Fatalf("%s = %d %s", c.body, status, resp)
		}
		if echo, named := out["protection_probes_except"]; echo != c.echo || named != strings.Contains(c.body, "except") {
			t.Fatalf("%s answered %v", c.body, out)
		}
		if got := psStored(t, fx).Protection; (got == nil) != (c.stored == nil) || got != nil && *got != *c.stored {
			t.Fatalf("%s stored %+v, want %+v", c.body, got, c.stored)
		}
		if psSerial(t, fx) <= serial {
			t.Fatalf("%s did not move the serial", c.body)
		}
	}
	for _, bad := range []string{`"/"`, `"wordpress"`, `"/a/../b"`, `["/wordpress"]`} {
		body := `{"protection_probes":"block","protection_probes_except":` + bad + `}`
		if status, _, resp := rawReq(t, http.MethodPut, putURL, owner, body); status != http.StatusBadRequest {
			t.Fatalf("%s = %d %s, want 400", body, status, resp)
		}
		if st := psStored(t, fx); st.Protection != nil {
			t.Fatalf("a refused PUT wrote %+v", st.Protection)
		}
	}
}

// v0.73.0 drops the exceptions when it rewrites the file, but keeps the value
// that says there were some. Until somebody names them again, or says there
// are none, turning block probes on or off is refused and changes nothing,
// whatever else the PUT holds. Record only still works.
func TestAPITelemetryProbesExceptionsLost(t *testing.T) {
	fx, _ := ptFixture(t)
	putURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/telemetry"
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ps-lost")
	// The stored bytes hold a field this version does not know, so any
	// rewrite at all, even of the same settings, would change them.
	key := telemetry.AppKey(fx.sqid, "shop")
	stored := func() (string, string) {
		t.Helper()
		b, etag, err := fx.rel.Get(context.Background(), key)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(b), etag
	}
	lose := func(probes string) string {
		t.Helper()
		_, etag := stored()
		raw := `{"later": 1, "protection": {"probes": "` + probes + `"}}`
		if _, err := fx.rel.Put(context.Background(), key, []byte(raw), etag); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, marker := range []string{telemetry.ProbesBlockExcept, telemetry.ProbesOffExcept} {
		for _, body := range []string{`{"protection_probes":"block"}`, `{"protection_probes":""}`, `{"protection":{"mode":"record"},"protection_probes":"block"}`} {
			raw := lose(marker)
			audits, serial := len(psAudits(t, fx)), psSerial(t, fx)
			status, _, resp := rawReq(t, http.MethodPut, putURL, owner, body)
			if status != http.StatusConflict || !strings.Contains(resp, "exceptions") {
				t.Fatalf("%s over %s = %d %s, want 409", body, marker, status, resp)
			}
			if got, _ := stored(); got != raw || len(psAudits(t, fx)) != audits || psSerial(t, fx) != serial {
				t.Fatalf("%s over %s wrote something: %s", body, marker, got)
			}
		}
		for body, want := range map[string]*telemetry.Protection{
			`{"protection":{"mode":"record"}}`:                                 {Mode: "record", Probes: marker},
			`{"protection_probes":"block","protection_probes_except":"/blog"}`: {Probes: telemetry.ProbesBlockExcept, ProbesExcept: "/blog"},
			`{"protection_probes":"block","protection_probes_except":""}`:      {Probes: telemetry.ProbesBlock},
		} {
			lose(marker)
			if status, _, resp := rawReq(t, http.MethodPut, putURL, owner, body); status != http.StatusOK || *psStored(t, fx).Protection != *want {
				t.Fatalf("%s over %s = %d %s, stored %+v", body, marker, status, resp, psStored(t, fx).Protection)
			}
		}
	}
}
