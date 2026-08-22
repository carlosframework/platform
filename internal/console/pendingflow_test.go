package console

// Per-channel rules at the console's gates, and the pending-change flow they
// open onto — release pipelines v2 §4/§5. The properties, in the order they
// would hurt if lost:
//
//  1. A channel's declared rules decide what a promotion into it costs: a
//     passkey rule refuses the bearer-token door outright, an approvals rule
//     turns it into a PROPOSAL that has moved nothing.
//  2. Quorum, once met by real passkey-backed confirmations, is the ONE place
//     the gated write happens — and it happens exactly once.
//  3. An app with NO pipeline is untouched, byte for byte, including the
//     legacy stable refusal every CLI in the field already parses.
//  4. A policy proposal pins the pipeline it was proposed against; a pipeline
//     that moved underneath it invalidates it rather than silently landing a
//     stale channel list.
//  5. -hotfix bypasses ORDER only. It never buys past a rule.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// setPipeline installs an app's pipeline through the real signed primitive —
// fixture state, arranged the way the console will read it, not a promotion
// or a policy edit under test.
func setPipeline(t *testing.T, fx *consoleFixture, app string, channels ...release.PipelineChannel) *release.Pipeline {
	t.Helper()
	p, err := release.SetPipeline(context.Background(), fx.rel, fx.priv,
		release.OpsAccount, app, channels, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// pipelinedApp is the world every test below needs: a claimed app, one
// shipped release, that release sitting on the pipeline's entry channel, and
// the pipeline itself.
func pipelinedApp(t *testing.T, fx *consoleFixture, app, version string, channels ...release.PipelineChannel) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, app, version)
	seedChannel(t, fx, app, "edge", version)
	setPipeline(t, fx, app, channels...)
}

// num reads a JSON number off a decoded body — every count on this wire
// (needed, confirmed) arrives as a float64.
func num(t *testing.T, m map[string]any, k string) int {
	t.Helper()
	v, _ := m[k].(float64)
	return int(v)
}

// channelAbsent asserts a channel pointer does not exist — the assertion that
// makes a refusal true rather than merely spoken.
func channelAbsent(t *testing.T, fx *consoleFixture, app, channel string) {
	t.Helper()
	if _, err := release.Channel(context.Background(), fx.rel, fx.pub, release.OpsAccount, app, channel); err == nil {
		t.Fatalf("channel %s exists after a refused promotion, want it absent", channel)
	}
}

// TestPipelinePromoteRulesLadder: the target channel's OWN rules decide what
// the CLI door does — refuse, propose, or promote — and neither refusal nor
// proposal moves anything.
func TestPipelinePromoteRulesLadder(t *testing.T) {
	fx := newConsoleFixture(t)
	// A second member, so promote_approvals: 2 is a quorum this account could
	// actually reach.
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	pipelinedApp(t, fx, "widget", "abc1234",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Rules: release.ChannelRules{Passkey: true}})
	token := cliToken(t, fx, "paul@keymail.dev", "code-rules-ladder")
	promoteURL := fx.ts.URL + "/api/cli/apps/bab/widget/promote"
	body := map[string]any{"version": "abc1234", "channel": "production"}

	// A passkey rule: there is no passkey at this door, so it refuses and
	// names the one that has one.
	status, out := postJSON(t, promoteURL, body, token)
	if status != http.StatusForbidden {
		t.Fatalf("promote into a passkey channel = %d %v, want 403", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "production needs a passkey") {
		t.Fatalf("passkey refusal = %v, want it to name the channel and the passkey", out["error"])
	}
	if !strings.Contains(str(t, out, "console_url"), "/a/bab/apps/widget") {
		t.Fatalf("passkey refusal console_url = %v, want the app page", out["console_url"])
	}
	channelAbsent(t, fx, "widget", "production")

	// An approvals rule: the door PROPOSES, at zero confirmations — a bearer
	// token never counts toward a passkey quorum (spec §4).
	setPipeline(t, fx, "widget",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Rules: release.ChannelRules{PromoteApprovals: 2}})
	before := serial(t, fx)
	status, out = postJSON(t, promoteURL, body, token)
	if status != http.StatusAccepted {
		t.Fatalf("promote into an approvals channel = %d %v, want 202", status, out)
	}
	if str(t, out, "result") != "proposed" || str(t, out, "pending_id") == "" {
		t.Fatalf("proposal = %v, want result proposed with a pending_id", out)
	}
	if num(t, out, "needed") != 2 || num(t, out, "confirmed") != 0 {
		t.Fatalf("proposal = %v, want needed 2 / confirmed 0", out)
	}
	if !strings.Contains(str(t, out, "console_url"), "/a/bab/apps/widget") {
		t.Fatalf("proposal console_url = %v, want the app page", out["console_url"])
	}
	channelAbsent(t, fx, "widget", "production")
	if got := serial(t, fx); got != before {
		t.Fatalf("serial after a proposal = %d, want it unmoved at %d — nothing was written for a box to read", got, before)
	}

	// And the CLI can see what it proposed.
	status, out = getJSON(t, fx.ts.URL+"/api/cli/apps/bab/widget/pending", token)
	if status != http.StatusOK {
		t.Fatalf("pending list = %d %v", status, out)
	}
	list, _ := out["pending"].([]any)
	if len(list) != 1 {
		t.Fatalf("pending list = %v, want exactly the one proposal", out["pending"])
	}
	row, _ := list[0].(map[string]any)
	if str(t, row, "kind") != "promote" || num(t, row, "needed") != 2 || num(t, row, "confirmed") != 0 {
		t.Fatalf("pending row = %v, want a promote at 0/2", row)
	}
	if !strings.Contains(str(t, row, "summary"), "abc1234") || !strings.Contains(str(t, row, "summary"), "production") {
		t.Fatalf("pending summary = %q, want it to name the version and the channel", row["summary"])
	}

	// An UNRULED channel of the same pipeline promotes as it always did.
	setPipeline(t, fx, "widget",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production"})
	status, out = postJSON(t, promoteURL, body, token)
	if status != http.StatusOK || str(t, out, "result") != "promoted" {
		t.Fatalf("promote into an unruled channel = %d %v, want a plain 200 promotion", status, out)
	}
	if got := fx.channelVersion(t, "widget", "production"); got.Version != "abc1234" {
		t.Fatalf("production serves %q, want abc1234", got.Version)
	}
}

