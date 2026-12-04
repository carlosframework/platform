package console

// The session door's passkey gate (apiinteractiveapproval.go, spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
// §7.2): the old-CLI refusal, the approval wait over a real WebSocket, the
// approve page through the fake Keymail, the re-check before the consume,
// and the passkey-off path left as it was. Account bah, app shop, host
// shop.example.com; paul and olive own it, alice is a member. Sentences are
// compared with interactivecopy.go's constants.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// newIxGatedFx is newIxFx's world with shop at the defaults: every session
// needs a passkey approval.
func newIxGatedFx(t *testing.T, code string) *approveFx {
	t.Helper()
	fx := newIxFx(t, code)
	ixPolicy(t, fx, InteractivePolicy{})
	return &approveFx{fx}
}

// ixPolicy writes shop's policy straight to the table.
func ixPolicy(t *testing.T, fx *interactiveFx, p InteractivePolicy) {
	t.Helper()
	if err := fx.st.PutInteractivePolicy(context.Background(), fx.lifetime(t), p, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func ixOpenApprove() interactive.Open {
	o := ixOpenArgv()
	o.Approve = 1
	return o
}

// ixStatus reads the next frame that is not a keepalive and wants a Status.
func ixStatus(t *testing.T, ws *websocket.Conn) interactive.Status {
	t.Helper()
	kind, payload, err := ixFrameOf(ws)
	if err != nil || kind != interactive.KindStatus {
		t.Fatalf("frame %q (%s) %v, want a Status", kind, payload, err)
	}
	var st interactive.Status
	if err := json.Unmarshal(payload, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// ixAsk dials the door as token with o and wants the approval Status; it
// returns the connection, the Status and the approval as stored.
func ixAsk(t *testing.T, fx *approveFx, token string, o interactive.Open) (*websocket.Conn, interactive.Status, *SessionApproval) {
	t.Helper()
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), token)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ixSendOpen(t, ws, o)
	st := ixStatus(t, ws)
	if st.State != interactive.StateApproval {
		t.Fatalf("status %+v, want approval", st)
	}
	a, err := fx.st.ApprovalByCode(context.Background(), st.Code, time.Now())
	if err != nil {
		t.Fatalf("the approval of %s: %v", st.Code, err)
	}
	return ws, st, a
}

// approveIn approves the row as address from a browser signed in now.
func (fx *approveFx) approveIn(t *testing.T, address string, a *SessionApproval) {
	t.Helper()
	c := fx.browserFor(t, address, fmt.Sprintf("code-ixa-%s-%d", address, gestureSeq.Add(1)))
	fx.approveAs(t, c, address, a.IDHash, a.UserCode)
}

// ixRefusedWith wants the End refused with code and detail.
func ixRefusedWith(t *testing.T, ws *websocket.Conn, code, detail string) {
	t.Helper()
	k, p, err := ixFrameOf(ws)
	if err != nil || k != interactive.KindEnd {
		t.Fatalf("frame %q (%s) %v, want the End", k, p, err)
	}
	if e := endOf(t, p); e.Reason != interactive.EndRefused || e.Refused != code || e.Detail != detail {
		t.Fatalf("end %+v, want refused %s %q", e, code, detail)
	}
}

// ixRefusedRows wants n interactive-refused rows, the last with code.
func ixRefusedRows(t *testing.T, fx *interactiveFx, n int, code string) {
	t.Helper()
	evs := ixWaitEvents(t, fx, "interactive-refused", n)
	var d struct {
		Refused string `json:"refused"`
	}
	if n > 0 && (json.Unmarshal([]byte(evs[0].Detail), &d) != nil || d.Refused != code) {
		t.Fatalf("refused row %q, want refused %s", evs[0].Detail, code)
	}
}

// ixAfterApproval runs f once, in the door, just before its re-check.
func ixAfterApproval(fx *interactiveFx, f func()) {
	var once atomic.Bool
	fx.srv.interactive.beforeRecheck = func(string, *cliLeg) {
		if once.CompareAndSwap(false, true) {
			f()
		}
	}
}

// ixAttachAndFinish attaches a box to the session open on ixHost, wants its
// Open without approve, and ends it from the box.
func ixAttachAndFinish(t *testing.T, fx *interactiveFx, cli *websocket.Conn) {
	t.Helper()
	id, g := ixSessionGrant(t, fx, ixHost)
	box, err := boxDial(t, fx, id, boxHeader(g.Token))
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	raw := boxWant(t, box, interactive.KindOpen)
	var o interactive.Open
	if err := json.Unmarshal(raw, &o); err != nil || strings.Contains(string(raw), "approve") || o.Approve != 0 {
		t.Fatalf("the box's Open %s (%v), want no approve", raw, err)
	}
	ixFinish(t, fx, cli, box, 1)
}

// The passkey-off path is the door as it was: Status waiting first, in the
// same bytes, no approval made, and the box's Open without approve even
// from a CLI that sent it.
func TestIxPasskeyOffUnchanged(t *testing.T) {
	fx := newIxFx(t, "code-ixa-off")
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	ixSendOpen(t, ws, ixOpenApprove())
	if k, p, err := ixRecv(ws); err != nil || k != interactive.KindStatus || string(p) != `{"state":"waiting"}` {
		t.Fatalf("first frame %q %s %v, want Status waiting", k, p, err)
	}
	if n := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM session_approvals`); n != 0 {
		t.Fatalf("%d approvals", n)
	}
	ixAttachAndFinish(t, fx, ws)
	var d map[string]any
	if evs := ixEvents(t, fx, "interactive-start"); len(evs) != 1 || json.Unmarshal([]byte(evs[0].Detail), &d) != nil || d["approval"] != nil {
		t.Fatalf("interactive-start rows %+v", evs)
	}
}

// An Open without approve on a gated app (an older CLI): refused with the
// sentence, one interactive-refused row, and nothing else written.
func TestIxOldCLIRefusedApprovalNeeded(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-old")
	snap := ixSnapshot(t, fx.interactiveFx, ixHost)
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	ixSendOpen(t, ws, ixOpenArgv())
	ixRefusedWith(t, ws, interactive.RefusedApprovalNeeded, fmt.Sprintf(copyIxApprovalNeeded, "shop", "shop"))
	ixRefusedRows(t, fx.interactiveFx, 1, interactive.RefusedApprovalNeeded)
	ixNothingWritten(t, fx.interactiveFx, ixHost, snap)
	if n := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM session_approvals`); n != 0 {
		t.Fatalf("%d approvals", n)
	}
}

// The whole flow: the approval Status with its link, code and expiry, the
// approve page, then waiting, the box and the session; the start row names
// the approval and its approver, and the row is used by that session.
func TestIxApprovalEndToEnd(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-e2e")
	before := time.Now()
	ws, st, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	if st.URL != fx.srv.approveURL(st.Code) || st.Code != a.UserCode || !st.Expires.Equal(a.ExpiresAt) ||
		st.Expires.Before(before.Add(approvalTTL-2*time.Second)) || st.Expires.After(time.Now().Add(approvalTTL)) {
		t.Fatalf("status %+v, approval %+v", st, a)
	}
	if a.Requester != saPaul || a.Host != ixHost || strings.Join(a.Argv, " ") != "bin/rails db:migrate:status" ||
		a.ConsoleBoot != fx.srv.bootID || a.CLITokenHash != hashToken(fx.owner) || a.State != approvalPending {
		t.Fatalf("approval %+v", a)
	}
	if evs := ixEvents(t, fx.interactiveFx, auditActionApprovalRequested); len(evs) != 1 ||
		evs[0].Detail != fmt.Sprintf(auditSessionRequested, ixHost, "bin/rails db:migrate:status", a.UserCode) {
		t.Fatalf("requested rows %+v", evs)
	}
	fx.approveIn(t, saPaul, a)
	ixWantWaiting(t, ws)
	rec, _ := ixRecord(t, fx.interactiveFx, ixHost)
	if rec.Interactive == nil {
		t.Fatal("no marker")
	}
	used := ixApproval(t, fx, a.IDHash)
	if used.State != approvalUsed || used.SessionID != rec.Interactive.ID {
		t.Fatalf("approval after %+v, want used by %s", used, rec.Interactive.ID)
	}
	d := ixStartRow(t, fx.interactiveFx)
	if d["approval"] != a.IDHash || d["approved_by"] != saPaul || d["approved_auth_time"] == nil || d["owner_by"] != nil {
		t.Fatalf("start row %+v", d)
	}
	ixAttachAndFinish(t, fx.interactiveFx, ws)
}

// ixApproval is the approval row hash, in any state.
func ixApproval(t *testing.T, fx *approveFx, hash string) *SessionApproval {
	t.Helper()
	a, err := fx.st.ApprovalByHash(context.Background(), hash)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// ixStartRow is the one interactive-start row's detail.
func ixStartRow(t *testing.T, fx *interactiveFx) map[string]any {
	t.Helper()
	evs := ixEvents(t, fx, "interactive-start")
	var d map[string]any
	if len(evs) != 1 || json.Unmarshal([]byte(evs[0].Detail), &d) != nil {
		t.Fatalf("interactive-start rows %+v", evs)
	}
	return d
}

// ixWantCancelled waits for the door to finish and wants the row cancelled
// for reason, with one cancelled row saying why.
func ixWantCancelled(t *testing.T, fx *approveFx, hash, reason, why string) {
	t.Helper()
	fx.srv.interactive.sessions.Wait()
	if a := ixApproval(t, fx, hash); a.State != approvalCancelled || a.CancelReason != reason {
		t.Fatalf("approval %s (%s), want cancelled (%s)", a.State, a.CancelReason, reason)
	}
	evs := ixEvents(t, fx.interactiveFx, auditActionApprovalCancelled)
	if len(evs) != 1 || evs[0].Detail != fmt.Sprintf(auditSessionRequestCancelled, ixHost, why) {
		t.Fatalf("cancelled rows %+v", evs)
	}
}

// With owner approval on, the requester's approval is followed by the
// owner-approval Status, and a second owner's approval opens the session.
func TestIxApprovalOwnerStage(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-owner")
	fx.secondOwner(t, "code-ixa-owner")
	ixPolicy(t, fx.interactiveFx, InteractivePolicy{OwnerApproval: true})
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	fx.approveIn(t, saPaul, a)
	st := ixStatus(t, ws)
	if st.State != interactive.StateOwnerApproval || st.URL != fx.srv.approveURL(a.UserCode) || st.Code != a.UserCode || !st.Expires.Equal(a.ExpiresAt) {
		t.Fatalf("status %+v, want owner-approval", st)
	}
	fx.approveIn(t, saOlive, a)
	ixWantWaiting(t, ws)
	if d := ixStartRow(t, fx.interactiveFx); d["approved_by"] != saPaul || d["owner_by"] != saOlive || d["owner_auth_time"] == nil {
		t.Fatalf("start row %+v", d)
	}
	ixAttachAndFinish(t, fx.interactiveFx, ws)
}

// Denied in the console, or past its expiry: refused, with the sentence and
// the refused row; the expiry also gets its one expired row, from the run
// sweep's audit (AuditEndedApprovals), however often that runs.
func TestIxApprovalDeniedExpired(t *testing.T) {
	t.Run("denied", func(t *testing.T) {
		fx := newIxGatedFx(t, "code-ixa-denied")
		ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
		c := fx.browserFor(t, saPaul, "code-ixa-denied-browser")
		fx.decide(t, c, a.IDHash, "deny")
		ixRefusedWith(t, ws, interactive.RefusedApprovalDenied, fmt.Sprintf(copyIxApprovalDenied, ixHost))
		ixRefusedRows(t, fx.interactiveFx, 1, interactive.RefusedApprovalDenied)
		if got := ixApproval(t, fx, a.IDHash).State; got != approvalDenied {
			t.Fatalf("approval %s, want denied", got)
		}
	})
	t.Run("expired", func(t *testing.T) {
		fx := newIxGatedFx(t, "code-ixa-expired")
		ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
		if _, err := fx.st.db.Exec(`UPDATE session_approvals SET expires_at = ? WHERE id_hash = ?`, time.Now().Add(-time.Second).Unix(), a.IDHash); err != nil {
			t.Fatal(err)
		}
		fx.srv.interactive.wake.notify(a.IDHash)
		ixRefusedWith(t, ws, interactive.RefusedApprovalExpired, fmt.Sprintf(copyIxApprovalExpired, ixHost))
		ixRefusedRows(t, fx.interactiveFx, 1, interactive.RefusedApprovalExpired)
		if got := ixApproval(t, fx, a.IDHash).State; got != approvalExpired {
			t.Fatalf("approval %s, want expired", got)
		}
		fx.srv.interactive.sessions.Wait()
		for i := 0; i < 2; i++ {
			if err := fx.st.AuditEndedApprovals(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if evs := ixEvents(t, fx.interactiveFx, auditActionApprovalExpired); len(evs) != 1 || evs[0].Detail != fmt.Sprintf(auditSessionExpired, ixHost) {
			t.Fatalf("expired rows %+v", evs)
		}
	})
}

// The CLI closing its connection cancels its approval, which can no longer
// be approved; no refused row (nobody was refused).
func TestIxApprovalCancelOnClose(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-close")
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	ws.Close()
	ixWantCancelled(t, fx, a.IDHash, approvalCancelGone, auditSessionCancelGone)
	if n := len(ixEvents(t, fx.interactiveFx, "interactive-refused")); n != 0 {
		t.Fatalf("%d refused rows", n)
	}
	c := fx.browserFor(t, saPaul, "code-ixa-close-browser")
	// The Review Focus case: the page says the terminal has gone.
	if status, body := fx.page(t, c, a.UserCode); !hasCopy(body, copyDecidedGone) {
		t.Fatalf("the page after the CLI went: %d, want %q", status, copyDecidedGone)
	}
}

// A CLI that goes silent (no FIN, no keepalives) loses its approval within
// KeepaliveLost: the reader's deadline is the seam.
func TestIxApprovalCancelOnSilentCLI(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-silent")
	fx.srv.interactive.keepaliveLost = 300 * time.Millisecond
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	// The console closes the connection when the deadline passes.
	for {
		if _, _, err := ixRecv(ws); err != nil {
			break
		}
	}
	ixWantCancelled(t, fx, a.IDHash, approvalCancelGone, auditSessionCancelGone)
}

// After the approval, a box that takes longer than KeepaliveLost to attach
// does not cut off a CLI that keeps sending keepalives (the reader's
// deadline is refreshed on every frame, through the box wait).
func TestIxSlowPickupWithKeepalives(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-slow")
	lost := 300 * time.Millisecond
	fx.srv.interactive.keepaliveLost = lost
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	fx.approveIn(t, saPaul, a)
	ixWantWaiting(t, ws)
	// Three deadlines' worth of keepalives, each answered, at the pace a
	// CLI sends them (a quarter of the deadline here).
	pace := time.NewTicker(lost / 4)
	defer pace.Stop()
	for start := time.Now(); time.Since(start) < 3*lost; {
		<-pace.C
		if err := interactive.Send(ws, interactive.KindAlive, nil); err != nil {
			t.Fatal(err)
		}
		if k, _, err := ixRecv(ws); err != nil || k != interactive.KindAlive {
			t.Fatalf("keepalive answer %q %v", k, err)
		}
	}
	ixAttachAndFinish(t, fx.interactiveFx, ws)
}

// Authority lost while the session waited refuses it approval-revoked at
// the re-check, and the approval is cancelled, never used.
func TestIxRecheckMembershipRemoved(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-member")
	ws, _, a := ixAsk(t, fx, fx.alice, ixOpenApprove())
	ixAfterApproval(fx.interactiveFx, func() {
		if err := fx.st.RemoveMember(fx.acctID, saAlice); err != nil {
			t.Error(err)
		}
	})
	fx.approveIn(t, saAlice, a)
	ixRefusedWith(t, ws, interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedAccess, "shop"))
	ixWantCancelled(t, fx, a.IDHash, approvalCancelRevoked, auditSessionCancelRevoked)
}

func TestIxRecheckTokenRevoked(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-token")
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	ixAfterApproval(fx.interactiveFx, func() {
		if err := fx.st.RevokeCLITokenValue(fx.owner); err != nil {
			t.Error(err)
		}
	})
	fx.approveIn(t, saPaul, a)
	ixRefusedWith(t, ws, interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedAccess, "shop"))
	ixWantCancelled(t, fx, a.IDHash, approvalCancelRevoked, auditSessionCancelRevoked)
}

func TestIxRecheckInstanceRecreated(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-recreated")
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	ixAfterApproval(fx.interactiveFx, func() {
		ixPutRecord(t, fx.interactiveFx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk", CreatedAt: time.Now().Add(time.Hour).UTC()})
	})
	fx.approveIn(t, saPaul, a)
	ixRefusedWith(t, ws, interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedInstance, ixHost))
	ixWantCancelled(t, fx, a.IDHash, approvalCancelRevoked, auditSessionCancelRevoked)
}

// A deploy that changes the console process the channel declares while the
// session waits: the re-resolution on the re-read record differs from what
// the page showed.
func TestIxRecheckConsoleProcessChanged(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-console")
	no := false
	ixPutRecord(t, fx.interactiveFx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "uk"})
	shipShopRootfs(t, fx.interactiveFx, "r1", []string{"bin/rails", "console"})
	o := interactive.Open{Schema: 1, Process: release.ProcessConsole, Term: "xterm-256color", Cols: 80, Rows: 24, Approve: 1}
	ws, _, a := ixAsk(t, fx, fx.owner, o)
	if a.Process != release.ProcessConsole || strings.Join(a.Argv, " ") != "bin/rails console" || a.Version != "r1" {
		t.Fatalf("approval %+v", a)
	}
	ixAfterApproval(fx.interactiveFx, func() {
		shipShopRootfs(t, fx.interactiveFx, "r2", []string{"bin/rails", "console", "--sandbox"})
	})
	fx.approveIn(t, saPaul, a)
	ixRefusedWith(t, ws, interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedConsole, "shop"))
	ixWantCancelled(t, fx, a.IDHash, approvalCancelRevoked, auditSessionCancelRevoked)
}

