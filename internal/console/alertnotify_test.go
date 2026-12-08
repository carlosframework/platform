package console

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// notifyFixture is a console whose alert senders reach a recording TLS
// server (every Slack and webhook name resolves to it) and a recording
// mailer, on a clock the test moves.
type notifyFixture struct {
	*consoleFixture
	mail *fakeConsoleMail
	hook *hookRecorder
	// hookSrv is the hook's TLS server, for a test that builds its own
	// client to it.
	hookSrv *httptest.Server
	seal    *connectorSeal
	now     time.Time
}

// hookRecorder is the far end of every Slack and webhook send.
type hookRecorder struct {
	mu     sync.Mutex
	status int
	reqs   []hookReq
	// hold, when set, keeps each request open until the request's own
	// context ends.
	hold bool
	// holdPath holds only requests to this path.
	holdPath string
	got      chan struct{}
}

type hookReq struct {
	path string
	sig  string
	body []byte
}

func (h *hookRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.reqs = append(h.reqs, hookReq{path: r.URL.Path, sig: r.Header.Get("Carlos-Signature"), body: body})
	status, hold := h.status, h.hold || (h.holdPath != "" && r.URL.Path == h.holdPath)
	h.mu.Unlock()
	select {
	case h.got <- struct{}{}:
	default:
	}
	if hold {
		<-r.Context().Done()
		return
	}
	w.WriteHeader(status)
}

func (h *hookRecorder) setStatus(code int) {
	h.mu.Lock()
	h.status = code
	h.mu.Unlock()
}

func (h *hookRecorder) requests() []hookReq {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hookReq(nil), h.reqs...)
}

func newNotifyFixture(t *testing.T) *notifyFixture {
	t.Helper()
	return newNotifyFixtureOn(t, newConsoleFixture(t))
}

// newNotifyFixtureOn wires the recording senders onto fx.
func newNotifyFixtureOn(t *testing.T, fx *consoleFixture) *notifyFixture {
	t.Helper()
	nf := &notifyFixture{consoleFixture: fx, mail: &fakeConsoleMail{ready: true}, now: alertT0,
		hook: &hookRecorder{status: http.StatusOK, got: make(chan struct{}, 1)}}
	fx.srv.consoleMail = nf.mail
	fx.srv.sendFederated = nil // straight to the mailer
	seal, _, err := openConnectorSeal(filepath.Join(t.TempDir(), "alert-connectors.key"))
	if err != nil {
		t.Fatal(err)
	}
	nf.seal = seal
	fx.srv.alertSeal.Store(seal)
	srv := httptest.NewUnstartedServer(nf.hook)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	nf.hookSrv = srv
	fx.srv.alertHTTP = pointAlertClientAt(t, srv, allowLoopback)
	fx.srv.alertClock = func() time.Time { return nf.now }
	return nf
}

