package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/svcrole"
)

// actWorld is a console with an ops owner, a moderator credential, a way to
// send email, and two accounts: held (opHeldFixture's) and a free one the
// moderator may act on, whose app is shop.
type actWorld struct {
	fx         *consoleFixture
	mail       *fakeConsoleMail
	held, free *Account
	owner, mod string
	clock      time.Time
}

func newActWorld(t *testing.T) *actWorld {
	t.Helper()
	fx, held := opHeldFixture(t)
	w := &actWorld{fx: fx, held: held, mail: &fakeConsoleMail{ready: true}, clock: planNow}
	fx.srv.consoleMail, fx.srv.sendFederated = w.mail, nil
	fx.srv.opNow = func() time.Time { return w.clock }
	fx.srv.cfg.ModeratorPolicy = &ModeratorPolicy{DailyLimit: 5}
	fx.srv.confirmTransport = answers{}
	w.mod = moderatorToken(t, fx.st)
	w.owner = cliToken(t, fx, modOwner, "code-act-owner")
	w.free = planAccount(t, fx, 901)
	if _, err := fx.st.CreateAppIn(w.free.ID, "shop", "o@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	return w
}

// post calls an operator door and waits for what it started.
func (w *actWorld) post(t *testing.T, tok, path string, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	status, _, answer := rawReq(t, http.MethodPost, w.fx.ts.URL+opDoor+path, tok, string(raw))
	w.fx.srv.actionRuns.Wait()
	var out map[string]any
	_ = json.Unmarshal([]byte(answer), &out) // nil for the bare 404
	return status, out
}

func (w *actWorld) detail(t *testing.T, id int64) operatorActionDetail {
	t.Helper()
	var v operatorActionDetail
	opGet(t, w.fx, w.owner, fmt.Sprintf("actions/%d", id), &v)
	return v
}

func idIn(t *testing.T, out map[string]any) int64 {
	t.Helper()
	n, _ := out["id"].(float64)
	if n == 0 {
		t.Fatalf("no id in %v", out)
	}
	return int64(n)
}

func why(reason, evidence string) map[string]any {
	return map[string]any{"reason": reason, "evidence": evidence}
}

// answers is what each host answers a confirmation with; one that is not
// listed doesn't answer.
type answers map[string]http.Header

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) {
	h, ok := a[r.URL.Host]
	if !ok {
		return nil, errors.New("no answer")
	}
	res := &http.Response{StatusCode: http.StatusOK, Header: h, Body: http.NoBody, Request: r}
	if h.Get(confirmAnswerHeader) != "" {
		res.StatusCode = http.StatusServiceUnavailable
	}
	if h.Get("Location") != "" {
		res.StatusCode = http.StatusFound
	}
	return res, nil
}

// TestOperatorActs drives each kind from the door to the restore, as an ops
// owner and as a moderator.
func TestOperatorActs(t *testing.T) {
	w := newActWorld(t)
	st := w.fx.st
	person := "owner" + w.free.Sqid + "@example.com"
	opUser(t, st, person, planNow)
	ctx := context.Background()
	for _, c := range []struct {
		path, kind string
		off        func() bool
	}{
		{"accounts/" + w.free.Sqid + "/suspend", actionAccount, func() bool { k, _ := w.fx.srv.suspension(ctx, w.free.ID, ""); return k != "" }},
		{"accounts/" + w.free.Sqid + "/apps/shop/takedown", actionApp, func() bool { k, _ := w.fx.srv.suspension(ctx, w.free.ID, "shop"); return k != "" }},
		{"people/" + person + "/suspend", actionPerson, func() bool { off, _ := st.PersonSuspended(ctx, person); return off }},
	} {
		for who, tok := range map[string]string{"owner": w.owner, "moderator": w.mod} {
			status, out := w.post(t, tok, c.path, why("Phishing", "https://shop.example.com/login"))
			if status != http.StatusAccepted || out["kind"] != c.kind || out["by_agent"] != (who == "moderator") || !c.off() {
				t.Fatalf("%s %s = %d %v, off %v", who, c.path, status, out, c.off())
			}
			id := idIn(t, out)
			if status, out := w.post(t, w.owner, c.path, why("Again", "")); status != http.StatusConflict || out["code"] != "open" || idIn(t, out) != id {
				t.Errorf("%s twice = %d %v, want 409 naming %d", c.path, status, out, id)
			}
			if c.kind != actionPerson {
				d := w.detail(t, id)
				for _, part := range []string{partApps, partEmail, partPush, partStorage} {
					if d.Parts[part] != partDone {
						t.Errorf("%s: %s = %q, want done", c.path, part, d.Parts[part])
					}
				}
			}
			restore := fmt.Sprintf("actions/%d/restore", id)
			if status, out := w.post(t, tok, restore, map[string]any{"reason": "A mistake"}); status != http.StatusAccepted || out["undone"] == nil || c.off() {
				t.Errorf("%s restore = %d %v, off %v", c.path, status, out, c.off())
			}
			if status, out := w.post(t, w.owner, restore, map[string]any{"reason": "Again"}); status != http.StatusConflict || out["code"] != "undone" {
				t.Errorf("%s restored twice = %d %v", c.path, status, out)
			}
		}
	}
}