// Owner approval turned on after the requester approved: back to
// owner-pending, the CLI told, and another owner's approval opens it.
func TestIxOwnerApprovalTurnedOnMidWait(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-owner-on")
	fx.secondOwner(t, "code-ixa-owner-on")
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	ixAfterApproval(fx.interactiveFx, func() { ixPolicy(t, fx.interactiveFx, InteractivePolicy{OwnerApproval: true}) })
	fx.approveIn(t, saPaul, a)
	if st := ixStatus(t, ws); st.State != interactive.StateOwnerApproval || st.Code != a.UserCode {
		t.Fatalf("status %+v, want owner-approval", st)
	}
	if got := ixApproval(t, fx, a.IDHash).State; got != approvalOwnerPending {
		t.Fatalf("approval %s, want owner-pending", got)
	}
	fx.approveIn(t, saOlive, a)
	ixWantWaiting(t, ws)
	ixAttachAndFinish(t, fx.interactiveFx, ws)
}

// Owner approval turned off while the row waits for an owner: the
// requester's approval stands, and the session opens.
func TestIxOwnerApprovalTurnedOffMidWait(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-owner-off")
	fx.secondOwner(t, "code-ixa-owner-off")
	ixPolicy(t, fx.interactiveFx, InteractivePolicy{OwnerApproval: true})
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	fx.approveIn(t, saPaul, a)
	if st := ixStatus(t, ws); st.State != interactive.StateOwnerApproval {
		t.Fatalf("status %+v, want owner-approval", st)
	}
	ixPolicy(t, fx.interactiveFx, InteractivePolicy{})
	fx.srv.interactive.wake.notify(a.IDHash)
	ixWantWaiting(t, ws)
	if d := ixStartRow(t, fx.interactiveFx); d["approved_by"] != saPaul || d["owner_by"] != nil {
		t.Fatalf("start row %+v", d)
	}
	ixAttachAndFinish(t, fx.interactiveFx, ws)
}

