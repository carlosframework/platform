package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The record-to-CLI contract and the settings section (#852, spec §5.1,
// §22 item 3; plan Task 15): gated and gate_kind from the record,
// signin_state from signin_gates, and none of the record's sign-in evidence
// in any view.

// signinEvidenceKeys are the record's fields no view may carry: the hash,
// the gate's identity and the touch's evidence.
var signinEvidenceKeys = []string{"gate", "signin", "gate_since", "gate_index_gen"}

// signinViewObjects is the list's one instance and the get's answer, each
// decoded as a JSON object.
func (fx *signinSetFx) signinViewObjects(t *testing.T) (list, get map[string]any) {
	t.Helper()
	base := fx.ts.URL + "/api/cli/apps/" + fx.acct + "/" + fx.app + "/instances"
	code, _, body := rawReq(t, http.MethodGet, base, fx.ownerTok, "")
	var page struct {
		Instances []map[string]any `json:"instances"`
	}
	var whole any
	if code != 200 || json.Unmarshal([]byte(body), &page) != nil || len(page.Instances) != 1 || json.Unmarshal([]byte(body), &whole) != nil {
		t.Fatalf("list = %d %s", code, body)
	}
	wantNoEvidence(t, "the list page", whole)
	code, _, body = rawReq(t, http.MethodGet, base+"/"+fx.host, fx.ownerTok, "")
	if code != 200 || json.Unmarshal([]byte(body), &get) != nil {
		t.Fatalf("get = %d %s", code, body)
	}
	return page.Instances[0], get
}

// signinEvidencePaths is every path in a decoded JSON value at which an
// evidence key appears: at any depth, in any object, inside arrays.
func signinEvidencePaths(v any, path string) []string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if slices.Contains(signinEvidenceKeys, k) {
				out = append(out, path+"."+k)
			}
			out = append(out, signinEvidencePaths(v[k], path+"."+k)...)
		}
	case []any:
		for i, e := range v {
			out = append(out, signinEvidencePaths(e, path+"["+strconv.Itoa(i)+"]")...)
		}
	}
	return out
}

// wantNoEvidence fails for any evidence key anywhere in v, a decoded JSON
// answer: every door test's one check.
func wantNoEvidence(t *testing.T, what string, v any) {
	t.Helper()
	for _, p := range signinEvidencePaths(v, "") {
		t.Errorf("%s carries %s", what, p)
	}
}

// TestSigninEvidenceScanNested: the check finds evidence nested in objects
// and arrays, not only at the top.
func TestSigninEvidenceScanNested(t *testing.T) {
	var v any
	if err := json.Unmarshal([]byte(`{"host":"h","instances":[{"host":"a"},{"record":{"gate":"x","signin":{"gid":"g"}}}],
		"x":{"y":[[{"gate_index_gen":1}]],"gate_since":2}}`), &v); err != nil {
		t.Fatal(err)
	}
	want := []string{".instances[1].record.gate", ".instances[1].record.signin", ".x.gate_since", ".x.y[0][0].gate_index_gen"}
	if got := signinEvidencePaths(v, ""); !slices.Equal(got, want) {
		t.Fatalf("found %q, want %q", got, want)
	}
}

// gateFields is obj's three contract fields as literal JSON (keys sorted by
// encoding/json), so a missing field reads as absent, not as a zero.
func gateFields(obj map[string]any) string {
	m := map[string]any{}
	for _, k := range []string{"gated", "gate_kind", "signin_state"} {
		if v, ok := obj[k]; ok {
			m[k] = v
		}
	}
	raw, _ := json.Marshal(m)
	return string(raw)
}

// recordViewTypes is every console type that embeds provision.Record and so
// answers with one, each built around rec. A named type the walk finds that
// is not here fails the test.
var recordViewTypes = map[string]func(rec provision.Record) any{
	"instanceListRecord": func(rec provision.Record) any { return instanceListRecord{Record: rec} },
	"instanceGetRecord":  func(rec provision.Record) any { return instanceGetRecord{Record: rec} },
	"apiRecordView":      func(rec provision.Record) any { return recordView(rec) },
}