// TestOperatorActRefusals: each refusal says why, and records nothing.
func TestOperatorActRefusals(t *testing.T) {
	w := newActWorld(t)
	path := "accounts/" + w.free.Sqid + "/suspend"
	actions := func() int { return countWhere(t, w.fx.st, "operator_actions", "1 = 1") }
	want := func(name, tok, path string, body map[string]any, status int, code string) {
		t.Helper()
		before := actions()
		got, out := w.post(t, tok, path, body)
		if got != status || out["code"] != code || out["error"] == "" || out["error"] == nil {
			t.Errorf("%s = %d %v, want %d %s", name, got, out, status, code)
		}
		if actions() != before {
			t.Errorf("%s recorded an action", name)
		}
	}
	want("no reason", w.owner, path, why("  ", "x"), 400, "reason")
	want("a long reason", w.owner, path, why(strings.Repeat("x", actionReasonMax+1), ""), 400, "too_long")
	want("long evidence", w.owner, path, why("r", strings.Repeat("x", actionEvidenceMax+1)), 400, "too_long")
	want("no such account", w.owner, "accounts/zzz/suspend", why("r", ""), 404, "account")
	want("no such app", w.owner, "accounts/"+w.free.Sqid+"/apps/nope/takedown", why("r", ""), 404, "app")
	want("no such person", w.owner, "people/nobody@example.com/suspend", why("r", ""), 404, "person")
	want("the ops account", w.owner, "accounts/"+w.fx.sqid+"/suspend", why("r", ""), 403, "protected")
	want("no such action", w.owner, "actions/999/restore", why("r", ""), 404, "action")
	want("a moderator without evidence", w.mod, path, why("r", ""), 400, "evidence")

	w.fx.srv.cfg.ModeratorPolicy = &ModeratorPolicy{DailyLimit: 5, Protected: []string{w.free.Sqid}}
	want("a protected account", w.mod, path, why("r", "e"), 403, "protected")
	w.fx.srv.cfg.ModeratorPolicy = nil
	want("no policy", w.mod, path, why("r", "e"), 403, "no_limit")
	w.fx.srv.cfg.ModeratorPolicy = &ModeratorPolicy{DailyLimit: 1}

	w.mail.ready = false
	want("no way to email", w.mod, path, why("r", "e"), 409, "no_ops_email")
	w.mail.ready = true

	status, out := w.post(t, w.mod, path, why("r", "e"))
	if status != http.StatusAccepted {
		t.Fatalf("a moderator within its limit = %d %v", status, out)
	}
	agents := idIn(t, out)
	want("over the limit", w.mod, "accounts/"+w.free.Sqid+"/apps/shop/takedown", why("r", "e"), 429, "limit")
	// Past the limit nothing about the target is said, not even that it is
	// protected.
	want("over the limit, protected", w.mod, "accounts/"+w.fx.sqid+"/suspend", why("r", "e"), 429, "limit")

	status, out = w.post(t, w.owner, "accounts/"+w.held.Sqid+"/suspend", why("r", ""))
	if status != http.StatusAccepted {
		t.Fatalf("an owner = %d %v", status, out)
	}
	want("a moderator restoring a person's", w.mod, fmt.Sprintf("actions/%d/restore", idIn(t, out)), why("r", ""), 403, "not_yours")
	other, err := w.fx.st.NewServicePrincipal(OpsAccountID, "second", "", svcrole.Moderator, modOwner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want("a moderator restoring another's", other, fmt.Sprintf("actions/%d/restore", agents), why("r", ""), 403, "not_yours")

	w.fx.srv.cfg.PlanCatalog = nil
	want("no plans", w.owner, "accounts/"+w.free.Sqid+"/apps/shop/takedown", why("r", ""), 409, "no_plans")
	person := "owner" + w.free.Sqid + "@example.com"
	opUser(t, w.fx.st, person, planNow)
	if status, out := w.post(t, w.owner, "people/"+person+"/suspend", why("r", "")); status != http.StatusAccepted {
		t.Errorf("a person with no plans = %d %v, want it to work", status, out)
	}
}

// TestOperatorActionEmails: who is told, when, and what it says.
func TestOperatorActionEmails(t *testing.T) {
	const evidence = "https://shop.example.com/login asked for a password\nHTTP://a.example too, shop.example.org, me@login.php. Version 1.2"
	w := newActWorld(t)
	path := "accounts/" + w.free.Sqid + "/suspend"
	owner := "owner" + w.free.Sqid + "@example.com"
	sentTo := func(to string) (bodies []string) {
		for _, m := range w.mail.sentCopy() {
			if who, body, _ := strings.Cut(m, "|"); who == to {
				bodies = append(bodies, body)
			}
		}
		return bodies
	}
	status, out := w.post(t, w.mod, path, why("Phishing \u202e", evidence))
	if status != http.StatusAccepted || out["notice"] != opMailHeld || out["ops_email"] == "" {
		t.Fatalf("a moderator = %d %v", status, out)
	}
	id := idIn(t, out)
	ops := sentTo(modOwner)
	if len(ops) != 1 || len(sentTo(owner)) != 0 {
		t.Fatalf("ops owner got %d, the owner %d; want 1 and 0", len(ops), len(sentTo(owner)))
	}
	for _, has := range []string{"Phishing", "hxxps://shop[.]example[.]com/login", "hxxp://a[.]example", "shop[.]example[.]org", "login[.]php", "Version 1.2", fmt.Sprintf("carlos operator restore %d --reason", id)} {
		if !strings.Contains(strings.ToLower(ops[0]), strings.ToLower(has)) {
			t.Errorf("the ops email lacks %q:\n%s", has, ops[0])
		}
	}
	if strings.Contains(strings.ToLower(ops[0]), "http") || strings.Contains(ops[0], "\u202e") {
		t.Errorf("the ops email has a live address or a control character:\n%s", ops[0])
	}

	notice := fmt.Sprintf("actions/%d/notice", id)
	if status, _ := w.post(t, w.mod, notice, map[string]any{"do": "send"}); status != http.StatusNotFound {
		t.Errorf("a moderator's notice = %d, want 404", status)
	}
	if status, out := w.post(t, w.owner, notice, map[string]any{"do": "maybe"}); status != 400 {
		t.Errorf("do maybe = %d %v", status, out)
	}
	if status, out := w.post(t, w.owner, notice, map[string]any{"do": "send"}); status != http.StatusAccepted {
		t.Fatalf("send = %d %v", status, out)
	}
	if status, out := w.post(t, w.owner, notice, map[string]any{"do": "drop"}); status != 409 || out["code"] != "no_notice" {
		t.Errorf("a second decision = %d %v", status, out)
	}
	told := sentTo(owner)
	if len(told) != 1 || strings.Contains(told[0], "Phishing") || strings.Contains(told[0], "login") || strings.Contains(told[0], modOwner) {
		t.Fatalf("the owner was told %q, want one email with no reason, evidence or name", told)
	}
	if d := w.detail(t, id); d.Notice != opMailSent || d.OpsEmail != opMailSent {
		t.Errorf("notice %q, ops email %q, want both sent", d.Notice, d.OpsEmail)
	}

	// A person's action tells the owner at once, unless held.
	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", id), why("r", ""))
	status, out = w.post(t, w.owner, path, map[string]any{"reason": "r", "hold_notice": true})
	if status != http.StatusAccepted || out["notice"] != opMailHeld || out["ops_email"] != "" || len(sentTo(owner)) != 1 {
		t.Errorf("held = %d %v, %d sent", status, out, len(sentTo(owner)))
	}
	id = idIn(t, out)
	if status, out := w.post(t, w.owner, fmt.Sprintf("actions/%d/notice", id), map[string]any{"do": "drop"}); status != http.StatusAccepted || out["notice"] != opMailDropped {
		t.Errorf("drop = %d %v", status, out)
	}
	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", id), why("r", ""))
	if status, _ := w.post(t, w.owner, path, why("r", "")); status != http.StatusAccepted || len(sentTo(owner)) != 2 {
		t.Errorf("not held = %d, %d sent, want 2", status, len(sentTo(owner)))
	}
}

// TestOperatorEmailRetries: an email that fails shows as unsent, survives a
// restart and goes out once. A restore takes back a notice nobody has had.
func TestOperatorEmailRetries(t *testing.T) {
	w := newActWorld(t)
	ctx := context.Background()
	w.mail.setErr(errors.New("down"))
	_, out := w.post(t, w.mod, "accounts/"+w.free.Sqid+"/suspend", why("r", "e"))
	id := idIn(t, out)
	if d := w.detail(t, id); d.OpsEmail != opMailQueued {
		t.Errorf("ops email = %q, want queued", d.OpsEmail)
	}
	w.mail.setErr(nil)
	w.fx.srv.operatorMailPass(ctx)
	if n := len(w.mail.sentCopy()); n != 0 {
		t.Errorf("sent %d with no wait", n)
	}
	for range 3 {
		w.clock = w.clock.Add(2 * time.Minute)
		w.fx.srv.operatorMailPass(ctx)
	}
	ops := countWhere(t, w.fx.st, "memberships", "account_id = "+fmt.Sprint(OpsAccountID)+" AND role = 'owner'")
	if n := len(w.mail.sentCopy()); n != ops || ops == 0 || w.detail(t, id).OpsEmail != opMailSent {
		t.Errorf("sent %d, %q; want one to each of the %d ops owners", n, w.detail(t, id).OpsEmail, ops)
	}

	// Two passes at once send one email.
	w.mail.setErr(errors.New("down"))
	_, out = w.post(t, w.owner, "accounts/"+w.free.Sqid+"/apps/shop/takedown", why("r", ""))
	id = idIn(t, out)
	w.mail.setErr(nil)
	w.clock = w.clock.Add(2 * time.Minute)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { w.fx.srv.operatorMailPass(ctx) })
	}
	wg.Wait()
	if n := len(w.mail.sentCopy()); n != ops+1 {
		t.Errorf("four passes made it %d emails, want %d", n, ops+1)
	}

	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", id), why("r", ""))
	w.mail.setErr(errors.New("down"))
	_, out = w.post(t, w.owner, "accounts/"+w.free.Sqid+"/apps/shop/takedown", why("r", ""))
	id = idIn(t, out)
	w.mail.setErr(nil)
	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", id), why("r", ""))
	w.clock = w.clock.Add(time.Hour)
	w.fx.srv.operatorMailPass(ctx)
	if n := len(w.mail.sentCopy()); n != ops+1 || w.detail(t, id).Notice != opMailDropped {
		t.Errorf("after a restore: %d emails, notice %q", n, w.detail(t, id).Notice)
	}
}