// One live approval per requester per instance: a second door is refused
// approval-limit, with its refused row.
func TestIxApprovalCap(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-cap")
	first, _, _ := ixAsk(t, fx, fx.owner, ixOpenApprove())
	defer first.Close()
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.owner)
	if err != nil {
		t.Fatal(err)
	}
	ixSendOpen(t, ws, ixOpenApprove())
	ixRefusedWith(t, ws, interactive.RefusedApprovalLimit, copyIxApprovalLimit)
	ixRefusedRows(t, fx.interactiveFx, 1, interactive.RefusedApprovalLimit)
}

// A console restart cancels the session approvals of the process before
// it (their doors went with it), so a redial is not capped by them.
func TestIxRestartThenRedial(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-restart")
	dead, _ := fx.sessionApprovalAt(t, saPaul, fx.owner, ixHost, "a-dead-console", time.Now())
	if _, err := NewServer(fx.srv.cfg, fx.st); err != nil {
		t.Fatal(err)
	}
	if a := fx.row(t, dead); a.State != approvalCancelled || a.CancelReason != approvalCancelRestart {
		t.Fatalf("the dead process's approval %s (%s), want cancelled (restart)", a.State, a.CancelReason)
	}
	ws, _, _ := ixAsk(t, fx, fx.owner, ixOpenApprove())
	ws.Close()
}