// TestSigninViewsHideEvidence: no view of a record carries its hash, its
// sign-in gate, gate_since or gate_index_gen: the list, the get and a write
// door through their handlers, on a password-gated record whose touch wrote
// its evidence and on a sign-in record (the other write doors are
// TestSigninViewsWriteDoors); every named type in the package that embeds
// provision.Record, found by the type-checked walk, marshalled around a
// record carrying all four; and the walk finds nothing else that could carry
// a record into a response.
func TestSigninViewsHideEvidence(t *testing.T) {
	fx := newSigninSetFx(t)
	if rec := fx.stored(t); rec.Gate == "" || rec.GateSince == 0 || rec.GateIndexGen == 0 {
		t.Fatalf("fixture: the password record carries no evidence: %+v", rec)
	}
	list, get := fx.signinViewObjects(t)
	wantNoEvidence(t, "the password list", list)
	wantNoEvidence(t, "the password get", get)
	// A write door, answering through recordView on the stored record.
	code, _, body := rawReq(t, http.MethodPatch, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/instances/"+fx.host,
		fx.ownerTok, `{"steering":""}`)
	var patched map[string]any
	if code != 200 || json.Unmarshal([]byte(body), &patched) != nil || patched["host"] != fx.host {
		t.Fatalf("PATCH = %d %s", code, body)
	}
	wantNoEvidence(t, "the PATCH answer", patched)

	fx.on(t)
	if rec := fx.stored(t); rec.SignIn == nil {
		t.Fatal("fixture: the finished gate left no sign-in on the record")
	}
	list, get = fx.signinViewObjects(t)
	wantNoEvidence(t, "the sign-in list", list)
	wantNoEvidence(t, "the sign-in get", get)

	// Every named type embedding the record, as the type-checked walk finds
	// it (signinRecordWalk), is marshalled below; the walk itself refuses
	// anything else that would carry a record into a response.
	found, problems := signinRecordWalk(t, nil)
	if len(problems) > 0 {
		t.Fatalf("responses that can carry a record's evidence:\n  %s", strings.Join(problems, "\n  "))
	}
	var known []string
	for name := range recordViewTypes {
		known = append(known, name)
	}
	slices.Sort(known)
	if !slices.Equal(found, known) {
		t.Fatalf("named types embedding provision.Record: %q, the marshal below covers %q", found, known)
	}
	full := provision.Record{Host: fx.host, Gate: "$2a$10$hash", GateSince: 1765000000, GateIndexGen: 1 << 60,
		SignIn: &provision.SignInGate{Console: signinConsoleOrigin, Gen: 3, GID: "0123456789abcdef0123456789abcdef"}}
	for name, build := range recordViewTypes {
		raw, err := json.Marshal(build(full))
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		if obj["host"] != fx.host {
			t.Errorf("%s: no host in %s", name, raw)
		}
		wantNoEvidence(t, name, obj)
	}
}