func (nf *notifyFixture) addEmail(t *testing.T, scope, addr, owner string, confirmed bool) int64 {
	t.Helper()
	id, err := nf.st.AddAlertConnector(alertConnector{Scope: scope, Kind: alertConnectorEmail, Name: addr,
		OwnerAddress: owner, Confirmed: confirmed}, nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (nf *notifyFixture) addHook(t *testing.T, kind, raw string, confirmed bool) int64 {
	t.Helper()
	sealed, err := nf.seal.Seal([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	id, err := nf.st.AddAlertConnector(alertConnector{Scope: "fleet", Kind: kind, Name: kind, TargetHint: "…XYZ",
		Confirmed: confirmed}, sealed, "")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (nf *notifyFixture) queue(t *testing.T, connector, incident int64, kind string, n alertNote) {
	t.Helper()
	b, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	if err := nf.st.CommitAlertStep(nil, nil, []alertOutboxRow{{IncidentID: incident, ConnectorID: connector,
		Kind: kind, Body: b, NextAt: nf.now}}); err != nil {
		t.Fatal(err)
	}
}

func (nf *notifyFixture) drain(t *testing.T) {
	t.Helper()
	if err := nf.srv.alertDrainOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// outboxRow is what the outbox holds for one row, read by hand.
type outboxState struct {
	kind     string
	sent     bool
	attempts int
	cat      string
}

func (nf *notifyFixture) outbox(t *testing.T, connector int64) []outboxState {
	t.Helper()
	rows, err := nf.st.db.Query(`SELECT kind, sent_at IS NOT NULL, attempts, err_category FROM alert_outbox
 WHERE connector_id = ? ORDER BY id`, connector)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []outboxState
	for rows.Next() {
		var o outboxState
		if err := rows.Scan(&o.kind, &o.sent, &o.attempts, &o.cat); err != nil {
			t.Fatal(err)
		}
		out = append(out, o)
	}
	return out
}

func (nf *notifyFixture) connector(t *testing.T, id int64) alertConnector {
	t.Helper()
	c, err := nf.st.AlertConnector(id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// fireNote is the stored form of a fire: everything but the links
// (ruling R-2), which the sender adds.
func fireNote() alertNote {
	return alertNote{
		Scope: "fleet", Rule: "disk_eta", Level: "warning", Kind: "fire", Subject: "box-1",
		What:     "Disk on box-1 is filling up.",
		HowLong:  "About 40 hours until it is full.",
		WhatToDo: "Free space on box-1 or give it a bigger disk.",
		Members:  []string{"box-1", "box-2"},
		At:       alertT0,
	}
}

var alertLinkRE = regexp.MustCompile(`https?://[^\s|>"]+/alerts/(snooze|unsubscribe|confirm)/([A-Za-z0-9_-]+)`)

// alertLinks is every token link in s, by action.
func alertLinks(s string) map[string][]string {
	out := map[string][]string{}
	for _, m := range alertLinkRE.FindAllStringSubmatch(s, -1) {
		out[m[1]] = append(out[m[1]], m[2])
	}
	return out
}

func TestRenderSlack(t *testing.T) {
	n := fireNote()
	n.Subject = "<!channel> box & co"
	n.IncidentURL = "https://console.example/fleet/alerts/history#incident-7"
	n.SnoozeURL = "https://console.example/alerts/snooze/tok-s"
	n.UnsubscribeURL = "https://console.example/alerts/unsubscribe/tok-u"
	var got struct {
		Text   string            `json:"text"`
		Blocks []json.RawMessage `json:"blocks"`
	}
	raw := renderSlack(n)
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("renderSlack is not JSON: %v\n%s", err, raw)
	}
	if got.Text == "" || len(got.Blocks) == 0 {
		t.Fatalf("renderSlack = %s, want text and blocks", raw)
	}
	// Decoded, so the escapes Slack reads are visible as written.
	var decoded strings.Builder
	for _, x := range got.Blocks {
		var v map[string]any
		if err := json.Unmarshal(x, &v); err != nil {
			t.Fatal(err)
		}
		collectText(v, &decoded)
	}
	text := got.Text + "\n" + decoded.String()
	for _, want := range []string{n.What, n.HowLong, n.WhatToDo, "box-2",
		"<" + n.IncidentURL + "|", "<" + n.SnoozeURL + "|", "<" + n.UnsubscribeURL + "|"} {
		if !strings.Contains(text, want) {
			t.Errorf("the Slack message lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "<!channel>") || !strings.Contains(text, "&lt;!channel&gt; box &amp; co") {
		t.Errorf("a subject is not escaped for Slack:\n%s", text)
	}
	if strings.Contains(string(raw), "\u2014") || strings.Contains(text, "\u2014") {
		t.Errorf("an em dash in the Slack message: %s", raw)
	}
}

// slackBlocks decodes a Slack body's blocks and the text of each section.
func slackBlocks(t *testing.T, raw []byte) (blocks []map[string]any, sections []string) {
	t.Helper()
	var got struct {
		Blocks []map[string]any `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("renderSlack is not JSON: %v\n%s", err, raw)
	}
	for _, b := range got.Blocks {
		if b["type"] == "section" {
			sections = append(sections, b["text"].(map[string]any)["text"].(string))
		}
	}
	return got.Blocks, sections
}

// TestRenderSlackSplitsLongListsWithinLimits is Astra branch R1 P1: a box
// outage's sixty copies, labelled as on a real fleet, listed under Affected
// on the fire and as "now also affected" on the update, are split over
// sections Slack accepts (at most 3,000 characters each, 50 blocks a
// message), and every copy is still named.
func TestRenderSlackSplitsLongListsWithinLimits(t *testing.T) {
	now := alertT0.Add(time.Hour)
	var keys []string
	for i := range 60 {
		app := fmt.Sprintf("payments-worker-%02d", i)
		keys = append(keys, "bab/"+app+"/"+app+".production.example.com")
	}
	in := alertIncident{ID: 7, Scope: alertScopeFleet, Rule: copyUnhealthyKind + "@r10r/b1", Level: alertRuleLevel(copyUnhealthyKind),
		Members: keys, OpenedAt: now.Add(-time.Hour)}
	for _, kind := range []string{alertKindFire, alertKindUpdate} {
		n := alertDisplayNote(alertEmitNote(alertEmit{Incident: in, Kind: kind, Joined: keys}, newAlertSignals(), now))
		n.IncidentURL = "https://console.example/fleet/alerts/history#incident-7"
		raw := renderSlack(n)
		blocks, sections := slackBlocks(t, raw)
		if len(blocks) > 50 {
			t.Errorf("%s: %d blocks, Slack takes at most 50", kind, len(blocks))
		}
		all := strings.Join(sections, " ")
		for i, sec := range sections {
			if utf8.RuneCountInString(sec) > 3000 || len(sec) > slackSectionMax {
				t.Errorf("%s: section %d is %d bytes, over the limit", kind, i, len(sec))
			}
		}
		if len(sections) < 3 {
			t.Errorf("%s: %d sections, want the list split over more than one", kind, len(sections))
		}
		for _, k := range keys {
			if label := copyMemberLabel(k); !strings.Contains(all, label) {
				t.Errorf("%s: %s is not listed", kind, label)
			}
		}
		if !strings.Contains(string(raw), n.IncidentURL) {
			t.Errorf("%s: the incident link is missing", kind)
		}
	}
}

// TestRenderSlackStopsListingAtTheBlockCap: a list too long for 50 blocks
// is cut short and the message keeps its incident link (the whole list).
func TestRenderSlackStopsListingAtTheBlockCap(t *testing.T) {
	n := fireNote()
	n.Members = nil
	for i := range 3000 {
		n.Members = append(n.Members, fmt.Sprintf("acct/app-%04d (app-%04d.production.example.com)", i, i))
	}
	n.IncidentURL = "https://console.example/fleet/alerts/history#incident-7"
	raw := renderSlack(n)
	blocks, sections := slackBlocks(t, raw)
	if len(blocks) != 50 {
		t.Errorf("%d blocks, want the cap of 50", len(blocks))
	}
	for i, sec := range sections {
		if len(sec) > slackSectionMax {
			t.Errorf("section %d is %d bytes", i, len(sec))
		}
	}
	if last := blocks[len(blocks)-1]; last["type"] != "context" || !strings.Contains(fmt.Sprint(last["elements"]), "<"+n.IncidentURL+"|") {
		t.Errorf("the incident link block is not kept: last block %v", last)
	}
}

// TestRenderSlackCappedUpdateKeepsItsLines is Astra branch R2 P2-2: an
// update whose joined list alone would fill more than the 48 sections a
// message has room for. Only the lists are cut: the rest of what is wrong,
// how long and what to do all survive, within Slack's limits, with the
// incident link last.
func TestRenderSlackCappedUpdateKeepsItsLines(t *testing.T) {
	now := alertT0.Add(time.Hour)
	var keys []string
	for i := range 3000 {
		app := fmt.Sprintf("payments-worker-%04d", i)
		keys = append(keys, "bab/"+app+"/"+app+".production.example.com")
	}
	in := alertIncident{ID: 7, Scope: alertScopeFleet, Rule: copyUnhealthyKind + "@r10r/b1", Level: alertRuleLevel(copyUnhealthyKind),
		Members: keys, OpenedAt: now.Add(-time.Hour)}
	n := alertDisplayNote(alertEmitNote(alertEmit{Incident: in, Kind: alertKindUpdate, Joined: keys}, newAlertSignals(), now))
	n.IncidentURL = "https://console.example/fleet/alerts/history?incident=7#incident-7"
	joined := slackSections([]string{alertSlackEscaper.Replace(fmt.Sprintf(alertCopy["update.what"], strings.Join(n.Joined, ", ")))}, slackSectionMax)
	if len(joined) <= slackMaxBlocks-2 {
		t.Fatalf("the joined list takes %d sections, want more than %d for this test", len(joined), slackMaxBlocks-2)
	}
	blocks, sections := slackBlocks(t, renderSlack(n))
	if len(blocks) > slackMaxBlocks {
		t.Fatalf("%d blocks, Slack takes at most %d", len(blocks), slackMaxBlocks)
	}
	for i, sec := range sections {
		if len(sec) > slackSectionMax {
			t.Errorf("section %d is %d bytes", i, len(sec))
		}
	}
	all := strings.Join(sections, "\n")
	rest := alertRuleCopy(in.Rule, "what")
	for _, want := range []string{fmt.Sprintf(rest, copyRuleBox(in.Rule)), n.HowLong, n.WhatToDo, "Now also affected: " + copyMemberLabel(keys[0])} {
		if !strings.Contains(all, alertSlackEscaper.Replace(want)) {
			t.Errorf("the capped update lost %q", want)
		}
	}
	if last := blocks[len(blocks)-1]; last["type"] != "context" || !strings.Contains(fmt.Sprint(last["elements"]), n.IncidentURL) {
		t.Errorf("the incident link block is not last: %v", last)
	}
	// Not capped, an update's what line reads as one line, as before.
	small := alertDisplayNote(alertEmitNote(alertEmit{Incident: alertIncident{ID: 7, Scope: alertScopeFleet, Rule: in.Rule,
		Level: in.Level, Members: keys[:2], OpenedAt: in.OpenedAt}, Kind: alertKindUpdate, Joined: keys[1:2]}, newAlertSignals(), now))
	if _, secs := slackBlocks(t, renderSlack(small)); !strings.Contains(strings.Join(secs, "\n"), alertSlackEscaper.Replace(small.What)) {
		t.Errorf("an uncapped update's what line is split: %v", secs)
	}
}

// TestSlackCutKeepsEscapesWhole: a line with no comma or space to break at
// is cut at a character boundary outside an escape.
func TestSlackCutKeepsEscapesWhole(t *testing.T) {
	line := strings.Repeat("é", 4) + "&amp;" + strings.Repeat("x", 20)
	for limit := 3; limit < len(line)-1; limit++ {
		piece, rest := slackCut(line, limit)
		if piece+rest != line || len(piece) > limit || piece == "" || !utf8.ValidString(piece) {
			t.Fatalf("limit %d: cut %q | %q", limit, piece, rest)
		}
		if strings.HasSuffix(piece, "&") || strings.HasSuffix(piece, "&a") || strings.HasSuffix(piece, "&am") || strings.HasSuffix(piece, "&amp") {
			t.Errorf("limit %d: cut inside an escape: %q", limit, piece)
		}
	}
}

// collectText appends every "text" string under v.
func collectText(v any, b *strings.Builder) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if s, ok := e.(string); ok && k == "text" {
				b.WriteString(s + "\n")
				continue
			}
			collectText(e, b)
		}
	case []any:
		for _, e := range x {
			collectText(e, b)
		}
	}
}

func TestRenderWebhookSignedV1(t *testing.T) {
	n := fireNote()
	n.DeliveryID = "d-1"
	var m map[string]any
	if err := json.Unmarshal(renderWebhook(n), &m); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"at", "delivery_id", "how_long", "incident_url", "kind", "level", "members", "rule",
		"scope", "snooze_url", "subject", "v", "what", "what_to_do"}
	if !slices.Equal(keys, want) {
		t.Fatalf("webhook keys = %v, want %v", keys, want)
	}
	if m["v"] != float64(1) || m["delivery_id"] != "d-1" || m["at"] != "2026-10-30T12:00:00Z" {
		t.Errorf("webhook body = %v", m)
	}
	if !reflect.DeepEqual(m["members"], []any{"box-1", "box-2"}) {
		t.Errorf("members = %v", m["members"])
	}
	// No members is an empty list, never null.
	n.Members = nil
	if !strings.Contains(string(renderWebhook(n)), `"members":[]`) {
		t.Errorf("no members renders as %s", renderWebhook(n))
	}

	// Sent through the drain: signed with the alert key over the exact body.
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	nf.queue(t, id, 0, "fire", fireNote())
	nf.drain(t)
	reqs := nf.hook.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	key, err := nf.st.AlertSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	if !verifyAlertHeader(t, alertPublicKey(key), reqs[0].sig, reqs[0].body) {
		t.Fatalf("signature %q does not verify over %s", reqs[0].sig, reqs[0].body)
	}
	if !strings.HasPrefix(reqs[0].sig, "t="+strconv.FormatInt(alertT0.Unix(), 10)+",") {
		t.Errorf("signature time %q, want the send time", reqs[0].sig)
	}
	var sent map[string]any
	if err := json.Unmarshal(reqs[0].body, &sent); err != nil || sent["v"] != float64(1) {
		t.Fatalf("sent body %s: %v", reqs[0].body, err)
	}
	var did string
	if err := nf.st.db.QueryRow(`SELECT delivery_id FROM alert_outbox WHERE connector_id = ?`, id).Scan(&did); err != nil {
		t.Fatal(err)
	}
	if sent["delivery_id"] != did {
		t.Errorf("delivery_id = %v, want the row's %s", sent["delivery_id"], did)
	}
}

func TestRenderEmailHasUnsubscribe(t *testing.T) {
	n := fireNote()
	n.IncidentURL = "https://console.example/fleet/alerts/history#incident-7"
	n.SnoozeURL = "https://console.example/alerts/snooze/tok-s"
	n.UnsubscribeURL = "https://console.example/alerts/unsubscribe/tok-u"
	subject, body := renderEmail(n)
	if subject == "" || !strings.Contains(subject, "box-1") {
		t.Errorf("subject = %q", subject)
	}
	if !strings.HasSuffix(strings.TrimRight(body, "\n"), n.UnsubscribeURL) {
		t.Errorf("the body does not end with the unsubscribe link:\n%s", body)
	}
	for _, want := range []string{n.What, n.HowLong, n.WhatToDo, n.IncidentURL, n.SnoozeURL, "box-2"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(subject+body, "\u2014") {
		t.Error("an em dash in the email")
	}
	for kind := range alertOutboxKinds {
		k := n
		k.Kind = kind
		if s, _ := renderEmail(k); strings.Contains(s, "%!") || !strings.Contains(s, "box-1") {
			t.Errorf("%s subject = %q", kind, s)
		}
	}
	for key, s := range alertCopy {
		if strings.Contains(s, "\u2014") {
			t.Errorf("alertCopy[%q] has an em dash", key)
		}
	}

	// Sent through the drain: the link is minted for this connector.
	nf := newNotifyFixture(t)
	id := nf.addEmail(t, "fleet", "ops@example.com", "", true)
	nf.queue(t, id, 0, "fire", fireNote())
	nf.drain(t)
	sent := nf.mail.sentCopy()
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "ops@example.com|") {
		t.Fatalf("sent = %q", sent)
	}
	links := alertLinks(sent[0])
	if len(links["unsubscribe"]) != 1 {
		t.Fatalf("unsubscribe links in %q: %v", sent[0], links)
	}
	if !strings.HasSuffix(strings.TrimRight(sent[0], "\n"), links["unsubscribe"][0]) {
		t.Errorf("the sent body does not end with its unsubscribe link:\n%s", sent[0])
	}
	tok, err := nf.st.UseAlertToken(links["unsubscribe"][0], alertTokenUnsubscribe, nf.now)
	if err != nil || tok.ConnectorID != id || tok.Scope != "fleet" || !tok.ExpiresAt.IsZero() {
		t.Errorf("unsubscribe token = %+v, %v; want bound to connector %d, no expiry", tok, err, id)
	}
}

func TestDrainRetriesThenSucceeds(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	nf.queue(t, id, 0, "fire", fireNote())
	nf.hook.setStatus(http.StatusInternalServerError)
	nf.drain(t)
	if got := nf.outbox(t, id); len(got) != 1 || got[0].sent || got[0].attempts != 1 || got[0].cat != "status 500" {
		t.Fatalf("after a 500: %+v", got)
	}
	if c := nf.connector(t, id); !c.FailingSince.Equal(alertT0) {
		t.Errorf("failing since %v, want %v", c.FailingSince, alertT0)
	}
	nf.drain(t) // not due yet
	if n := len(nf.hook.requests()); n != 1 {
		t.Fatalf("%d sends before the retry was due, want 1", n)
	}
	nf.hook.setStatus(http.StatusOK)
	nf.now = alertT0.Add(time.Minute)
	nf.drain(t)
	if got := nf.outbox(t, id); !got[0].sent {
		t.Fatalf("after the retry: %+v", got)
	}
	if n := len(nf.hook.requests()); n != 2 {
		t.Errorf("%d sends, want 2", n)
	}
	if c := nf.connector(t, id); !c.FailingSince.IsZero() {
		t.Errorf("failing since %v after a success, want cleared", c.FailingSince)
	}
}

func TestDrainSuspendsAfter24hTellsOnce(t *testing.T) {
	t.Run("other connectors", func(t *testing.T) {
		nf := newNotifyFixture(t)
		hook := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
		mail := nf.addEmail(t, "fleet", "ops@example.com", "", true)
		unconfirmed := nf.addEmail(t, "fleet", "new@example.com", "", false)
		nf.hook.setStatus(http.StatusServiceUnavailable)
		nf.queue(t, hook, 0, "fire", fireNote())
		nf.drain(t)
		nf.now = alertT0.Add(25 * time.Hour)
		nf.drain(t)
		if c := nf.connector(t, hook); !c.Suspended {
			t.Fatal("not suspended after failing 25 hours")
		}
		got := nf.outbox(t, mail)
		if len(got) != 1 || got[0].kind != "suspended" {
			t.Fatalf("the other connector's outbox = %+v, want one suspended notice", got)
		}
		if got := nf.outbox(t, unconfirmed); len(got) != 0 {
			t.Errorf("an unconfirmed connector was queued a notice: %+v", got)
		}
		nf.drain(t)
		sent := nf.mail.sentCopy()
		if len(sent) != 1 || !strings.HasPrefix(sent[0], "ops@example.com|") || !strings.Contains(sent[0], "webhook") {
			t.Fatalf("sent = %q, want one notice naming the connector", sent)
		}
		// Suspended: nothing more is sent to it, and nobody is told again.
		hits := len(nf.hook.requests())
		nf.queue(t, hook, 0, "fire", fireNote())
		nf.now = nf.now.Add(48 * time.Hour)
		nf.drain(t)
		nf.drain(t)
		if n := len(nf.hook.requests()); n != hits {
			t.Errorf("%d sends to a suspended connector", n-hits)
		}
		if got := nf.outbox(t, mail); len(got) != 1 {
			t.Errorf("the owners were told %d times", len(got))
		}
	})
	t.Run("owner email", func(t *testing.T) {
		nf := newNotifyFixture(t)
		if err := nf.st.SetOperator("ops-a@example.com", true); err != nil {
			t.Fatal(err)
		}
		hook := nf.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/x", true)
		nf.hook.setStatus(http.StatusNotFound)
		nf.queue(t, hook, 0, "fire", fireNote())
		nf.drain(t)
		nf.now = alertT0.Add(25 * time.Hour)
		nf.drain(t)
		sent := nf.mail.sentCopy()
		if len(sent) != 1 || !strings.HasPrefix(sent[0], "ops-a@example.com|") {
			t.Fatalf("sent = %q, want the operator told by email", sent)
		}
		nf.now = nf.now.Add(48 * time.Hour)
		nf.drain(t)
		if n := len(nf.mail.sentCopy()); n != 1 {
			t.Errorf("told %d times", n)
		}
	})
}

func TestDrainSkipsNeedsReentry(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	if _, err := nf.st.MarkConnectorNeedsReentry(id); err != nil {
		t.Fatal(err)
	}
	nf.queue(t, id, 0, "fire", fireNote())
	nf.drain(t)
	if n := len(nf.hook.requests()); n != 0 {
		t.Fatalf("%d sends to a connector needing re-entry", n)
	}
	if got := nf.outbox(t, id); len(got) != 1 || got[0].sent {
		t.Errorf("outbox = %+v, want the row kept unsent", got)
	}
	if c := nf.connector(t, id); !c.FailingSince.IsZero() {
		t.Error("a skipped row counted against the connector's health")
	}
	// No seal at all (the engine has not read its key): the same.
	nf2 := newNotifyFixture(t)
	id2 := nf2.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	nf2.srv.alertSeal.Store(nil)
	nf2.queue(t, id2, 0, "fire", fireNote())
	nf2.drain(t)
	if n := len(nf2.hook.requests()); n != 0 {
		t.Fatalf("%d sends with no seal", n)
	}
}

// Ruling R-38: a target the key in use cannot open is held and marked as
// needing re-entry, so seal_key fires and the page says so; it is not left
// held in silence.
func TestDrainSealHoldMarksReentry(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/x", true)
	other, _, err := openConnectorSeal(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatal(err)
	}
	nf.srv.alertSeal.Store(other)
	nf.queue(t, id, 0, "fire", fireNote())
	nf.drain(t)
	if n := len(nf.hook.requests()); n != 0 {
		t.Fatalf("%d sends with a key that cannot open the target", n)
	}
	if !nf.connector(t, id).NeedsReentry {
		t.Fatal("the seal hold did not mark the connector as needing re-entry")
	}
	if got := nf.outbox(t, id); len(got) != 1 || got[0].sent || got[0].attempts != 0 {
		t.Fatalf("outbox = %+v, want the row kept unsent, no attempt counted", got)
	}
}

// alertDiskETAIncident stores an open disk_eta incident and returns its id.
func (nf *notifyFixture) alertDiskETAIncident(t *testing.T) int64 {
	t.Helper()
	in := alertIncident{Scope: alertScopeFleet, Rule: "disk_eta", Level: "warning", OpenedAt: nf.now, NotifyAt: nf.now,
		Members: []string{"box-1"}, Notified: true}
	if err := nf.st.CommitAlertStep([]alertIncident{in}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := nf.st.db.QueryRow(`SELECT MAX(id) FROM alert_incidents`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Ruling R-42: switching a rule Off cancels its incidents' queued rows in
// the save's transaction. A fire waiting on a retry is never sent; a row
// that is no incident's is kept.
func TestRuleOffCancelsQueuedIncidentRows(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	inc := nf.alertDiskETAIncident(t)
	nf.queue(t, id, inc, alertKindFire, fireNote())
	nf.hook.setStatus(http.StatusInternalServerError)
	nf.drain(t)
	if got := nf.outbox(t, id); len(got) != 1 || got[0].sent || got[0].attempts != 1 {
		t.Fatalf("outbox = %+v, want the fire waiting on its retry", got)
	}
	for _, kind := range []string{alertKindUpdate, alertKindReminder, alertKindClear} {
		nf.queue(t, id, inc, kind, fireNote())
	}
	nf.queue(t, id, 0, "suspended", fireNote())
	if err := nf.st.SetAlertRule(alertScopeFleet, "disk_eta", alertRuleSetting{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if got := nf.outbox(t, id); len(got) != 1 || got[0].kind != "suspended" {
		t.Fatalf("outbox after the rule went off = %+v, want only the suspended notice", got)
	}
	nf.hook.setStatus(http.StatusOK)
	nf.now = nf.now.Add(time.Hour)
	nf.drain(t)
	reqs := nf.hook.requests()
	if len(reqs) != 2 || !strings.Contains(string(reqs[1].body), `"suspended"`) {
		t.Fatalf("%d sends, want the failed fire then the notice alone", len(reqs))
	}
}

// Ruling R-42: the drain checks the rule again before sending an
// incident's row, and drops one whose rule is off: a step that read the
// rule on just before the save cannot slip a message through.
func TestDrainDropsRowOfRuleTurnedOff(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	inc := nf.alertDiskETAIncident(t)
	if err := nf.st.SetAlertRule(alertScopeFleet, "disk_eta", alertRuleSetting{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	nf.queue(t, id, inc, alertKindFire, fireNote())
	nf.drain(t)
	if n := len(nf.hook.requests()); n != 0 {
		t.Fatalf("%d sends for a rule that is off", n)
	}
	if got := nf.outbox(t, id); len(got) != 0 {
		t.Fatalf("outbox = %+v, want the row dropped", got)
	}
	// Back on, its rows go again.
	if err := nf.st.SetAlertRule(alertScopeFleet, "disk_eta", alertRuleSetting{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	nf.queue(t, id, inc, alertKindFire, fireNote())
	nf.drain(t)
	if n := len(nf.hook.requests()); n != 1 {
		t.Fatalf("%d sends once the rule is on again, want 1", n)
	}
}

func TestDrainSkipsRevokedOperatorQueued(t *testing.T) {
	nf := newNotifyFixture(t)
	const op = "ops-a@example.com"
	if err := nf.st.SetOperator(op, true); err != nil {
		t.Fatal(err)
	}
	id := nf.addEmail(t, "fleet", op, op, true)
	nf.queue(t, id, 0, "fire", fireNote())
	if err := nf.st.SetOperator(op, false); err != nil {
		t.Fatal(err)
	}
	nf.drain(t)
	if sent := nf.mail.sentCopy(); len(sent) != 0 {
		t.Fatalf("a revoked operator was sent %q", sent)
	}
	if n := alertCount(t, nf.st, "alert_outbox"); n != 0 {
		t.Errorf("%d outbox rows left", n)
	}
	if _, err := nf.st.AlertConnector(id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the revoked operator's connector: %v, want deleted", err)
	}
}

func TestDrainUnconfirmedEmailGetsNothing(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addEmail(t, "fleet", "new@example.com", "", false)
	for _, kind := range []string{"fire", "clear", "update", "reminder", "suspended"} {
		n := fireNote()
		n.Kind = kind
		nf.queue(t, id, 0, kind, n)
	}
	for i := 0; i < 3; i++ {
		nf.drain(t)
		nf.now = nf.now.Add(13 * time.Hour)
	}
	if sent := nf.mail.sentCopy(); len(sent) != 0 {
		t.Fatalf("an unconfirmed address was sent %q", sent)
	}
	for _, o := range nf.outbox(t, id) {
		if o.sent {
			t.Errorf("row %+v marked sent", o)
		}
	}
	if c := nf.connector(t, id); !c.FailingSince.IsZero() {
		t.Error("withholding counted against the connector's health")
	}
	// Its confirmation is the one thing that goes.
	nf.queue(t, id, 0, "verify", alertNote{Scope: "fleet", Kind: "verify", Subject: "new@example.com",
		What: "Confirm", HowLong: "7 days", WhatToDo: "Open the link"})
	nf.drain(t)
	sent := nf.mail.sentCopy()
	if len(sent) != 1 {
		t.Fatalf("sent = %q, want the confirmation only", sent)
	}
	links := alertLinks(sent[0])
	if len(links["confirm"]) != 1 || len(links["unsubscribe"]) != 0 || len(links["snooze"]) != 0 {
		t.Errorf("the confirmation carries %v, want one confirm link only", links)
	}
	tok, err := nf.st.UseAlertToken(links["confirm"][0], alertTokenConfirm, nf.now)
	if err != nil || tok.ConnectorID != id || !tok.ExpiresAt.Equal(nf.now.Add(7*24*time.Hour)) {
		t.Errorf("confirm token = %+v, %v; want connector %d, 7 days", tok, err, id)
	}
}

func TestDrainUnconfirmedSlackSubscribedGetsNothing(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/x", false)
	if err := nf.st.SetAlertRule("fleet", "disk_eta", alertRuleSetting{Enabled: true, ConnectorIDs: []int64{id}}); err != nil {
		t.Fatal(err)
	}
	nf.queue(t, id, 0, "fire", fireNote())
	// A queued retry: already tried once, due now.
	b, _ := json.Marshal(fireNote())
	if err := nf.st.CommitAlertStep(nil, nil, []alertOutboxRow{{ConnectorID: id, Kind: "reminder", Body: b,
		Attempts: 1, NextAt: nf.now}}); err != nil {
		t.Fatal(err)
	}
	nf.drain(t)
	if n := len(nf.hook.requests()); n != 0 {
		t.Fatalf("%d sends to an unconfirmed Slack", n)
	}
	nf.queue(t, id, 0, "verify", alertNote{Scope: "fleet", Kind: "verify", Subject: "slack",
		What: "A test", HowLong: "7 days", WhatToDo: "Open the link"})
	nf.drain(t)
	reqs := nf.hook.requests()
	if len(reqs) != 1 || reqs[0].path != "/services/T/B/x" {
		t.Fatalf("requests = %+v, want the verify only", reqs)
	}
	links := alertLinks(string(reqs[0].body))
	if len(links["confirm"]) != 1 {
		t.Fatalf("the Slack test carries %v, want a confirm link", links)
	}
	if _, err := nf.st.UseAlertToken(links["confirm"][0], alertTokenConfirm, nf.now); err != nil {
		t.Fatal(err)
	}
	if err := nf.st.ConfirmAlertConnector(id); err != nil {
		t.Fatal(err)
	}
	nf.now = nf.now.Add(13 * time.Hour)
	nf.drain(t)
	if n := len(nf.hook.requests()); n != 3 {
		t.Errorf("%d sends after confirming, want the verify and both held rows", n)
	}
	for _, o := range nf.outbox(t, id) {
		if !o.sent {
			t.Errorf("row %+v unsent after confirming", o)
		}
	}
}

func TestRenderWebhookCarriesContent(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	inc := alertTestIncident("disk_eta", "box-1", "box-2")
	if err := nf.st.CommitAlertStep([]alertIncident{inc}, nil, nil); err != nil {
		t.Fatal(err)
	}
	n := fireNote()
	nf.queue(t, id, 1, "fire", n)
	nf.drain(t)
	reqs := nf.hook.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	key, _ := nf.st.AlertSigningKey()
	if !verifyAlertHeader(t, alertPublicKey(key), reqs[0].sig, reqs[0].body) {
		t.Fatal("the delivery is not signed")
	}
	var got map[string]any
	if err := json.Unmarshal(reqs[0].body, &got); err != nil {
		t.Fatal(err)
	}
	if got["what"] != n.What || got["how_long"] != n.HowLong || got["what_to_do"] != n.WhatToDo {
		t.Errorf("content = %v", got)
	}
	origin := nf.srv.cfg.Origin
	if got["incident_url"] != origin+"/fleet/alerts/history?incident=1#incident-1" {
		t.Errorf("incident_url = %v", got["incident_url"])
	}
	snooze, _ := got["snooze_url"].(string)
	prefix := origin + "/alerts/snooze/"
	if !strings.HasPrefix(snooze, prefix) {
		t.Fatalf("snooze_url = %q", snooze)
	}
	raw, err := url.PathUnescape(strings.TrimPrefix(snooze, prefix))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := nf.st.UseAlertToken(raw, alertTokenSnooze, nf.now)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Scope != "fleet" || tok.Rule != "disk_eta" || tok.Subject != "box-1" || !tok.ExpiresAt.Equal(nf.now.Add(30*24*time.Hour)) {
		t.Errorf("snooze token = %+v, want bound to (fleet, disk_eta, box-1) for 30 days", tok)
	}
	// A webhook has no unsubscribe link, so none is minted for it.
	var unsub int
	if err := nf.st.db.QueryRow(`SELECT COUNT(*) FROM alert_tokens WHERE action = 'unsubscribe'`).Scan(&unsub); err != nil {
		t.Fatal(err)
	}
	if unsub != 0 {
		t.Errorf("%d unsubscribe tokens minted for a webhook", unsub)
	}
}

func TestTestSendRefusedForUnconfirmedEmail(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addEmail(t, "fleet", "new@example.com", "", false)
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", id); !errors.Is(err, errAlertTestUnconfirmed) {
		t.Fatalf("sendTestAlert = %v, want errAlertTestUnconfirmed", err)
	}
	if sent := nf.mail.sentCopy(); len(sent) != 0 {
		t.Errorf("sent %q", sent)
	}
	// Another scope's connector is not there at all.
	if err := nf.srv.sendTestAlert(context.Background(), "account:other", id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("another scope's test = %v, want sql.ErrNoRows", err)
	}
	// Confirmed, it goes, ending with its unsubscribe link.
	ok := nf.addEmail(t, "fleet", "ops@example.com", "", true)
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", ok); err != nil {
		t.Fatal(err)
	}
	sent := nf.mail.sentCopy()
	if len(sent) != 1 || len(alertLinks(sent[0])["unsubscribe"]) != 1 {
		t.Errorf("sent = %q", sent)
	}
}

func TestTestSendRateLimited(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	for i := 0; i < 10; i++ {
		nf.now = alertT0.Add(time.Duration(i) * time.Minute)
		if err := nf.srv.sendTestAlert(context.Background(), "fleet", id); err != nil {
			t.Fatalf("test %d: %v", i+1, err)
		}
	}
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", id); !errors.Is(err, errAlertTestLimit) {
		t.Fatalf("the 11th test = %v, want errAlertTestLimit", err)
	}
	if n := len(nf.hook.requests()); n != 10 {
		t.Errorf("%d sends, want 10", n)
	}
	// Another connector has its own budget.
	other := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/other", true)
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", other); err != nil {
		t.Errorf("another connector: %v", err)
	}
	nf.now = alertT0.Add(time.Hour + time.Second)
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", id); err != nil {
		t.Errorf("an hour after the first: %v", err)
	}
}

// R2 #17 and ruling R-11: a Slack test carries a one-use confirm link, a
// webhook test confirms on 2xx, and a test that gets through lifts a
// suspension.
func TestTestSendConfirmsAndResumes(t *testing.T) {
	nf := newNotifyFixture(t)
	slack := nf.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/x", false)
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", slack); err != nil {
		t.Fatal(err)
	}
	reqs := nf.hook.requests()
	links := alertLinks(string(reqs[len(reqs)-1].body))
	if len(links["confirm"]) != 1 {
		t.Fatalf("the Slack test carries %v", links)
	}
	if c := nf.connector(t, slack); c.Confirmed {
		t.Error("a Slack test confirmed without the link")
	}
	tok, err := nf.st.UseAlertToken(links["confirm"][0], alertTokenConfirm, nf.now)
	if err != nil || tok.ConnectorID != slack {
		t.Errorf("confirm token = %+v, %v", tok, err)
	}

	hook := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", false)
	nf.hook.setStatus(http.StatusInternalServerError)
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", hook); err == nil || strings.Contains(err.Error(), "example.com") {
		t.Fatalf("a failed test = %v, want a URL-free error", err)
	}
	if c := nf.connector(t, hook); c.Confirmed {
		t.Fatal("a 500 confirmed the webhook")
	}
	nf.hook.setStatus(http.StatusNoContent)
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", hook); err != nil {
		t.Fatal(err)
	}
	if c := nf.connector(t, hook); !c.Confirmed {
		t.Error("a 2xx test did not confirm the webhook")
	}

	// Suspend it, then a test that gets through lifts it.
	if _, err := nf.st.SetConnectorHealth(hook, false, alertT0); err != nil {
		t.Fatal(err)
	}
	if now, err := nf.st.SetConnectorHealth(hook, false, alertT0.Add(25*time.Hour)); err != nil || !now {
		t.Fatalf("suspend: %v, %v", now, err)
	}
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", hook); err != nil {
		t.Fatal(err)
	}
	if c := nf.connector(t, hook); c.Suspended || !c.FailingSince.IsZero() {
		t.Errorf("after a good test: suspended %v, failing since %v", c.Suspended, c.FailingSince)
	}
}

func TestResumeAlertConnector(t *testing.T) {
	st := openTestStore(t)
	id := alertTestConnector(t, st, alertConnectorWebhook)
	if _, err := st.SetConnectorHealth(id, false, alertT0); err != nil {
		t.Fatal(err)
	}
	if now, err := st.SetConnectorHealth(id, false, alertT0.Add(alertSuspendAfter)); err != nil || !now {
		t.Fatalf("suspend: %v, %v", now, err)
	}
	if err := st.ResumeAlertConnector(id); err != nil {
		t.Fatal(err)
	}
	c, err := st.AlertConnector(id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Suspended || !c.FailingSince.IsZero() {
		t.Errorf("resumed: suspended %v, failing since %v", c.Suspended, c.FailingSince)
	}
	// It can be suspended again, and is told about again.
	if _, err := st.SetConnectorHealth(id, false, alertT0.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if now, err := st.SetConnectorHealth(id, false, alertT0.Add(72*time.Hour)); err != nil || !now {
		t.Errorf("second suspension: %v, %v", now, err)
	}
	if _, err := st.AlertConnector(id + 100); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("a missing connector: %v, want sql.ErrNoRows", err)
	}
}

func TestDrainErrorStoredHasNoSecret(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	nf := newNotifyFixture(t)
	slack := nf.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/sekrit-XYZ", true)
	hook := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/sekrit-XYZ?k=sekrit-XYZ", true)
	nf.hook.setStatus(http.StatusForbidden)
	nf.queue(t, slack, 0, "fire", fireNote())
	nf.queue(t, hook, 0, "fire", fireNote())
	nf.drain(t)
	// A refused dial too: the production guard, which refuses the loopback
	// address every name resolves to here.
	nf.srv.alertHTTP = pointAlertClientAt(t, nf.hookSrv, refusedAddr)
	nf.now = nf.now.Add(time.Hour)
	nf.drain(t)
	rows, err := nf.st.db.Query(`SELECT err_category FROM alert_outbox`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cats []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cats = append(cats, c)
	}
	if len(cats) != 2 || cats[0] == "" {
		t.Fatalf("categories = %q", cats)
	}
	for _, c := range cats {
		if strings.Contains(c, "sekrit-XYZ") || strings.Contains(c, "example.com") {
			t.Errorf("err_category %q carries the URL", c)
		}
	}
	if strings.Contains(logs.String(), "sekrit-XYZ") {
		t.Errorf("the log carries the secret:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "status 403") {
		t.Errorf("the failure was not logged at all:\n%s", logs.String())
	}
}

// Console shutdown is not a connector failure: a send cut short by the
// drain's own context leaves the row due and the connector's health alone.
func TestDrainCancelledLeavesRowDue(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	nf.queue(t, id, 0, "fire", fireNote())
	nf.hook.mu.Lock()
	nf.hook.hold = true
	nf.hook.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-nf.hook.got
		cancel()
	}()
	if err := nf.srv.alertDrainOutbox(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("drain = %v, want context.Canceled", err)
	}
	if got := nf.outbox(t, id); len(got) != 1 || got[0].sent || got[0].attempts != 0 || got[0].cat != "" {
		t.Errorf("outbox = %+v, want the row untouched", got)
	}
	if c := nf.connector(t, id); !c.FailingSince.IsZero() {
		t.Error("shutdown counted against the connector's health")
	}
}

// The drain reads at most 50 rows a pass.
func TestDrainBatchOf50(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	for i := 0; i < 51; i++ {
		nf.queue(t, id, 0, "fire", fireNote())
	}
	nf.drain(t)
	if n := len(nf.hook.requests()); n != 50 {
		t.Errorf("%d sends in one pass, want 50", n)
	}
}

// Fix round 1, item 1: a connector that times out costs one timeout a pass.
// Its other rows are deferred to the failed row's retry unsent, with no
// attempt counted, and another connector's row in the same batch still goes.
func TestDrainDeadConnectorOneTimeoutAPass(t *testing.T) {
	nf := newNotifyFixture(t)
	c := pointAlertClientAt(t, nf.hookSrv, allowLoopback)
	c.Timeout = 300 * time.Millisecond
	nf.srv.alertHTTP = c
	nf.hook.mu.Lock()
	nf.hook.holdPath = "/dead"
	nf.hook.mu.Unlock()
	dead := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/dead", true)
	live := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/live", true)
	for i := 0; i < 10; i++ {
		nf.queue(t, dead, 0, "fire", fireNote())
	}
	nf.queue(t, live, 0, "fire", fireNote())
	deadHits := func() (n int) {
		for _, r := range nf.hook.requests() {
			if r.path == "/dead" {
				n++
			}
		}
		return n
	}
	nf.drain(t)
	if n := deadHits(); n != 1 {
		t.Fatalf("%d sends to the dead connector in one pass, want 1", n)
	}
	if got := nf.outbox(t, live); len(got) != 1 || !got[0].sent {
		t.Errorf("the live connector's row: %+v, want sent", got)
	}
	tried := 0
	for _, o := range nf.outbox(t, dead) {
		if o.sent || o.attempts > 1 {
			t.Errorf("dead row %+v", o)
		}
		tried += o.attempts
	}
	if tried != 1 {
		t.Errorf("%d attempts counted, want 1", tried)
	}
	var due int
	if err := nf.st.db.QueryRow(`SELECT COUNT(*) FROM alert_outbox WHERE connector_id = ? AND next_at != ?`,
		dead, alertT0.Add(time.Minute).Unix()).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if due != 0 {
		t.Errorf("%d dead rows not deferred to the failed row's retry", due)
	}
	nf.drain(t) // nothing due
	nf.now = alertT0.Add(time.Minute)
	nf.drain(t)
	if n := deadHits(); n != 2 {
		t.Errorf("%d sends to the dead connector after two passes with rows due, want 2", n)
	}
}

// Fix round 1, item 1: a pass past its budget stops and leaves rows due.
func TestDrainPassDeadline(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	nf.queue(t, id, 0, "fire", fireNote())
	nf.srv.alertPassBudget = time.Nanosecond
	nf.drain(t)
	if got := nf.outbox(t, id); len(got) != 1 || got[0].sent || got[0].attempts != 0 {
		t.Errorf("outbox = %+v, want the row left due", got)
	}
	nf.srv.alertPassBudget = 0
	nf.drain(t)
	if got := nf.outbox(t, id); !got[0].sent {
		t.Errorf("outbox = %+v, want sent by the next pass", got)
	}
}

// Ruling R-14: held rows are not attempts and never stand in front of a row
// that can go. A hold is looked at again after 5 minutes.
func TestDrainHeldRowsDoNotBlock(t *testing.T) {
	nf := newNotifyFixture(t)
	held := nf.addEmail(t, "fleet", "new@example.com", "", false)
	ok := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	for i := 0; i < 60; i++ {
		nf.queue(t, held, 0, "fire", fireNote())
	}
	nf.queue(t, ok, 0, "fire", fireNote())
	nf.drain(t)
	if got := nf.outbox(t, ok); !got[0].sent {
		t.Fatalf("the sendable row behind 60 held rows: %+v", got)
	}
	for _, o := range nf.outbox(t, held) {
		if o.sent || o.attempts != 0 || o.cat != "unconfirmed" {
			t.Fatalf("held row %+v, want unsent with no attempt", o)
		}
	}
	if c := nf.connector(t, held); !c.FailingSince.IsZero() {
		t.Error("a hold counted against the connector's health")
	}
	if err := nf.st.ConfirmAlertConnector(held); err != nil {
		t.Fatal(err)
	}
	nf.now = alertT0.Add(4 * time.Minute)
	nf.drain(t)
	if n := len(nf.mail.sentCopy()); n != 0 {
		t.Fatalf("%d sent before the recheck", n)
	}
	nf.now = alertT0.Add(alertHoldRecheck)
	nf.drain(t)
	nf.drain(t) // 50 sends a pass
	if n := len(nf.mail.sentCopy()); n != 60 {
		t.Errorf("%d of the 60 held rows sent at the recheck after confirming", n)
	}
}

// A row whose note names another scope never reaches this connector.
func TestDrainDropsOtherScopeRow(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	n := fireNote()
	n.Scope = "account:other"
	nf.queue(t, id, 0, "fire", n)
	nf.drain(t)
	if r := nf.hook.requests(); len(r) != 0 {
		t.Fatalf("%d sends of another scope's alert", len(r))
	}
	if got := nf.outbox(t, id); len(got) != 0 {
		t.Errorf("outbox = %+v, want the row dropped", got)
	}
	if !strings.Contains(logs.String(), "account:other") {
		t.Errorf("the drop was not logged:\n%s", logs.String())
	}
}

// A connector that never worked is not suspended for failing its
// confirmation: health is only a confirmed connector's.
func TestDrainUnconfirmedFailingNotSuspended(t *testing.T) {
	nf := newNotifyFixture(t)
	id := nf.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/x", false)
	nf.hook.setStatus(http.StatusNotFound)
	nf.queue(t, id, 0, "verify", alertNote{Scope: "fleet", Kind: "verify", Subject: "slack",
		What: "A test", HowLong: "7 days", WhatToDo: "Open the link"})
	nf.drain(t)
	nf.now = alertT0.Add(25 * time.Hour)
	nf.drain(t)
	if n := len(nf.hook.requests()); n != 2 {
		t.Fatalf("%d sends, want 2", n)
	}
	if c := nf.connector(t, id); c.Suspended || !c.FailingSince.IsZero() {
		t.Errorf("unconfirmed connector: suspended %v, failing since %v", c.Suspended, c.FailingSince)
	}
	if n := alertCount(t, nf.st, "alert_outbox"); n != 1 {
		t.Errorf("%d outbox rows, want only the verify (no suspension notice)", n)
	}
}

// A test asked for from another scope fails before the operator check, so
// it can delete nothing.
func TestTestSendScopeBeforeOperatorCheck(t *testing.T) {
	nf := newNotifyFixture(t)
	const op = "ops-a@example.com"
	if err := nf.st.SetOperator(op, true); err != nil {
		t.Fatal(err)
	}
	id := nf.addEmail(t, "fleet", op, op, true)
	if err := nf.st.SetOperator(op, false); err != nil {
		t.Fatal(err)
	}
	if err := nf.srv.sendTestAlert(context.Background(), "account:other", id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another scope's test = %v, want sql.ErrNoRows", err)
	}
	if _, err := nf.st.AlertConnector(id); err != nil {
		t.Fatalf("another scope's test touched the connector: %v", err)
	}
	if err := nf.srv.sendTestAlert(context.Background(), "fleet", id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("own scope's test = %v, want sql.ErrNoRows", err)
	}
	if _, err := nf.st.AlertConnector(id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the revoked operator's connector: %v, want deleted", err)
	}
	if sent := nf.mail.sentCopy(); len(sent) != 0 {
		t.Errorf("sent %q", sent)
	}
}