// An approved session that then finds the instance busy is refused busy,
// and its approval is spent all the same.
func TestIxApprovedThenBusySpendsApproval(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-busy")
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	const liveID = "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	ixAfterApproval(fx.interactiveFx, func() {
		fx.srv.interactive.reserve(&hubSession{id: liveID, acct: fx.acct, app: "shop", host: ixHost})
		rec, _ := ixRecord(t, fx.interactiveFx, ixHost)
		rec.Interactive = &provision.InteractiveState{ID: liveID, By: saBob, Console: fx.srv.bootID, PickupBy: time.Now().Add(time.Minute)}
		ixPutRecord(t, fx.interactiveFx, rec)
	})
	fx.approveIn(t, saPaul, a)
	ixRefusedWith(t, ws, interactive.RefusedBusy, fmt.Sprintf(interactiveBusyMsg, ixHost, saBob))
	if got := ixApproval(t, fx, a.IDHash); got.State != approvalUsed {
		t.Fatalf("approval %s, want used", got.State)
	}
	fx.srv.interactive.release(liveID)
}

// The box's Open never carries approve: the console strips it.
func TestIxOpenApproveStrippedForBox(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-strip")
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	fx.approveIn(t, saPaul, a)
	ixWantWaiting(t, ws)
	ixAttachAndFinish(t, fx.interactiveFx, ws)
}