// TestSigninViewsContract: the list's and the get's three gate fields, as
// literal JSON, through a real set, finish, clear and finish: the record
// says what the boxes enforce (gated, gate_kind), signin_gates what the
// owner asked for (signin_state). Six cases over §22's four values, the
// sixth a finished on with a cause (pre-flight ruling F5).
func TestSigninViewsContract(t *testing.T) {
	fx := newSigninSetFx(t)
	check := func(name, want string) {
		t.Helper()
		list, get := fx.signinViewObjects(t)
		if got := gateFields(list); got != want {
			t.Errorf("%s: list %s, want %s", name, got, want)
		}
		if got := gateFields(get); got != want {
			t.Errorf("%s: get %s, want %s", name, got, want)
		}
	}
	check("a password gate, no row", `{"gate_kind":"password","gated":true,"signin_state":""}`)
	fx.set(t) // the finisher is not run: the set stays pending
	check("a pending set", `{"gate_kind":"password","gated":true,"signin_state":"pending"}`)
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	check("on", `{"gate_kind":"signin","gated":true,"signin_state":"on"}`)
	fx.sql(t, `UPDATE signin_gates SET cause = ? WHERE account_id = ? AND app = ?`, signinCauseRecord, fx.acctID, fx.app)
	check("on, with a cause", `{"gate_kind":"signin","gated":true,"signin_state":"on"}`)
	fx.sql(t, `UPDATE signin_gates SET cause = '' WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
	fx.clear(t)
	check("a pending clear", `{"gate_kind":"signin","gated":true,"signin_state":"pending"}`)
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	check("off", `{"gate_kind":"","gated":false,"signin_state":"off"}`)
}

// TestSigninViewsGatedKeptForOldClients: gated keeps its meaning for a
// client that knows nothing of gate_kind, true for any gate: a sign-in
// record is gated even with no hash, at every view.
func TestSigninViewsGatedKeptForOldClients(t *testing.T) {
	signinOnly := provision.Record{Host: "shop.example.test", SignIn: &provision.SignInGate{Console: signinConsoleOrigin, Gen: 1, GID: "0123456789abcdef0123456789abcdef"}}
	for _, c := range []struct {
		rec       provision.Record
		gated     bool
		kind      string
		described string
	}{
		{provision.Record{Host: "shop.example.test"}, false, "", "open"},
		{provision.Record{Host: "shop.example.test", Gate: "$2a$10$hash"}, true, "password", "a password"},
		{signinOnly, true, "signin", "a sign-in gate with no hash"},
	} {
		if recordGated(c.rec) != c.gated || recordGateKind(c.rec) != c.kind {
			t.Errorf("%s: gated %v kind %q, want %v %q", c.described, recordGated(c.rec), recordGateKind(c.rec), c.gated, c.kind)
		}
		v := recordView(c.rec)
		if v.Gated != c.gated || v.GateKind != c.kind {
			t.Errorf("%s: recordView gated %v kind %q", c.described, v.Gated, v.GateKind)
		}
	}
	fx := newSigninSetFx(t)
	fx.on(t)
	list, get := fx.signinViewObjects(t)
	if list["gated"] != true || get["gated"] != true {
		t.Fatalf("a sign-in app: list gated %v, get gated %v", list["gated"], get["gated"])
	}
}

// settingsPage is the app's Domains settings page as who sees it.
func (fx *signinSetFx) settingsPage(t *testing.T, c *http.Client) string {
	t.Helper()
	code, _, body := get(t, c, fx.ts.URL+"/a/"+fx.acct+"/apps/"+fx.app+"/settings/domains")
	if code != 200 {
		t.Fatalf("settings = %d", code)
	}
	return body
}

// signinSection is the page's sign-in gate section: from its heading to the
// password gate's.
func signinSection(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, "<h2>Sign-in gate</h2>")
	j := strings.Index(page, "<h2>Password gate</h2>")
	if i < 0 || j < i {
		t.Fatalf("no sign-in gate section before the password gate's in:\n%s", page)
	}
	return page[i:j]
}

// TestSigninSettingsShowsState: the section's chip and words come from the
// pair (gate_kind, signin_state): a pending change with the password still
// on the record is switching on, one with the sign-in gate still on it is
// switching off. Turn on is any member's while it is off; Turn off is the
// owner's while it is on; the password forms give way while it protects.
func TestSigninSettingsShowsState(t *testing.T) {
	fx := newSigninSetFx(t)
	owner, _ := fx.browser(t, fx.owner)
	member, _ := fx.browser(t, fx.member)
	type want struct {
		has, hasNot []string
	}
	check := func(name string, c *http.Client, w want) {
		t.Helper()
		page := fx.settingsPage(t, c)
		sec := signinSection(t, page)
		for _, s := range w.has {
			if !strings.Contains(page, s) {
				t.Errorf("%s: no %q in the section:\n%s", name, s, sec)
			}
		}
		for _, s := range w.hasNot {
			if strings.Contains(page, s) {
				t.Errorf("%s: %q in the page:\n%s", name, s, sec)
			}
		}
	}
	const (
		on       = `name="action" value="on"`
		off      = `name="action" value="off"`
		locked   = "Turn the sign-in gate off first."
		pwForm   = `/gate" class="settings-row"`
		ownerOff = "Only an account owner can turn it off."
		stopped  = "Sign-in stopped"
		// The password row's state: the kept compatibility hash beside a
		// sign-in gate is no password anyone can use (review P3 #8).
		pwSet = "<td>Password set</td>"
	)
	offWords := []string{`<span class="chip chip-env">Off</span>`, "Only members of Shop can open the app, once they sign in here.",
		"Needs the app’s password gate on for 65 minutes first.", on, pwForm}
	check("off, the owner", owner, want{append(offWords, pwSet), []string{off, locked, "Switching"}})
	check("off, a member", member, want{append(offWords, pwSet), []string{off, locked}})

	fx.set(t)
	pendingOn := []string{`<span class="chip chip-canary">Switching on</span>`,
		"Each box switches as it catches up, usually within a minute. Until then the password still works.", locked, pwSet}
	check("switching on", owner, want{pendingOn, []string{on, off, "Switching off", pwForm}})

	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	onHelp := "Only members of Shop can open it. A sign-in lasts 12 hours. Removing a member shuts them out within seconds."
	check("on, the owner", owner, want{[]string{`<span class="chip chip-canary">On</span>`, onHelp, off, locked},
		[]string{on, ownerOff, stopped, pwForm, pwSet}})
	check("on, a member", member, want{[]string{`<span class="chip chip-canary">On</span>`, onHelp, ownerOff, locked},
		[]string{on, off, pwForm, pwSet}})

	fx.sql(t, `UPDATE signin_gates SET cause = ? WHERE account_id = ? AND app = ?`, signinCauseRecord, fx.acctID, fx.app)
	check("on, with a cause", owner, want{[]string{stopped,
		"The app&#39;s instance could not be switched over. an operator should check the console&#39;s log. Nobody can sign in until it is fixed.",
		"The app stays closed meanwhile. Turning the gate off opens it to everyone.", off}, []string{onHelp, on}})
	fx.sql(t, `UPDATE signin_gates SET cause = '' WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)

	fx.clear(t)
	check("switching off", owner, want{[]string{`<span class="chip chip-env">Switching off</span>`,
		"Each box opens it to everyone as it catches up, usually within a minute.", locked},
		[]string{on, off, "Switching on", pwForm, pwSet}})

	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	check("off again", owner, want{offWords, []string{off, locked}})
}

// TestSigninSettingsOffConfirms: the owner's Turn off is a confirm card
// first (confirm.go), saying the app opens to everyone, and changes nothing;
// the card's own post carries confirmed=1 on to the passkey.
func TestSigninSettingsOffConfirms(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.on(t)
	c, csrf := fx.browser(t, fx.owner)
	code, loc, body := fx.form(t, c, "off", csrf)
	if code != 200 || loc != "" {
		t.Fatalf("the owner's Turn off = %d %q, want the confirm card", code, loc)
	}
	for _, s := range []string{"Turn off the sign-in gate?", "Only members can open " + fx.host + " now.",
		"Turning it off opens it to everyone. Its old password is gone, so set a new one if it should stay private.",
		"Turn off and open to everyone", `name="confirmed" value="1"`, `name="action" value="off"`} {
		if !strings.Contains(body, s) {
			t.Errorf("no %q in the confirm card:\n%s", s, body)
		}
	}
	fx.wantState(t, "after the confirm card", "on")
	code, loc, _ = postForm(t, c, fx.ts.URL+"/a/"+fx.acct+"/apps/"+fx.app+"/signin-gate",
		url.Values{"csrf": {csrf}, "action": {"off"}, "confirmed": {"1"}})
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("the confirmed Turn off = %d %q, want a redirect to the passkey", code, loc)
	}
	fx.wantState(t, "before the passkey", "on")
}

// wantView fails unless obj is a record view: it carries gate_kind, which
// only the views add, and no evidence.
func wantView(t *testing.T, what string, code, wantCode int, obj map[string]any) {
	t.Helper()
	if code != wantCode {
		t.Fatalf("%s = %d %v", what, code, obj)
	}
	if _, ok := obj["gate_kind"]; !ok || obj["host"] == nil {
		t.Errorf("%s answered no record view: %v", what, obj)
	}
	wantNoEvidence(t, what, obj)
}

// TestSigninViewsWriteDoors: every write door that answers with a record
// answers with a view (TestSigninViewsHideEvidence has PATCH): the plain
// create, the --from create, the import begin, the file seed begin, and the
// channel move, both its no-op answer and a real move, on a record carrying
// all four evidence fields.
func TestSigninViewsWriteDoors(t *testing.T) {
	from := newFromFixture(t, 1)
	code, out := from.create(t, `{"host":"canary.shop.example.com","from":{"host":"main.shop.example.com"}}`)
	wantView(t, "the --from create", code, http.StatusAccepted, out)

	f := newFileSeedFixture(t)
	code, out = f.create(t, `{"host":"plain.shop.example.com"}`)
	wantView(t, "the plain create", code, http.StatusCreated, out)
	code, out = f.create(t, importBody(importHost, importSHA, 4096, importAddr))
	wantView(t, "the import begin", code, http.StatusCreated, out)
	body, sha := sqliteBytes(t)
	code, out = f.create(t, fileSeedBody(fileHost, sha, int64(len(body))))
	wantView(t, "the file seed begin", code, http.StatusCreated, out)

	const host = "web.shop.example.com"
	recordOn(t, f.fx, "shop", host, "edge")
	ctx := context.Background()
	key := provision.RecordKey(release.OpsAccount, "shop", host)
	// A password record with its touch's evidence for the move, which
	// writes; then the sign-in gate too for the no-op, which does not (only
	// the converge may write a record carrying one).
	edit := func(set func(map[string]any)) {
		t.Helper()
		raw, etag, err := f.fx.rel.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]any{}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		set(m)
		raw, _ = json.Marshal(m)
		if _, err := f.fx.rel.Put(ctx, key, raw, etag); err != nil {
			t.Fatal(err)
		}
	}
	edit(func(m map[string]any) {
		m["gate"], m["gate_since"], m["gate_index_gen"] = "$2a$10$hash", 1765000000, uint64(1)<<60
	})
	for _, c := range []struct{ to, kind string }{{"beta", "password"}, {"beta", "signin"}} {
		if c.kind == "signin" {
			edit(func(m map[string]any) {
				m["signin"] = map[string]any{"console": "https://console.test", "gen": 1, "gid": "0123456789abcdef0123456789abcdef"}
			})
		}
		code, _, resp := rawReq(t, http.MethodPost, channelURL(f.fx, "bab", "shop", host), f.token, `{"channel":"`+c.to+`"}`)
		var obj map[string]any
		_ = json.Unmarshal([]byte(resp), &obj)
		wantView(t, "the channel door ("+c.kind+")", code, http.StatusOK, obj)
		if obj["gated"] != true || obj["gate_kind"] != c.kind {
			t.Errorf("the channel door (%s): gated %v, gate_kind %v", c.kind, obj["gated"], obj["gate_kind"])
		}
	}
}

// TestSigninSettingsInterruptedDirection: the finisher writes the record
// before it finishes the row, so a set that stopped after its converge
// already has the sign-in gate on the record, and a clear has already taken
// it off. The section still says the direction the owner asked for; the
// API's pair stays the record's (spec §22 item 3).
func TestSigninSettingsInterruptedDirection(t *testing.T) {
	fx := newSigninSetFx(t)
	owner, _ := fx.browser(t, fx.owner)
	stopAt := func(at string) {
		useFinishStage(t, func(_, stage string) error {
			if stage == at {
				return errors.New("stopped at " + at)
			}
			return nil
		})
	}
	check := func(name, want, notWant string, signin bool, pair string) {
		t.Helper()
		if (fx.stored(t).SignIn != nil) != signin {
			t.Fatalf("%s: fixture: the record's sign-in gate is %+v", name, fx.stored(t).SignIn)
		}
		sec := signinSection(t, fx.settingsPage(t, owner))
		if !strings.Contains(sec, want) || strings.Contains(sec, notWant) {
			t.Errorf("%s: want %q and not %q in:\n%s", name, want, notWant, sec)
		}
		if list, _ := fx.signinViewObjects(t); gateFields(list) != pair {
			t.Errorf("%s: the list's pair is %s, want %s", name, gateFields(list), pair)
		}
	}
	fx.set(t)
	stopAt("publish")
	if err := fx.finish(); err == nil {
		t.Fatal("the stopped set finished")
	}
	check("a set stopped at publish", "Switching on", "Switching off", true,
		`{"gate_kind":"signin","gated":true,"signin_state":"pending"}`)
	signinFinishStage = nil
	if err := fx.finish(); err != nil || !fx.issuable(t) {
		t.Fatalf("finish on: %v, row %v", err, fx.gateRow(t, fx.app))
	}
	fx.clear(t)
	stopAt("index")
	if err := fx.finish(); err == nil {
		t.Fatal("the stopped clear finished")
	}
	check("a clear stopped at the announcement", "Switching off", "Switching on", false,
		`{"gate_kind":"","gated":false,"signin_state":"pending"}`)
}

// hideSigninGates makes every signin_gates read fail until the returned
// function puts the table back.
func (fx *signinSetFx) hideSigninGates(t *testing.T) (restore func()) {
	t.Helper()
	fx.sql(t, `ALTER TABLE signin_gates RENAME TO signin_gates_hidden`)
	return func() { fx.sql(t, `ALTER TABLE signin_gates_hidden RENAME TO signin_gates`) }
}

// TestSigninSettingsOffConfirmUnread: when the confirm card's read fails,
// the request stops with the door's refusal; no passkey is asked for and
// the clear never runs, even once the row could be read again.
func TestSigninSettingsOffConfirmUnread(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.on(t)
	c, csrf := fx.browser(t, fx.owner)
	restore := fx.hideSigninGates(t)
	code, loc, _ := fx.form(t, c, "off", csrf)
	restore()
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/a/") {
		t.Fatalf("Turn off with an unreadable gate = %d %q, want the settings page with a refusal", code, loc)
	}
	if page := fx.flash(t, c, loc); !strings.Contains(page, "could not check the app&#39;s sign-in gate. try again") {
		t.Fatalf("no refusal on the settings page:\n%s", page)
	}
	if row := fx.gateRow(t, fx.app); row["state"] != "on" || row["gen"] != int64(1) {
		t.Fatalf("the row after a refused Turn off is %v", row)
	}
}

// TestSigninSettingsUnreadHidesControls: when the records load but the
// gate's row cannot be read, the section says so and no control shows, nor
// the password forms, until it is known whether the gate protects the app.
func TestSigninSettingsUnreadHidesControls(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.on(t)
	for _, who := range []string{fx.owner, fx.member} {
		c, _ := fx.browser(t, who)
		restore := fx.hideSigninGates(t)
		page := fx.settingsPage(t, c)
		restore()
		sec := signinSection(t, page)
		if !strings.Contains(sec, "The sign-in gate could not be read just now. Its controls and the password gate controls are hidden until the gate can be read. Try again later.") {
			t.Errorf("%s: no unavailable line in:\n%s", who, sec)
		}
		for _, s := range []string{`name="action" value="on"`, `name="action" value="off"`, `/gate" class="settings-row"`,
			"Turn the sign-in gate off first.", `class="chip`} {
			if strings.Contains(page[strings.Index(page, "<h2>Sign-in gate</h2>"):strings.Index(page, "<h2>Rate limit</h2>")], s) {
				t.Errorf("%s: %q shows while the gate is unread", who, s)
			}
		}
	}
}