// TestOperatorActionHistory: the ops account's history has it all, and the
// stopped account's has neither who, why nor the evidence.
func TestOperatorActionHistory(t *testing.T) {
	w := newActWorld(t)
	_, out := w.post(t, w.mod, "accounts/"+w.free.Sqid+"/apps/shop/takedown", why("zz-reason", "zz-evidence"))
	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", idIn(t, out)), why("zz-undone", ""))
	rows := func(account int64) (all []string) {
		t.Helper()
		q, err := w.fx.st.db.Query(`SELECT app, address, action, target, detail FROM audit WHERE account_id = ? AND (action LIKE 'operator-%' OR action LIKE 'platform-%') ORDER BY id`, account)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		for q.Next() {
			var c [5]string
			if err := q.Scan(&c[0], &c[1], &c[2], &c[3], &c[4]); err != nil {
				t.Fatal(err)
			}
			all = append(all, strings.Join(c[:], "|"))
		}
		return all
	}
	ops, own := rows(OpsAccountID), rows(w.free.ID)
	if len(ops) != 2 || !strings.Contains(ops[0], "service:") || !strings.Contains(ops[0], w.free.Sqid+"/shop") ||
		!strings.Contains(ops[0], "zz-reason") || !strings.Contains(ops[0], "zz-evidence") ||
		!strings.Contains(ops[1], modOwner) || !strings.Contains(ops[1], "zz-undone") {
		t.Errorf("the ops history = %q", ops)
	}
	want := []string{"shop|platform|platform-suspended||" + operatorCopy["history.stopped.app"], "shop|platform|platform-restored||" + operatorCopy["history.restored.app"]}
	if strings.Join(own, "\n") != strings.Join(want, "\n") {
		t.Errorf("the account's history = %q, want %q", own, want)
	}
}