// Passkey approval turned off (an owner's approved loosening) while a
// session waits makes its approval moot: cancelled as such, and the session
// opens as a passkey-off one, spending nothing. If the gate is back on by
// the re-check (an interactive PUT reset it), the session is refused.
func TestIxPasskeyOffMidWaitIsMoot(t *testing.T) {
	t.Run("in the wait", func(t *testing.T) {
		fx := newIxGatedFx(t, "code-ixa-moot")
		ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
		ixPolicy(t, fx.interactiveFx, InteractivePolicy{PasskeyOff: true})
		fx.srv.interactive.wake.notify(a.IDHash)
		ixWantWaiting(t, ws)
		if d := ixStartRow(t, fx.interactiveFx); d["approval"] != nil {
			t.Fatalf("start row %+v, want no approval", d)
		}
		ixAttachAndFinish(t, fx.interactiveFx, ws)
		ixWantCancelled(t, fx, a.IDHash, approvalCancelMoot, auditSessionCancelMoot)
	})
	t.Run("at the re-check", func(t *testing.T) {
		fx := newIxGatedFx(t, "code-ixa-moot-recheck")
		ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
		ixAfterApproval(fx.interactiveFx, func() { ixPolicy(t, fx.interactiveFx, InteractivePolicy{PasskeyOff: true}) })
		fx.approveIn(t, saPaul, a)
		ixWantWaiting(t, ws)
		ixAttachAndFinish(t, fx.interactiveFx, ws)
		ixWantCancelled(t, fx, a.IDHash, approvalCancelMoot, auditSessionCancelMoot)
	})
	t.Run("gated again", func(t *testing.T) {
		fx := newIxGatedFx(t, "code-ixa-moot-again")
		ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
		ixAfterApproval(fx.interactiveFx, func() { ixPolicy(t, fx.interactiveFx, InteractivePolicy{}) })
		ixPolicy(t, fx.interactiveFx, InteractivePolicy{PasskeyOff: true})
		fx.srv.interactive.wake.notify(a.IDHash)
		ixRefusedWith(t, ws, interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedSettings, "shop"))
		ixWantCancelled(t, fx, a.IDHash, approvalCancelMoot, auditSessionCancelMoot)
	})
}