// TestPipelineQuorumExecutesPromotion walks the whole two-member flow in the
// browser: a passkey-backed proposal counts its proposer, the second member's
// own passkey meets the quorum, and THAT is where the pointer moves.
func TestPipelineQuorumExecutesPromotion(t *testing.T) {
	fx, c, csrf := memberFixture(t) // paul owns, kim is a member
	pipelinedApp(t, fx, "widget", "abc1234",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Rules: release.ChannelRules{PromoteApprovals: 2}})

	status, loc, body := postGated(t, fx, c, fx.u("/apps/widget/promote"),
		url.Values{"csrf": {csrf}, "channel": {"production"}, "version": {"abc1234"}, "confirmed": {"1"}})
	if status != http.StatusSeeOther {
		t.Fatalf("owner proposal = %d -> %q:\n%s", status, loc, body)
	}
	pending, err := fx.st.PendingChangesFor(OpsAccountID, "widget", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("%d pending changes after a proposal, want 1", len(pending))
	}
	pc := pending[0]
	if pc.Kind != "promote" || pc.Quorum != 2 {
		t.Fatalf("pending change = %+v, want a promote needing 2", pc)
	}
	if len(pc.Confirms) != 1 || pc.Confirms[0] != "paul@keymail.dev" {
		t.Fatalf("confirmations = %v, want the passkey-backed proposer counted once", pc.Confirms)
	}
	channelAbsent(t, fx, "widget", "production")

	// The second member confirms with their OWN passkey.
	kim := newBrowser(t)
	fx.setUser("kim@keymail.dev")
	signUp(t, fx, kim, "code-kim-confirm")
	kimCSRF := sessionToken(t, fx, kim)
	before := serial(t, fx)
	confirmURL := fx.u("/apps/widget/pending/" + pc.ID + "/confirm")
	status, loc, body = postGated(t, fx, kim, confirmURL, url.Values{"csrf": {kimCSRF}})
	if status != http.StatusSeeOther {
		t.Fatalf("second confirmation = %d -> %q:\n%s", status, loc, body)
	}
	if got := fx.channelVersion(t, "widget", "production"); got.Version != "abc1234" {
		t.Fatalf("production serves %q after quorum, want abc1234", got.Version)
	}
	if got := serial(t, fx); got != before+1 {
		t.Fatalf("serial after an executed promotion = %d, want %d", got, before+1)
	}
	left, err := fx.st.PendingChangesFor(OpsAccountID, "widget", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("%d pending changes after execution, want the executed one gone", len(left))
	}

	// Confirming it again is the same 404 an id that never existed gets: an
	// executed change is not pending, and a second confirmation must not be
	// able to replay the write.
	status, loc, _ = postForm(t, kim, confirmURL, url.Values{"csrf": {kimCSRF}})
	if status != http.StatusNotFound {
		t.Fatalf("re-confirming an executed change = %d -> %q, want 404", status, loc)
	}
}