// TestOperatorActionConfirms: what each platform address answers, which box
// gave it, and what runs on somebody else's machine. A customer's own
// domain is never asked.
func TestOperatorActionConfirms(t *testing.T) {
	w := newActWorld(t)
	q := w.free.Sqid + ".apps.example.test"
	for host, region := range map[string]string{"shop." + q: "", "up." + q: "", "moved." + q: "", "quiet." + q: "", "home." + q: "fleet/theirs", "www.shop.example": ""} {
		w.fx.addRoute(t, registry.Route{Host: host, Account: w.free.Sqid, App: "shop", Kind: "instance", Region: region})
	}
	w.fx.addRoute(t, registry.Route{Host: "other." + q, Account: w.free.Sqid, App: "blog", Kind: "instance"})
	off := http.Header{confirmAnswerHeader: {confirmOffAnswer}, confirmBoxHeader: {boxAnswerTag("box-1")}}
	reply := answers{
		"shop." + q: off, "home." + q: off, "up." + q: {},
		"moved." + q:       {"Location": {"https://shop." + q}},
		"www.shop.example": {}, "other." + q: {},
	}
	w.fx.srv.confirmTransport = reply
	states := func(id int64) map[string]string {
		got := map[string]string{}
		for _, h := range w.detail(t, id).Hosts {
			got[strings.TrimSuffix(h.Untrusted.Host, "."+q)] = h.State
		}
		return got
	}
	_, out := w.post(t, w.owner, "accounts/"+w.free.Sqid+"/apps/shop/takedown", why("r", ""))
	id := idIn(t, out)
	if got, want := fmt.Sprint(states(id)), fmt.Sprint(map[string]string{"shop": hostOff, "home": hostOff, "up": hostAnswering, "moved": hostAnswering, "quiet": hostUnknown}); got != want {
		t.Errorf("hosts = %s, want %s", got, want)
	}
	if e := w.detail(t, id).Elsewhere; len(e) != 1 || e[0].Kind != "fleet" || e[0].Untrusted.Name != "theirs" {
		t.Errorf("elsewhere = %+v, want the fleet", e)
	}
	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", id), why("r", ""))
	if got := states(id); got["shop"] != hostOff || got["up"] != hostOn || got["quiet"] != hostUnknown {
		t.Errorf("after the restore = %v", got)
	}
}