// The approval dies with its connection even once ready: a CLI that goes
// between the approval and the re-check (here, held at the re-check's seam
// until the door's reader has seen it go) gets nothing consumed and nothing
// admitted, and its approval is cancelled.
func TestIxReadyApprovalDiesWithItsConnection(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-ready-gone")
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	fx.srv.interactive.beforeRecheck = func(_ string, leg *cliLeg) {
		ws.Close()
		<-leg.gone
	}
	snap := ixSnapshot(t, fx.interactiveFx, ixHost)
	fx.approveIn(t, saPaul, a)
	ixWantCancelled(t, fx, a.IDHash, approvalCancelGone, auditSessionCancelGone)
	if a := ixApproval(t, fx, a.IDHash); a.SessionID != "" {
		t.Fatalf("approval consumed by %s", a.SessionID)
	}
	ixNothingWritten(t, fx.interactiveFx, ixHost, snap)
	if n := hubCount(fx.srv.interactive); n != 0 {
		t.Fatalf("the hub holds %d sessions", n)
	}
}

// The guard of "an approval dies with its connection" (Astra R2 P1): a
// keepalive the CLI sends while nobody takes frames (here, during the
// re-check) must not hold the reader. The reader takes the keepalive, then
// sees the CLI close, and the approval is cancelled: no consume, no grant,
// no interactive-start row. A reader that blocked handing the keepalive
// over would never see the close (the bounded wait below fails it).
func TestIxPendingKeepaliveDoesNotHoldTheReader(t *testing.T) {
	fx := newIxGatedFx(t, "code-ixa-pending-alive")
	ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
	fx.srv.interactive.beforeRecheck = func(_ string, leg *cliLeg) {
		if err := interactive.Send(ws, interactive.KindAlive, nil); err != nil {
			t.Error(err)
		}
		ws.Close()
		bound := time.NewTimer(10 * time.Second)
		defer bound.Stop()
		select {
		case <-leg.gone:
		case <-bound.C:
			t.Error("the reader did not see the CLI close: it is held by a frame nobody takes")
		}
	}
	snap := ixSnapshot(t, fx.interactiveFx, ixHost)
	fx.approveIn(t, saPaul, a)
	ixWantCancelled(t, fx, a.IDHash, approvalCancelGone, auditSessionCancelGone)
	if a := ixApproval(t, fx, a.IDHash); a.SessionID != "" || a.State != approvalCancelled {
		t.Fatalf("approval %s, consumed by %q", a.State, a.SessionID)
	}
	ixNothingWritten(t, fx.interactiveFx, ixHost, snap)
}