// TestPipelineLegacyAppsUntouched: an app with no pipeline meets exactly
// today's doors. The stable refusal is the one every CLI in the field parses,
// it stays byte-identical between a member and an owner, and a hotfix flag
// buys nothing at it.
func TestPipelineLegacyAppsUntouched(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-legacy-owner")
	member := cliToken(t, fx, "alice@keymail.dev", "code-legacy-member")
	promoteURL := fx.ts.URL + "/api/cli/apps/bab/titogo/promote"

	body := map[string]any{"version": "abc1234", "channel": "stable"}
	statusO, outO := postRaw(t, promoteURL, body, owner)
	statusM, outM := postRaw(t, promoteURL, body, member)
	if statusO != http.StatusForbidden || statusM != http.StatusForbidden {
		t.Fatalf("legacy stable promote = owner %d, member %d, want both 403", statusO, statusM)
	}
	if outO != outM {
		t.Fatalf("legacy stable refusal not byte-identical:\nowner:  %q\nmember: %q", outO, outM)
	}
	if !strings.Contains(outO, "stable needs a passkey — finish in the console") {
		t.Fatalf("legacy stable refusal = %q, want today's exact sentence", outO)
	}
	channelAbsent(t, fx, "titogo", "stable")

	// The new hotfix field changes nothing about it: rules are read before
	// the flag ever is, and a pipeline-less app's stable rung is a rule.
	statusH, outH := postRaw(t, promoteURL,
		map[string]any{"version": "abc1234", "channel": "stable", "hotfix": true}, owner)
	if statusH != http.StatusForbidden || outH != outO {
		t.Fatalf("hotfixed legacy stable promote = %d %q, want the same 403 %q", statusH, outH, outO)
	}
	channelAbsent(t, fx, "titogo", "stable")

	// And below stable the legacy ladder still promotes, untouched.
	status, out := postJSON(t, promoteURL, map[string]any{"version": "abc1234", "channel": "edge"}, owner)
	if status != http.StatusOK || str(t, out, "result") != "promoted" {
		t.Fatalf("legacy edge promote = %d %v, want a plain 200 promotion", status, out)
	}
	if got := fx.channelVersion(t, "titogo", "edge"); got.Version != "abc1234" {
		t.Fatalf("edge serves %q, want abc1234", got.Version)
	}
}

// TestPolicyEditPinsSetAt: a policy proposal pins the pipeline it was read
// against. A DIFFERENT write landing in between invalidates it — the channel
// list it carries describes a world that no longer exists, and quietly
// applying it would silently revert whatever landed meanwhile.
func TestPolicyEditPinsSetAt(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "widget", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	setPipeline(t, fx, "widget",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Bake: "24h",
			Rules: release.ChannelRules{ChangeApprovals: 1}})
	token := cliToken(t, fx, "paul@keymail.dev", "code-policy-pin")
	pipelineURL := fx.ts.URL + "/api/cli/apps/bab/widget/pipeline"

	// A guarded edit proposes instead of landing.
	status, out := putJSON(t, pipelineURL, map[string]any{"channels": []map[string]any{
		{"name": "edge"},
		{"name": "production", "bake": "1h", "rules": map[string]any{"change_approvals": 1}},
	}}, token)
	if status != http.StatusAccepted {
		t.Fatalf("guarded pipeline edit = %d %v, want 202", status, out)
	}
	id := str(t, out, "pending_id")
	if id == "" || num(t, out, "needed") != 1 || num(t, out, "confirmed") != 0 {
		t.Fatalf("policy proposal = %v, want a pending_id at 0/1", out)
	}

	// An UNGUARDED edit — production's own entry preserved exactly — lands
	// straight away, and moves the pipeline underneath the proposal.
	status, out = putJSON(t, pipelineURL, map[string]any{"channels": []map[string]any{
		{"name": "edge", "bake": "30m"},
		{"name": "production", "bake": "24h", "rules": map[string]any{"change_approvals": 1}},
	}}, token)
	if status != http.StatusOK {
		t.Fatalf("unguarded pipeline edit = %d %v, want 200", status, out)
	}

	// Confirming the original to quorum: execution refuses.
	c := newBrowser(t)
	signUp(t, fx, c, "code-policy-confirm")
	csrf := sessionToken(t, fx, c)
	status, loc, body := postGated(t, fx, c, fx.u("/apps/widget/pending/"+id+"/confirm"),
		url.Values{"csrf": {csrf}})
	if status != http.StatusSeeOther {
		t.Fatalf("confirming a stale policy proposal = %d -> %q:\n%s", status, loc, body)
	}
	p, err := release.GetPipeline(context.Background(), fx.rel, fx.pub, release.OpsAccount, "widget")
	if err != nil || p == nil {
		t.Fatalf("pipeline after the refused execution = %v, %v", p, err)
	}
	if len(p.Channels) != 2 || p.Channels[0].Bake != "30m" || p.Channels[1].Bake != "24h" {
		t.Fatalf("pipeline after the refused execution = %+v, want the unguarded edit intact", p.Channels)
	}
	// The change stays: a refused execution is retryable, not consumed.
	left, err := fx.st.PendingChangesFor(OpsAccountID, "widget", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].ID != id {
		t.Fatalf("pending changes after a refused execution = %v, want the proposal still there", left)
	}
}