// TestOperatorActionConfirmsNamesOnlyOurBoxes: a fleet's owner names its
// boxes, so its answer never puts that name in ours.
func TestOperatorActionConfirmsNamesOnlyOurBoxes(t *testing.T) {
	w := newActWorld(t)
	q := w.free.Sqid + ".apps.example.test"
	reg, err := registry.Open(w.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateFleet(registry.Fleet{Name: "theirs", Account: w.free.Sqid, Bucket: "theirs"}); err != nil {
		t.Fatal(err)
	}
	reply := answers{}
	for label, st := range map[string]release.Store{"ours": w.fx.rel, "ignore-this": release.NewPrefixStore(w.fx.rel, "fleets/theirs/")} {
		box := status.CollectBox(nil, status.Probes{MachineID: label}, time.Now())
		box.Label = label
		if err := status.WriteBox(context.Background(), st, box); err != nil {
			t.Fatal(err)
		}
		w.fx.addRoute(t, registry.Route{Host: label + "." + q, Account: w.free.Sqid, App: "shop", Kind: "instance"})
		reply[label+"."+q] = http.Header{confirmAnswerHeader: {confirmOffAnswer}, confirmBoxHeader: {boxAnswerTag(label)}}
	}
	w.fx.srv.confirmTransport = reply
	_, out := w.post(t, w.owner, "accounts/"+w.free.Sqid+"/apps/shop/takedown", why("r", ""))
	got := map[string]string{}
	for _, h := range w.detail(t, idIn(t, out)).Hosts {
		got[strings.TrimSuffix(h.Untrusted.Host, "."+q)] = h.Box
	}
	if want := map[string]string{"ours": "ours", "ignore-this": ""}; !maps.Equal(got, want) {
		t.Errorf("boxes = %v, want %v", got, want)
	}
}

// TestOperatorActionConfirmsRemote: an instance on another box has no route
// here, and is asked too. One no box says it serves is not.
func TestOperatorActionConfirmsRemote(t *testing.T) {
	w := newActWorld(t)
	q := w.free.Sqid + ".apps.example.test"
	now := time.Now()
	hosts := map[string]status.HostRollout{}
	for _, h := range []struct {
		host, app string
		served    bool
	}{{"far." + q, "shop", true}, {"blog." + q, "blog", true}, {"nowhere." + q, "shop", false}} {
		if h.app == "blog" {
			if _, err := w.fx.st.CreateAppIn(w.free.ID, "blog", "o@example.com", planNow); err != nil {
				t.Fatal(err)
			}
		}
		lapseInstanceRec(t, w.fx, w.free, h.app, h.host, now.Add(-time.Hour))
		if h.served {
			hosts[h.host] = status.HostRollout{Account: w.free.Sqid, App: h.app}
		}
	}
	box := status.CollectBox(nil, status.Probes{MachineID: "far-1"}, now)
	box.Metrics = &status.BoxMetrics{Rollout: &status.RolloutReport{Hosts: hosts}}
	if err := status.WriteBox(context.Background(), w.fx.rel, box); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"accounts/" + w.free.Sqid + "/apps/shop/takedown": "far." + q,
		"accounts/" + w.free.Sqid + "/suspend":            "blog." + q + " far." + q,
	} {
		_, out := w.post(t, w.owner, path, why("r", ""))
		var got []string
		for _, h := range w.detail(t, idIn(t, out)).Hosts {
			got = append(got, h.Untrusted.Host)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s asked %v, want %s", path, got, want)
		}
	}
}