// A CLI that goes after its approval was spent (the consume committed)
// opens nothing, and the approval's end is still in the log (§8): one
// interactive-approval-cancelled row saying the terminal went away after it
// was approved. The row stays used by the session that never opened. Both
// places the door looks for the CLI after the consume: in the re-check's
// loop (afterConsume) and before the admission (afterGate).
func TestIxSpentApprovalCLIGone(t *testing.T) {
	for _, c := range []struct {
		name string
		seam func(h *interactiveHub, f func(string, *cliLeg))
	}{
		{"after the consume", func(h *interactiveHub, f func(string, *cliLeg)) { h.afterConsume = f }},
		{"before the admission", func(h *interactiveHub, f func(string, *cliLeg)) { h.afterGate = f }},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newIxGatedFx(t, "code-ixa-spent-gone")
			ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
			c.seam(fx.srv.interactive, func(_ string, leg *cliLeg) {
				ws.Close()
				<-leg.gone
			})
			snap := ixSnapshot(t, fx.interactiveFx, ixHost)
			fx.approveIn(t, saPaul, a)
			fx.srv.interactive.sessions.Wait()
			if got := ixApproval(t, fx, a.IDHash); got.State != approvalUsed || got.SessionID == "" {
				t.Fatalf("approval %s (session %q), want used", got.State, got.SessionID)
			}
			evs := ixEvents(t, fx.interactiveFx, auditActionApprovalCancelled)
			if len(evs) != 1 || evs[0].Detail != fmt.Sprintf(auditSessionRequestCancelled, ixHost, auditSessionCancelGoneApproved) {
				t.Fatalf("cancelled rows %+v", evs)
			}
			if n := len(ixEvents(t, fx.interactiveFx, "interactive-refused")); n != 0 {
				t.Fatalf("%d refused rows", n)
			}
			ixNothingWritten(t, fx.interactiveFx, ixHost, snap)
			if n := hubCount(fx.srv.interactive); n != 0 {
				t.Fatalf("the hub holds %d sessions", n)
			}
		})
	}
}