// TestFastTrackProposesWhenGuarded: change_approvals covers overriding a
// bake as well as editing a channel's entry (spec §2), and the waiver it
// gates is pinned to the build it was proposed for.
func TestFastTrackProposesWhenGuarded(t *testing.T) {
	fx, c, csrf := memberFixture(t) // paul owns, kim is a member
	pipelinedApp(t, fx, "widget", "abc1234",
		release.PipelineChannel{Name: "edge", Bake: "24h",
			Rules: release.ChannelRules{ChangeApprovals: 2}})

	status, loc, body := postGated(t, fx, c, fx.u("/apps/widget/fasttrack"),
		url.Values{"csrf": {csrf}, "channel": {"edge"}, "confirmed": {"1"}})
	if status != http.StatusSeeOther {
		t.Fatalf("owner fast-track proposal = %d -> %q:\n%s", status, loc, body)
	}
	if p := fx.channelVersion(t, "widget", "edge"); p.FastTrack {
		t.Fatal("the waiver landed on one owner's say-so despite change_approvals: 2")
	}
	pending, err := fx.st.PendingChangesFor(OpsAccountID, "widget", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Kind != "fasttrack" || pending[0].Quorum != 2 {
		t.Fatalf("pending = %+v, want one fasttrack needing 2", pending)
	}
	if !strings.Contains(pendingSummary(pending[0]), "abc1234") {
		t.Fatalf("summary %q does not name the pinned build", pendingSummary(pending[0]))
	}

	kim := newBrowser(t)
	fx.setUser("kim@keymail.dev")
	signUp(t, fx, kim, "code-kim-fasttrack")
	kimCSRF := sessionToken(t, fx, kim)
	status, loc, body = postGated(t, fx, kim,
		fx.u("/apps/widget/pending/"+pending[0].ID+"/confirm"), url.Values{"csrf": {kimCSRF}})
	if status != http.StatusSeeOther {
		t.Fatalf("second confirmation = %d -> %q:\n%s", status, loc, body)
	}
	p := fx.channelVersion(t, "widget", "edge")
	if !p.FastTrack {
		t.Fatal("edge does not wear the waiver after quorum")
	}
	if len(p.Audit) == 0 || !p.Audit[0].FastTrack {
		t.Fatalf("pointer audit = %+v, want the waiver recorded", p.Audit)
	}
}

// TestPendingDoorsAreNotAnOracle: a pending change is reachable only by a
// member of the account that owns it, only under its own app, and only for
// rejection by its proposer or an owner. Every other shape is the same 404 an
// id that never existed gets — ConfirmChange itself takes no account id, so
// these doors ARE the authorization boundary.
func TestPendingDoorsAreNotAnOracle(t *testing.T) {
	fx, c, csrf := memberFixture(t) // paul owns bab, kim is a member of it
	pipelinedApp(t, fx, "widget", "abc1234",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Rules: release.ChannelRules{PromoteApprovals: 2}})
	if _, err := fx.st.CreateAppIn(OpsAccountID, "other", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	// A second account entirely, with a change of its own.
	if err := fx.st.CreateAccount(2, "bac", "widgets", "bob@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	theirs, err := fx.st.ProposeChange(2, "widget", "promote",
		[]byte(`{"version":"abc1234","channel":"production"}`), 2, "bob@keymail.dev", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	status, loc, body := postGated(t, fx, c, fx.u("/apps/widget/promote"),
		url.Values{"csrf": {csrf}, "channel": {"production"}, "version": {"abc1234"}, "confirmed": {"1"}})
	if status != http.StatusSeeOther {
		t.Fatalf("proposal = %d -> %q:\n%s", status, loc, body)
	}
	pending, err := fx.st.PendingChangesFor(OpsAccountID, "widget", time.Now())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v, %v, want exactly one", pending, err)
	}
	id := pending[0].ID

	// An id that never existed sets the baseline refusal.
	_, _, unknown := postForm(t, c, fx.u("/apps/widget/pending/deadbeef/confirm"), url.Values{"csrf": {csrf}})
	for name, u := range map[string]string{
		"another account's change": fx.u("/apps/widget/pending/" + theirs.ID + "/confirm"),
		"the wrong app":            fx.u("/apps/other/pending/" + id + "/confirm"),
	} {
		status, _, got := postForm(t, c, u, url.Values{"csrf": {csrf}})
		if status != http.StatusNotFound || got != unknown {
			t.Fatalf("%s = %d, body %q, want the same 404 an unknown id gets", name, status, got)
		}
	}
	// None of that recorded a confirmation anywhere.
	if pc, _ := fx.st.PendingChange(theirs.ID, time.Now()); pc == nil || len(pc.Confirms) != 0 {
		t.Fatalf("the other account's change = %+v, want it untouched at zero confirmations", pc)
	}

	// A member who is neither proposer nor owner cannot withdraw it.
	kim := newBrowser(t)
	fx.setUser("kim@keymail.dev")
	signUp(t, fx, kim, "code-kim-reject")
	kimCSRF := sessionToken(t, fx, kim)
	status, _, got := postForm(t, kim, fx.u("/apps/widget/pending/"+id+"/reject"), url.Values{"csrf": {kimCSRF}})
	if status != http.StatusNotFound || got != unknown {
		t.Fatalf("a bystander rejecting = %d, body %q, want the unknown-id 404", status, got)
	}
	if pc, _ := fx.st.PendingChange(id, time.Now()); pc == nil {
		t.Fatal("a bystander's rejection deleted the change")
	}

	// The proposer withdraws it — no passkey needed to REFUSE authority.
	status, _, body = postForm(t, c, fx.u("/apps/widget/pending/"+id+"/reject"), url.Values{"csrf": {csrf}})
	if status != http.StatusSeeOther {
		t.Fatalf("proposer rejecting = %d:\n%s", status, body)
	}
	if pc, _ := fx.st.PendingChange(id, time.Now()); pc != nil {
		t.Fatalf("the change survived its proposer's rejection: %+v", pc)
	}
	channelAbsent(t, fx, "widget", "production")
}

// TestHotfixBypassesOrderNotRules is spec §5's exact sentence, twice over:
// the flag never buys past a channel's rules, and it does bypass the order
// on a channel that carries none.
func TestHotfixBypassesOrderNotRules(t *testing.T) {
	fx := newConsoleFixture(t)
	pipelinedApp(t, fx, "widget", "abc1234",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Rules: release.ChannelRules{Passkey: true}})
	token := cliToken(t, fx, "paul@keymail.dev", "code-hotfix-rules")
	promoteURL := fx.ts.URL + "/api/cli/apps/bab/widget/promote"

	status, out := postJSON(t, promoteURL,
		map[string]any{"version": "abc1234", "channel": "production", "hotfix": true}, token)
	if status != http.StatusForbidden {
		t.Fatalf("hotfixed promote into a passkey channel = %d %v, want the 403 passkey refusal", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "passkey") {
		t.Fatalf("hotfixed refusal = %v, want it to name the passkey", out["error"])
	}
	channelAbsent(t, fx, "widget", "production")

	// An out-of-order target with no rules at all: refused without the flag,
	// allowed with it.
	setPipeline(t, fx, "widget",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "beta"},
		release.PipelineChannel{Name: "production"})
	status, out = postJSON(t, promoteURL,
		map[string]any{"version": "abc1234", "channel": "production"}, token)
	if status != http.StatusConflict {
		t.Fatalf("out-of-order promote = %d %v, want 409", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "beta") {
		t.Fatalf("order refusal = %v, want it to name the predecessor", out["error"])
	}
	channelAbsent(t, fx, "widget", "production")

	status, out = postJSON(t, promoteURL,
		map[string]any{"version": "abc1234", "channel": "production", "hotfix": true}, token)
	if status != http.StatusOK || str(t, out, "result") != "promoted" {
		t.Fatalf("hotfixed out-of-order promote = %d %v, want 200 promoted", status, out)
	}
	if got := fx.channelVersion(t, "widget", "production"); got.Version != "abc1234" {
		t.Fatalf("production serves %q, want abc1234", got.Version)
	}
}