// TestOperatorActionConfirmsUnread: when a box's report or an instance's
// record can't be read, every instance there is a record of is asked, so
// none is left out without a word.
func TestOperatorActionConfirmsUnread(t *testing.T) {
	for name, key := range map[string]string{"a box report": "status/boxes/bad.json", "a record": ""} {
		t.Run(name, func(t *testing.T) {
			w := newActWorld(t)
			host := "far." + w.free.Sqid + ".apps.example.test"
			lapseInstanceRec(t, w.fx, w.free, "shop", host, time.Now().Add(-time.Hour))
			if key == "" {
				key = provision.RecordKey(w.free.Sqid, "shop", host)
			}
			if err := w.fx.rel.Delete(context.Background(), key); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if _, err := w.fx.rel.Put(context.Background(), key, []byte("{broken"), ""); err != nil {
				t.Fatal(err)
			}
			_, out := w.post(t, w.owner, "accounts/"+w.free.Sqid+"/apps/shop/takedown", why("r", ""))
			if got := w.detail(t, idIn(t, out)).Hosts; len(got) != 1 || got[0].Untrusted.Host != host {
				t.Errorf("asked %+v, want %s", got, host)
			}
		})
	}
}

// TestOperatorEmailSentStaysSent: a pass that read an email before another
// sent it does not record it as dropped after a restore.
func TestOperatorEmailSentStaysSent(t *testing.T) {
	w := newActWorld(t)
	ctx := context.Background()
	w.mail.setErr(errors.New("down"))
	_, out := w.post(t, w.owner, "accounts/"+w.free.Sqid+"/suspend", why("r", ""))
	id := idIn(t, out)
	w.mail.setErr(nil)
	w.clock = w.clock.Add(2 * time.Minute)
	seen, err := w.fx.st.actionMailWhere(ctx, `action_id = ? AND kind = ?`, id, opMailOwner)
	if err != nil || len(seen) != 1 {
		t.Fatal(seen, err)
	}
	w.fx.srv.operatorMailPass(ctx)
	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", id), why("r", ""))
	if err := w.fx.srv.sendActionMail(ctx, seen[0]); err != nil {
		t.Fatal(err)
	}
	if got := w.detail(t, id).Notice; got != opMailSent {
		t.Errorf("notice = %q, want sent", got)
	}
}

// TestOperatorRestoreLeavesOthersOff: what another action or the plan still
// turns off is expected to stay off after a restore.
func TestOperatorRestoreLeavesOthersOff(t *testing.T) {
	w := newActWorld(t)
	q := w.held.Sqid + ".apps.example.test"
	for host, app := range map[string]string{"shop." + q: "shop", "eu.shop." + q: "shop", "blog." + q: "blog", "lapsed." + q: "blog"} {
		w.fx.addRoute(t, registry.Route{Host: host, Account: w.held.Sqid, App: app, Kind: "instance"})
	}
	if _, err := w.fx.st.db.Exec(`UPDATE account_plans SET disabled = ? WHERE account_id = ?`, `["lapsed.`+q+`"]`, w.held.ID); err != nil {
		t.Fatal(err)
	}
	wants := func(id int64) string {
		var got []string
		for _, h := range w.detail(t, id).Hosts {
			got = append(got, strings.TrimSuffix(h.Untrusted.Host, "."+q)+"="+h.Want)
		}
		return strings.Join(got, " ")
	}
	_, out := w.post(t, w.owner, "accounts/"+w.held.Sqid+"/suspend", why("r", ""))
	account := idIn(t, out)
	if got, want := wants(account), "blog=off eu.shop=off lapsed=off shop=off"; got != want {
		t.Errorf("suspended: %s, want %s", got, want)
	}
	w.post(t, w.owner, "accounts/"+w.held.Sqid+"/apps/shop/takedown", why("r", ""))
	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", account), why("r", ""))
	if got, want := wants(account), "blog=on eu.shop=off lapsed=off shop=off"; got != want {
		t.Errorf("restored, with shop taken down: %s, want %s", got, want)
	}
}

// slowMail takes four minutes to send each email.
type slowMail struct {
	*fakeConsoleMail
	w      *actWorld
	leased []time.Duration
}