// An approval cancelled behind the door's back is refused approval-revoked
// with the sentence its cancel reason names (spec §3: a refusal says what
// actually changed), not always the instance's.
func TestIxCancelledRefusalNamesTheReason(t *testing.T) {
	for _, c := range []struct{ reason, want string }{
		{approvalCancelTrashed, fmt.Sprintf(copyIxRevokedTrashed, "shop")},
		{approvalCancelRenamed, fmt.Sprintf(copyIxRevokedRenamed, "shop")},
		{approvalCancelMoved, fmt.Sprintf(copyIxRevokedMoved, "shop")},
		{approvalCancelRemoved, fmt.Sprintf(copyIxRevokedRemoved, "shop")},
		{approvalCancelRestart, copyIxRevokedRestart},
		{approvalCancelInteractiveOff, fmt.Sprintf(interactiveOffMsg, "shop", "shop")},
		{approvalCancelRules, fmt.Sprintf(copyIxRevokedSettings, "shop")},
		{approvalCancelRevoked, fmt.Sprintf(copyIxRevokedAccess, "shop")},
		{"something-new", fmt.Sprintf(copyIxRevokedInstance, ixHost)},
	} {
		t.Run(c.reason, func(t *testing.T) {
			fx := newIxGatedFx(t, "code-ixa-cancelled-"+c.reason)
			ws, _, a := ixAsk(t, fx, fx.owner, ixOpenApprove())
			if _, err := fx.st.db.Exec(`UPDATE session_approvals SET state = ?, cancel_reason = ? WHERE id_hash = ?`,
				approvalCancelled, c.reason, a.IDHash); err != nil {
				t.Fatal(err)
			}
			fx.srv.interactive.wake.notify(a.IDHash)
			ixRefusedWith(t, ws, interactive.RefusedApprovalRevoked, c.want)
			ixRefusedRows(t, fx.interactiveFx, 1, interactive.RefusedApprovalRevoked)
		})
	}
}