func (m *slowMail) Send(ctx context.Context, to, subject, body string) error {
	due, err := m.w.fx.st.actionMailWhere(ctx, `state = ? AND address = ? ORDER BY next_at DESC`, opMailQueued, to)
	if err != nil {
		return err
	}
	m.leased = append(m.leased, due[0].NextAt.Sub(m.w.clock))
	m.w.clock = m.w.clock.Add(4 * time.Minute)
	return m.fakeConsoleMail.Send(ctx, to, subject, body)
}

// TestOperatorEmailLease: an email late in a slow batch is held for as long
// as the first was, so another console does not send it too.
func TestOperatorEmailLease(t *testing.T) {
	w := newActWorld(t)
	for _, to := range []string{"second@example.com", "third@example.com"} {
		if err := w.fx.st.AddMember(OpsAccountID, to, RoleOwner, planNow); err != nil {
			t.Fatal(err)
		}
	}
	slow := &slowMail{fakeConsoleMail: w.mail, w: w}
	w.fx.srv.consoleMail = slow
	w.post(t, w.mod, "accounts/"+w.free.Sqid+"/suspend", why("r", "e"))
	if len(slow.leased) < 3 {
		t.Fatalf("sent %d", len(slow.leased))
	}
	for i, d := range slow.leased {
		if d != opMailLease {
			t.Errorf("email %d was held for %v, want %v", i, d, opMailLease)
		}
	}
}

// TestOperatorEmailsWorker: emails have a job of their own, so a slow one
// holds back no limits record, and it runs with no plans.
func TestOperatorEmailsWorker(t *testing.T) {
	w := newActWorld(t)
	w.mail.setErr(errors.New("down"))
	w.post(t, w.owner, "accounts/"+w.free.Sqid+"/suspend", why("r", ""))
	w.mail.setErr(nil)
	w.clock = w.clock.Add(2 * time.Minute)
	w.fx.srv.planLimitsPass(context.Background(), w.clock)
	if n := len(w.mail.sentCopy()); n != 0 {
		t.Errorf("the limits pass sent %d", n)
	}
	w.fx.srv.cfg.PlanCatalog = nil
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.fx.srv.StartOperatorEmails(ctx); close(done) }()
	waitFor(t, "the job's email", func() bool { return len(w.mail.sentCopy()) != 0 })
	cancel()
	<-done
	if n := len(w.mail.sentCopy()); n != 1 {
		t.Errorf("the job sent %d, want 1", n)
	}
}

// TestActionRunRecovers: a panic while an action is put in force ends that
// try, not the console.
func TestActionRunRecovers(t *testing.T) {
	w := newActWorld(t)
	w.fx.srv.inBackground(context.Background(), func(context.Context) { panic("zz") })
	w.fx.srv.actionRuns.Wait()
}

// TestBoxAnswerTag pins the tag to what internal/edge/unavailable.go signs
// with: the first 12 hex digits of the label's SHA-256.
func TestBoxAnswerTag(t *testing.T) {
	if got := boxAnswerTag("box-1"); got != "96fb257c5fbb" {
		t.Errorf("tag = %q", got)
	}
}

// TestOperatorActionsList: newest first, open ones alone when asked, and
// everything a customer or an investigator typed under untrusted.
func TestOperatorActionsList(t *testing.T) {
	const marker = "zz-marker"
	w := newActWorld(t)
	person := marker + "@example.com"
	opUser(t, w.fx.st, person, planNow)
	if _, err := w.fx.st.CreateAppIn(w.free.ID, marker, person, planNow); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, path := range []string{"accounts/" + w.free.Sqid + "/apps/" + marker + "/takedown", "people/" + person + "/suspend"} {
		status, out := w.post(t, w.owner, path, why(marker+" reason", marker+" evidence"))
		if status != http.StatusAccepted {
			t.Fatalf("%s = %d %v", path, status, out)
		}
		ids = append(ids, idIn(t, out))
	}
	w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", ids[0]), why(marker+" undone", ""))
	list := func(tok, query string) (got []int64) {
		t.Helper()
		var v operatorActionsAnswer
		opGet(t, w.fx, tok, "actions"+query, &v)
		for _, a := range v.Actions {
			got = append(got, a.ID)
		}
		return got
	}
	for _, tok := range []string{w.owner, w.mod} {
		if got := fmt.Sprint(list(tok, "")); got != fmt.Sprint([]int64{ids[1], ids[0]}) {
			t.Errorf("all = %s", got)
		}
		if got := fmt.Sprint(list(tok, "?open=1")); got != fmt.Sprint(ids[1:]) {
			t.Errorf("open = %s", got)
		}
		if got := fmt.Sprint(list(tok, fmt.Sprintf("?after=%d", ids[1]))); got != fmt.Sprint(ids[:1]) {
			t.Errorf("the next page = %s", got)
		}
	}
	for _, path := range []string{"actions", fmt.Sprintf("actions/%d", ids[0]), fmt.Sprintf("actions/%d", ids[1])} {
		_, body := getRaw(t, w.fx.ts.URL+opDoor+path, w.owner)
		var v any
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		if leaks := opLeaks(v, marker, path); len(leaks) != 0 || !strings.Contains(body, marker) {
			t.Errorf("%s: outside untrusted: %v", path, leaks)
		}
	}
}

// TestOperatorActGate: no bearer is 401, and anyone who may not act gets
// the unknown door's answer, the fleet operator who isn't an ops owner
// aside.
func TestOperatorActGate(t *testing.T) {
	w := newActWorld(t)
	stranger := cliToken(t, w.fx, "bill@keymail.dev", "code-act-stranger")
	admin := serviceToken(t, w.fx.st, OpsAccountID, "root", "", svcrole.Admin)
	for _, path := range []string{"accounts/" + w.free.Sqid + "/suspend", "accounts/" + w.free.Sqid + "/apps/shop/takedown", "people/o@example.com/suspend", "actions/1/restore", "actions/1/notice"} {
		if status, _ := w.post(t, "", path, why("r", "e")); status != http.StatusUnauthorized {
			t.Errorf("no bearer at %s = %d", path, status)
		}
		for who, tok := range map[string]string{"a stranger": stranger, "an admin credential": admin} {
			if status, out := w.post(t, tok, path, why("r", "e")); status != http.StatusNotFound || out["error"] != nil {
				t.Errorf("%s at %s = %d %v, want a bare 404", who, path, status, out)
			}
		}
	}
	if n := countWhere(t, w.fx.st, "operator_actions", "1 = 1"); n != 0 {
		t.Errorf("%d actions were recorded", n)
	}
}

// TestOperatorActDoorsAbsentOnHostClaim: a host-claim console has none of
// the doors that stop anything.
func TestOperatorActDoorsAbsentOnHostClaim(t *testing.T) {
	n := 0
	for _, d := range routeDecls {
		_, path, _ := strings.Cut(d.Pattern, " ")
		if !strings.HasPrefix(path, operatorDoorPrefix) || strings.HasPrefix(d.Pattern, "GET ") && !strings.Contains(path, "/actions") {
			continue
		}
		n++
		if d.Gate == nil || d.Gate.holds(Config{HostClaim: true}) || !d.Gate.holds(Config{}) {
			t.Errorf("%s is not off on a host-claim console", d.Pattern)
		}
	}
	if n != 7 {
		t.Errorf("%d doors, want 7", n)
	}
}

// TestSubscriptionIsOnlyReported: the answer says there is one, and nothing
// asks the payment provider anything.
func TestSubscriptionIsOnlyReported(t *testing.T) {
	w := newActWorld(t)
	status, out := w.post(t, w.owner, "accounts/"+w.free.Sqid+"/suspend", why("r", ""))
	if status != http.StatusAccepted {
		t.Fatalf("%d %v", status, out)
	}
	id := idIn(t, out)
	if w.detail(t, id).Subscription {
		t.Error("a subscription is reported where there is none")
	}
	if _, err := w.fx.st.db.Exec(`INSERT INTO billing_accounts (account_id, customer, subscription, state, live) VALUES (?, 'cus_1', 'sub_1', 'active', 1)`, w.free.ID); err != nil {
		t.Fatal(err)
	}
	if !w.detail(t, id).Subscription {
		t.Error("the subscription is not reported")
	}
}

// TestTakedownReachesALinkedApp: an app served from its home deployment goes
// off this one's edge, and comes back, like any other.
func TestTakedownReachesALinkedApp(t *testing.T) {
	ctx := context.Background()
	w := newActWorld(t)
	if _, err := w.fx.st.CreateLinkedApp(w.free.ID, "site", "link:0123456789ab", "0123456789ab", planNow); err != nil {
		t.Fatal(err)
	}
	st, out := w.post(t, w.owner, "accounts/"+w.free.Sqid+"/apps/site/takedown", why("r", ""))
	if kind, err := w.fx.srv.suspension(ctx, w.free.ID, "site"); st >= 300 || err != nil || kind != actionApp {
		t.Fatalf("takedown = %d %v; suspension %q, %v", st, out, kind, err)
	}
	st, out = w.post(t, w.owner, fmt.Sprintf("actions/%d/restore", idIn(t, out)), why("r", ""))
	if kind, err := w.fx.srv.suspension(ctx, w.free.ID, "site"); st >= 300 || err != nil || kind != "" {
		t.Errorf("restore = %d %v; suspension %q, %v", st, out, kind, err)
	}
}
