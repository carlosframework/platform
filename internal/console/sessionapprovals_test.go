package console

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	apRequester = "dev@example.com"
	apOwner     = "owner@example.com"
	apBoot      = "boot-now"
)

// approvalFixture is a store with one account holding the app "web".
type approvalFixture struct {
	st        *Store
	acct      int64
	lifetime  string
	tokenHash string
}

func newApprovalFixture(t *testing.T) *approvalFixture {
	t.Helper()
	st, id, life := policyApp(t, "web")
	return &approvalFixture{st: st, acct: id, lifetime: life, tokenHash: hashToken("cli-bearer")}
}

// session is a session approval request for the fixture's app on host.
func (fx *approvalFixture) session(host string) SessionApproval {
	return SessionApproval{Kind: approvalKindSession, AccountID: fx.acct, App: "web", Lifetime: fx.lifetime,
		Host: host, Process: "console", Argv: []string{"bin/rails", "console"}, Version: "v1",
		Requester: apRequester, CLITokenHash: fx.tokenHash, ClientIP: "192.0.2.1", ConsoleBoot: apBoot}
}

// setting is a settings approval request for the fixture's app.
func (fx *approvalFixture) setting() SessionApproval {
	off := true
	return SessionApproval{Kind: approvalKindSetting, AccountID: fx.acct, App: "web", Lifetime: fx.lifetime,
		Change: &InteractivePolicyChange{PasskeyOff: &off}, Requester: apOwner, CLITokenHash: fx.tokenHash, ClientIP: "192.0.2.1"}
}

func (fx *approvalFixture) create(t *testing.T, a SessionApproval, now time.Time) (id, code string) {
	t.Helper()
	id, code, err := fx.st.NewSessionApproval(context.Background(), a, now)
	if err != nil {
		t.Fatal(err)
	}
	return id, code
}

func (fx *approvalFixture) get(t *testing.T, id string) *SessionApproval {
	t.Helper()
	a, err := fx.st.ApprovalByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// force puts the row in state, behind the store's back.
func (fx *approvalFixture) force(t *testing.T, id, state string) {
	t.Helper()
	if _, err := fx.st.db.Exec(`UPDATE session_approvals SET state = ? WHERE id_hash = ?`, state, hashToken(id)); err != nil {
		t.Fatal(err)
	}
}

// approve runs approveTx in a transaction of its own.
func (fx *approvalFixture) approve(id, from, to, by string, now time.Time) error {
	ctx := context.Background()
	tx, err := fx.st.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := approveTx(ctx, tx, hashToken(id), from, to, by, now.Add(-time.Second), now); err != nil {
		return err
	}
	return tx.Commit()
}

// consume runs ConsumeApproval in a transaction of its own.
func (fx *approvalFixture) consume(id string, now time.Time) error {
	ctx := context.Background()
	tx, err := fx.st.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fx.st.ConsumeApproval(ctx, tx, hashToken(id), "session-1", now); err != nil {
		return err
	}
	return tx.Commit()
}

var approvalStates = []string{approvalPending, approvalOwnerPending, approvalReady, approvalUsed, approvalDenied, approvalExpired, approvalCancelled}

// TestApprovalTransitions walks every (from, to) pair through each mover
// (spec §7.3.1): every allowed edge succeeds, every other edge is
// errApprovalNotPending, and a row past expires_at refuses everything but
// expired and cancelled.
func TestApprovalTransitions(t *testing.T) {
	type edge struct{ kind, from, to string }
	approveEdges := map[edge]bool{
		{approvalKindSession, approvalPending, approvalReady}:        true,
		{approvalKindSession, approvalPending, approvalOwnerPending}: true,
		{approvalKindSetting, approvalPending, approvalUsed}:         true,
		{approvalKindSession, approvalOwnerPending, approvalReady}:   true,
	}
	live := map[string]bool{approvalPending: true, approvalOwnerPending: true, approvalReady: true}
	doorAllowed := func(kind, from, to string, expired bool) bool {
		switch to {
		case approvalCancelled:
			return live[from]
		case approvalExpired:
			return live[from] && expired
		case approvalDenied:
			return !expired && (from == approvalPending || from == approvalOwnerPending)
		case approvalReady:
			return !expired && kind == approvalKindSession && from == approvalOwnerPending
		case approvalOwnerPending:
			return !expired && kind == approvalKindSession && from == approvalReady
		}
		return false
	}
	created := time.Now()
	for _, kind := range []string{approvalKindSession, approvalKindSetting} {
		for _, expired := range []bool{false, true} {
			now := created.Add(time.Minute)
			if expired {
				now = created.Add(approvalTTL + time.Minute)
			}
			for _, from := range approvalStates {
				name := kind + "/" + from
				if expired {
					name += "/expired"
				}
				t.Run(name, func(t *testing.T) {
					fx := newApprovalFixture(t)
					a := fx.session("box-1")
					if kind == approvalKindSetting {
						a = fx.setting()
					}
					// The requester stage is the requester's; the owner
					// stage another owner's.
					by := a.Requester
					if from == approvalOwnerPending {
						by = apOwner
					}
					id, _ := fx.create(t, a, created)
					// check puts the row in from, runs one mover for the
					// edge, and checks it moved to `to` exactly when allowed.
					check := func(mover, to string, want bool, run func() error) {
						t.Helper()
						fx.force(t, id, from)
						err := run()
						if want != (err == nil) || (err != nil && !errors.Is(err, errApprovalNotPending)) {
							t.Fatalf("%s %s->%s = %v, want allowed=%v", mover, from, to, err, want)
						}
						got := fx.get(t, id).State
						if (want && got != to) || (!want && got != from) {
							t.Fatalf("%s %s->%s left state %q", mover, from, to, got)
						}
					}
					for _, to := range approvalStates {
						check("approveTx", to, !expired && approveEdges[edge{kind, from, to}], func() error {
							return fx.approve(id, from, to, by, now)
						})
						check("MoveApproval", to, doorAllowed(kind, from, to, expired), func() error {
							return fx.st.MoveApproval(context.Background(), hashToken(id), []string{from}, to, now)
						})
						if to == approvalUsed {
							want := !expired && kind == approvalKindSession && from == approvalReady
							check("ConsumeApproval", to, want, func() error { return fx.consume(id, now) })
						}
					}
				})
			}
		}
	}
}

// A mover asked for an edge outside the table is refused even when the row
// is in the from-state it names.
func TestApprovalMoveRefusesUnknownEdge(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	id, _ := fx.create(t, fx.session("box-1"), now)
	if err := fx.st.MoveApproval(context.Background(), hashToken(id), []string{approvalPending}, approvalReady, now); !errors.Is(err, errApprovalNotPending) {
		t.Fatalf("door pending->ready = %v, want errApprovalNotPending (only a replayed step-up approves)", err)
	}
	if err := fx.st.MoveApproval(context.Background(), hashToken(id), []string{approvalPending}, approvalUsed, now); !errors.Is(err, errApprovalNotPending) {
		t.Fatalf("door pending->used = %v, want errApprovalNotPending", err)
	}
	if got := fx.get(t, id).State; got != approvalPending {
		t.Fatalf("state %q", got)
	}
}

// The requester stage is the requester's own; the owner stage is another
// owner's, never the requester's.
func TestApprovalApproverChecks(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	id, _ := fx.create(t, fx.session("box-1"), now)
	if err := fx.approve(id, approvalPending, approvalOwnerPending, apOwner, now); !errors.Is(err, errApprovalNotPending) {
		t.Fatalf("someone else's requester stage = %v", err)
	}
	if err := fx.approve(id, approvalPending, approvalOwnerPending, apRequester, now); err != nil {
		t.Fatal(err)
	}
	if err := fx.approve(id, approvalOwnerPending, approvalReady, apRequester, now); !errors.Is(err, errApprovalNotPending) {
		t.Fatalf("requester approving their own owner stage = %v", err)
	}
	if err := fx.approve(id, approvalOwnerPending, approvalReady, apOwner, now); err != nil {
		t.Fatal(err)
	}
	a := fx.get(t, id)
	if a.State != approvalReady || a.ApprovedBy != apRequester || a.OwnerBy != apOwner ||
		a.ApprovedAt.IsZero() || a.OwnerAt.IsZero() || a.ApprovedAuthTime.IsZero() || a.OwnerAuthTime.IsZero() {
		t.Fatalf("approved row = %+v", a)
	}
}

func TestApprovalConcurrentApprove(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	id, _ := fx.create(t, fx.session("box-1"), now)
	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = fx.approve(id, approvalPending, approvalReady, apRequester, now)
		}(i)
	}
	close(start)
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, errApprovalNotPending):
			t.Fatalf("loser's error = %v, want errApprovalNotPending", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d approvals won, want exactly 1 (%v)", won, errs)
	}
}

// At most one live session approval per requester per instance and three
// per requester in all, counting only this console process's rows (spec
// §7.2 step 5).
func TestApprovalCaps(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	ctx := context.Background()
	// A dead boot's rows are not counted.
	for _, host := range []string{"box-1", "box-2", "box-3"} {
		old := fx.session(host)
		old.ConsoleBoot = "boot-old"
		fx.create(t, old, now)
	}
	fx.create(t, fx.session("box-1"), now)
	if _, _, err := fx.st.NewSessionApproval(ctx, fx.session("box-1"), now); !errors.Is(err, errApprovalCap) {
		t.Fatalf("second on one instance = %v, want errApprovalCap", err)
	}
	fx.create(t, fx.session("box-2"), now)
	id3, _ := fx.create(t, fx.session("box-3"), now)
	if _, _, err := fx.st.NewSessionApproval(ctx, fx.session("box-4"), now); !errors.Is(err, errApprovalCap) {
		t.Fatalf("fourth overall = %v, want errApprovalCap", err)
	}
	// Another requester has caps of their own.
	other := fx.session("box-1")
	other.Requester = "other@example.com"
	fx.create(t, other, now)
	// A decided row frees its place; so does an expired one.
	if err := fx.st.MoveApproval(ctx, hashToken(id3), []string{approvalPending}, approvalDenied, now); err != nil {
		t.Fatal(err)
	}
	fx.create(t, fx.session("box-4"), now)
	later := now.Add(approvalTTL + time.Second)
	for _, host := range []string{"box-1", "box-2", "box-3"} {
		fx.create(t, fx.session(host), later)
	}
}

func TestSettingApprovalOneLive(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	ctx := context.Background()
	id, _ := fx.create(t, fx.setting(), now)
	second := fx.setting()
	second.Requester = "owner2@example.com"
	_, _, err := fx.st.NewSessionApproval(ctx, second, now)
	if !errors.Is(err, errSettingApprovalLive) {
		t.Fatalf("second settings approval = %v, want errSettingApprovalLive", err)
	}
	var live *settingApprovalLiveError
	if !errors.As(err, &live) || live.Requester != apOwner || !live.Expires.Equal(time.Unix(now.Add(approvalTTL).Unix(), 0)) {
		t.Fatalf("refusal carries %+v, want the first requester and its expiry", live)
	}
	// A session approval is not a settings approval.
	fx.create(t, fx.session("box-1"), now)
	if err := fx.st.CancelApproval(ctx, hashToken(id), approvalCancelCLI, now); err != nil {
		t.Fatal(err)
	}
	fx.create(t, second, now)
}

func TestApprovalCancelOtherBoot(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	old := fx.session("box-1")
	old.ConsoleBoot = "boot-old"
	oldID, _ := fx.create(t, old, now)
	curID, _ := fx.create(t, fx.session("box-2"), now)
	setID, _ := fx.create(t, fx.setting(), now)
	if err := fx.st.CancelOtherBootApprovals(context.Background(), apBoot, now); err != nil {
		t.Fatal(err)
	}
	if a := fx.get(t, oldID); a.State != approvalCancelled || a.CancelReason != approvalCancelRestart {
		t.Fatalf("other boot's session row: %s/%s", a.State, a.CancelReason)
	}
	if a := fx.get(t, curID); a.State != approvalPending {
		t.Fatalf("this boot's session row: %s", a.State)
	}
	if a := fx.get(t, setID); a.State != approvalPending {
		t.Fatalf("settings row (no door, no boot): %s", a.State)
	}
}

func TestApprovalCodeLookupLiveOnly(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	ctx := context.Background()
	id, code := fx.create(t, fx.session("box-1"), now)
	if len(code) != userCodeLen+1 || code[userCodeLen/2] != '-' {
		t.Fatalf("code %q is not newUserCode's shape", code)
	}
	typed := strings.ToLower(strings.ReplaceAll(code, "-", " "))
	a, err := fx.st.ApprovalByCode(ctx, typed, now)
	if err != nil || a.IDHash != hashToken(id) {
		t.Fatalf("lookup by %q = %+v, %v", typed, a, err)
	}
	if _, err := fx.st.ApprovalByCode(ctx, code, now.Add(approvalTTL+time.Second)); !errors.Is(err, errApprovalNotFound) {
		t.Fatalf("expired code = %v, want errApprovalNotFound", err)
	}
	if err := fx.approve(id, approvalPending, approvalReady, apRequester, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.ApprovalByCode(ctx, code, now); err != nil {
		t.Fatalf("ready row by code = %v, want found (still live)", err)
	}
	if err := fx.consume(id, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.ApprovalByCode(ctx, code, now); !errors.Is(err, errApprovalNotFound) {
		t.Fatalf("used code = %v, want errApprovalNotFound", err)
	}
	if _, err := fx.st.ApprovalByCode(ctx, "AAAA-AAAA", now); !errors.Is(err, errApprovalNotFound) {
		t.Fatalf("unknown code = %v", err)
	}
	// By id and by hash still find the decided row.
	if a, err := fx.st.ApprovalByHash(ctx, hashToken(id)); err != nil || a.State != approvalUsed || a.SessionID != "session-1" {
		t.Fatalf("by hash = %+v, %v", a, err)
	}
}

// The row keeps the request as made, and stores only the id's hash.
func TestApprovalRecordRoundTrip(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	in := fx.session("box-1")
	id, code := fx.create(t, in, now)
	if len(id) != 64 {
		t.Fatalf("id %q is not 32 random bytes in hex", id)
	}
	var raw int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM session_approvals WHERE id_hash = ?`, id).Scan(&raw); err != nil || raw != 0 {
		t.Fatalf("raw id stored (%d, %v)", raw, err)
	}
	a := fx.get(t, id)
	if a.IDHash != hashToken(id) || a.UserCode != code || a.Kind != approvalKindSession || a.AccountID != fx.acct ||
		a.App != "web" || a.Lifetime != fx.lifetime || a.Host != "box-1" || a.Process != "console" ||
		strings.Join(a.Argv, " ") != "bin/rails console" || a.Version != "v1" || a.Requester != apRequester ||
		a.CLITokenHash != fx.tokenHash || a.ClientIP != "192.0.2.1" || a.ConsoleBoot != apBoot ||
		a.State != approvalPending || a.Change != nil ||
		!a.CreatedAt.Equal(time.Unix(now.Unix(), 0)) || !a.ExpiresAt.Equal(time.Unix(now.Add(approvalTTL).Unix(), 0)) {
		t.Fatalf("row = %+v", a)
	}
	sid, _ := fx.create(t, fx.setting(), now)
	s := fx.get(t, sid)
	if s.Change == nil || s.Change.PasskeyOff == nil || !*s.Change.PasskeyOff || s.Change.OwnerApproval != nil || s.Change.LimitSeconds != nil {
		t.Fatalf("settings change = %+v", s.Change)
	}
	if _, err := fx.st.ApprovalByID(context.Background(), "nope"); !errors.Is(err, errApprovalNotFound) {
		t.Fatalf("unknown id = %v", err)
	}
}

// A request that resolved the app and paused while it was purged and its
// name reused cannot create an approval for the new app (spec §6.1, Astra
// R3 P2-2); nor can one for a trashed app.
func TestApprovalCreateAcrossPurgeRecreate(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	ctx := context.Background()
	stale := fx.session("box-1")
	if err := fx.st.TrashAppRow(fx.acct, "web", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fx.st.NewSessionApproval(ctx, stale, now); !errors.Is(err, errApprovalAppGone) {
		t.Fatalf("trashed app = %v, want errApprovalAppGone", err)
	}
	if err := fx.st.PurgeAppRow(fx.acct, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(fx.acct, "web", apOwner, now); err != nil {
		t.Fatal(err)
	}
	for _, a := range []SessionApproval{stale, fx.setting()} {
		if _, _, err := fx.st.NewSessionApproval(ctx, a, now); !errors.Is(err, errApprovalAppGone) {
			t.Fatalf("%s approval across a purge and recreate = %v, want errApprovalAppGone", a.Kind, err)
		}
	}
	var n int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM session_approvals`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused creates wrote %d rows (%v)", n, err)
	}
	// The same check guards the approve and consume transitions.
	fresh := newApprovalFixture(t)
	id, _ := fresh.create(t, fresh.session("box-1"), now)
	if err := fresh.approve(id, approvalPending, approvalReady, apRequester, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.st.db.Exec(`UPDATE apps SET deleted_at = 1 WHERE account_id = ?`, fresh.acct); err != nil {
		t.Fatal(err)
	}
	if err := fresh.consume(id, now); !errors.Is(err, errApprovalAppGone) {
		t.Fatalf("consume on a trashed app = %v, want errApprovalAppGone", err)
	}
}

// A settings approval holds the app's durable lifetime, so it still applies
// after the console restarts between its creation and its approval (spec
// §6.1, Astra R4 P2-1).
func TestSettingApprovalSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	acct := tempStoreAccount(t, st)
	now := time.Now()
	if _, err := st.CreateAppIn(acct, "web", apOwner, now); err != nil {
		t.Fatal(err)
	}
	fx := &approvalFixture{st: st, acct: acct, lifetime: mustLife(t, st, acct, "web").Lifetime, tokenHash: hashToken("cli-bearer")}
	id, _ := fx.create(t, fx.setting(), now)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fx.st = st
	if l, _, err := st.AppLifetime(context.Background(), acct, "web"); err != nil || l != fx.get(t, id).Lifetime {
		t.Fatalf("lifetime after restart %q (%v), row holds %q", l, err, fx.get(t, id).Lifetime)
	}
	if err := fx.approve(id, approvalPending, approvalUsed, apOwner, now.Add(time.Minute)); err != nil {
		t.Fatalf("approving after a restart = %v", err)
	}
}

// Trash, rename, move and every removal cancel the app's live approvals,
// each with its reason (spec §6.1, §7.3.1); trash keeps the policy.
func TestApprovalCancelledByAppLifecycle(t *testing.T) {
	for _, c := range []struct {
		name   string
		reason string
		act    func(t *testing.T, fx *approvalFixture)
	}{
		{"TrashAppRow", approvalCancelTrashed, func(t *testing.T, fx *approvalFixture) {
			if err := fx.st.TrashAppRow(fx.acct, "web", time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"TrashClaimAppRow", approvalCancelTrashed, func(t *testing.T, fx *approvalFixture) {
			claimAppID(t, fx.st, fx.acct, "web", "inc-1")
			if ok, err := fx.st.TrashClaimAppRow(fx.acct, "web", "inc-1", time.Now()); err != nil || !ok {
				t.Fatalf("TrashClaimAppRow = %v, %v", ok, err)
			}
		}},
		{"MarkClaimAppRetired", approvalCancelTrashed, func(t *testing.T, fx *approvalFixture) {
			claimAppID(t, fx.st, fx.acct, "web", "inc-1")
			if err := fx.st.MarkClaimAppRetired(fx.acct, "web", "inc-1", time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"ExpireAppRow", approvalCancelTrashed, func(t *testing.T, fx *approvalFixture) {
			// A temporary app's expiry is its trash.
			if _, err := fx.st.db.Exec(`UPDATE apps SET expires_at = ? WHERE account_id = ? AND app = 'web'`, time.Now().Add(time.Hour).Unix(), fx.acct); err != nil {
				t.Fatal(err)
			}
			if ok, err := fx.st.ExpireAppRow(fx.acct, "web", time.Now()); err != nil || !ok {
				t.Fatalf("ExpireAppRow = %v, %v", ok, err)
			}
		}},
		{"RenameAppIn", approvalCancelRenamed, func(t *testing.T, fx *approvalFixture) {
			if err := fx.st.RenameAppIn(fx.acct, "web", "www"); err != nil {
				t.Fatal(err)
			}
		}},
		{"MoveApp", approvalCancelMoved, func(t *testing.T, fx *approvalFixture) {
			if err := fx.st.MoveApp("web", fx.acct, policyAccount(t, fx.st)); err != nil {
				t.Fatal(err)
			}
		}},
		{"PurgeAppRow", approvalCancelRemoved, func(t *testing.T, fx *approvalFixture) {
			// Trash cancels first; put the rows back to see the purge's own.
			if err := fx.st.TrashAppRow(fx.acct, "web", time.Now()); err != nil {
				t.Fatal(err)
			}
			fx.revive(t)
			if err := fx.st.PurgeAppRow(fx.acct, "web"); err != nil {
				t.Fatal(err)
			}
		}},
		{"ReapAccount", approvalCancelRemoved, func(t *testing.T, fx *approvalFixture) {
			if err := fx.st.ReapAccount(fx.acct, time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newApprovalFixture(t)
			now := time.Now()
			mustPutPolicy(t, fx.st, fx.lifetime, strictPolicy)
			sess, _ := fx.create(t, fx.session("box-1"), now)
			ready, _ := fx.create(t, fx.session("box-2"), now)
			if err := fx.approve(ready, approvalPending, approvalReady, apRequester, now); err != nil {
				t.Fatal(err)
			}
			set, _ := fx.create(t, fx.setting(), now)
			// Another app's approval is not touched.
			if _, err := fx.st.CreateAppIn(fx.acct, "api", apOwner, now); err != nil {
				t.Fatal(err)
			}
			other := fx.session("box-9")
			other.App, other.Lifetime = "api", mustLife(t, fx.st, fx.acct, "api").Lifetime
			otherID, _ := fx.create(t, other, now)
			c.act(t, fx)
			for _, id := range []string{sess, ready, set} {
				if a := fx.get(t, id); a.State != approvalCancelled || a.CancelReason != c.reason {
					t.Fatalf("%s row after %s: %s/%q, want cancelled/%q", a.Kind, c.name, a.State, a.CancelReason, c.reason)
				}
			}
			if c.name != "ReapAccount" {
				if a := fx.get(t, otherID); a.State != approvalPending {
					t.Fatalf("another app's approval: %s", a.State)
				}
			}
		})
	}
}

// revive puts every cancelled row of the fixture back to pending.
func (fx *approvalFixture) revive(t *testing.T) {
	t.Helper()
	if _, err := fx.st.db.Exec(`UPDATE session_approvals SET state = 'pending', cancel_reason = '' WHERE state = 'cancelled'`); err != nil {
		t.Fatal(err)
	}
}

// The sweep expires lapsed rows, cancels dead lifetimes' live rows and
// prunes rows past the 90-day trail.
func TestApprovalSweep(t *testing.T) {
	fx := newApprovalFixture(t)
	ctx := context.Background()
	t0 := time.Now()
	ancient, _ := fx.create(t, fx.session("box-2"), t0.Add(-approvalKeep-time.Hour))
	// Every fixture is created while lapsed is still unexpired: a creation
	// expires lapsed rows itself, and this test is about the sweep doing it.
	lapsed, _ := fx.create(t, fx.session("box-1"), t0)
	live, _ := fx.create(t, fx.session("box-3"), t0.Add(5*time.Minute))
	orphanID, _ := fx.create(t, fx.setting(), t0.Add(5*time.Minute))
	// The orphan's app row goes behind the store's back (no forget).
	if _, err := fx.st.db.Exec(`UPDATE session_approvals SET lifetime = 'dead-lifetime' WHERE id_hash = ?`, hashToken(orphanID)); err != nil {
		t.Fatal(err)
	}
	if a := fx.get(t, lapsed); a.State != approvalPending {
		t.Fatalf("before the sweep the lapsed row is %s, want still pending", a.State)
	}
	// Past lapsed's expiry, before live's and the orphan's.
	now := t0.Add(approvalTTL + time.Second)
	if err := fx.st.SweepInteractive(ctx, now); err != nil {
		t.Fatal(err)
	}
	if a := fx.get(t, lapsed); a.State != approvalExpired {
		t.Fatalf("lapsed row: %s", a.State)
	}
	if _, err := fx.st.ApprovalByID(ctx, ancient); !errors.Is(err, errApprovalNotFound) {
		t.Fatalf("90-day-old row kept: %v", err)
	}
	if a := fx.get(t, live); a.State != approvalPending {
		t.Fatalf("live row: %s", a.State)
	}
	if a := fx.get(t, orphanID); a.State != approvalCancelled || a.CancelReason != approvalCancelRemoved {
		t.Fatalf("dead lifetime's row: %s/%s", a.State, a.CancelReason)
	}
}

// A host-claim console refuses interactive sessions, and the claim gate
// refuses every write of an approval, even under an app permit.
func TestSessionApprovalsClaimSQLRefused(t *testing.T) {
	// One row written before the gate, so the UPDATE and DELETE have a row
	// to be refused on.
	path := filepath.Join(t.TempDir(), "console.db")
	plain, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.db.Exec(`INSERT INTO session_approvals (id_hash, kind, user_code, account_id, app, lifetime, requester, cli_token_hash, created_at, expires_at, state)
		VALUES ('h0', 'session', 'AAAA-AAAA', 7, 'blog', 'life', 'p@x', 't', 1, 2, 'pending')`); err != nil {
		t.Fatal(err)
	}
	plain.Close()
	s, err := OpenGated(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	seedGateApp(t, s)
	if claimSQLTables["session_approvals"].Refuse == "" || claimWriterReasons["sql/session_approvals"] == "" {
		t.Fatal("session_approvals is not a refused table with a written reason")
	}
	err = s.withClaimSQL(gateCtx(t), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, q := range []string{
			`INSERT INTO session_approvals (id_hash, kind, user_code, account_id, app, lifetime, requester, cli_token_hash, created_at, expires_at, state)
				VALUES ('h1', 'session', 'BBBB-BBBB', 7, 'blog', 'life', 'p@x', 't', 1, 2, 'pending')`,
			`UPDATE session_approvals SET state = 'cancelled'`,
			`DELETE FROM session_approvals`,
		} {
			_, err := v.db.Exec(q)
			requireDenied(t, q, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The housekeeping that runs on every console skips a gated store.
	if err := s.SweepInteractive(context.Background(), time.Now()); err != nil {
		t.Fatalf("sweep on a gated store = %v", err)
	}
	if err := s.CancelOtherBootApprovals(context.Background(), "boot", time.Now()); err != nil {
		t.Fatalf("console-start cancel on a gated store = %v", err)
	}
}

// CancelApproval moves a live row to cancelled with its reason, once.
func TestApprovalCancel(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	ctx := context.Background()
	id, _ := fx.create(t, fx.session("box-1"), now)
	if err := fx.st.CancelApproval(ctx, hashToken(id), approvalCancelGone, now); err != nil {
		t.Fatal(err)
	}
	if a := fx.get(t, id); a.State != approvalCancelled || a.CancelReason != approvalCancelGone {
		t.Fatalf("row %s/%s", a.State, a.CancelReason)
	}
	if err := fx.st.CancelApproval(ctx, hashToken(id), approvalCancelRevoked, now); !errors.Is(err, errApprovalNotPending) {
		t.Fatalf("second cancel = %v", err)
	}
	if err := fx.approve(id, approvalPending, approvalReady, apRequester, now); !errors.Is(err, errApprovalNotPending) {
		t.Fatalf("approving a cancelled row = %v", err)
	}
}

// raceCalls runs every call at once, released together, and returns each
// call's error in order.
func raceCalls(calls ...func() error) []error {
	errs := make([]error, len(calls))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Add(1)
		go func(i int, call func() error) {
			defer wg.Done()
			<-start
			errs[i] = call()
		}(i, call)
	}
	close(start)
	wg.Wait()
	return errs
}

// wins counts the nil errors and fails on any refusal that is not want.
func wins(t *testing.T, errs []error, want error) int {
	t.Helper()
	n := 0
	for _, err := range errs {
		switch {
		case err == nil:
			n++
		case !errors.Is(err, want):
			t.Fatalf("a losing call failed with %v, want %v", err, want)
		}
	}
	return n
}

func TestApprovalConcurrentConsume(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	id, _ := fx.create(t, fx.session("box-1"), now)
	if err := fx.approve(id, approvalPending, approvalReady, apRequester, now); err != nil {
		t.Fatal(err)
	}
	calls := make([]func() error, 8)
	for i := range calls {
		calls[i] = func() error { return fx.consume(id, now) }
	}
	if n := wins(t, raceCalls(calls...), errApprovalNotPending); n != 1 {
		t.Fatalf("%d consumes of one ready approval landed, want exactly 1", n)
	}
	if a := fx.get(t, id); a.State != approvalUsed || a.SessionID != "session-1" {
		t.Fatalf("row after the race: %s %q", a.State, a.SessionID)
	}
}

// Approve, cancel and expire race on one pending row (each valid alone:
// expire runs on a clock past the expiry). Whatever order they land in is
// a serial order of the transition table: at most one terminal move lands,
// and nothing moves a row out of a terminal state.
func TestApprovalConcurrentApproveCancelExpire(t *testing.T) {
	fx := newApprovalFixture(t)
	ctx := context.Background()
	for round := 0; round < 20; round++ {
		t0 := time.Now()
		id, _ := fx.create(t, fx.session("box-1"), t0)
		hash := hashToken(id)
		errs := raceCalls(
			func() error { return fx.approve(id, approvalPending, approvalReady, apRequester, t0) },
			func() error { return fx.st.CancelApproval(ctx, hash, approvalCancelGone, t0) },
			func() error {
				return fx.st.MoveApproval(ctx, hash, []string{approvalPending, approvalReady}, approvalExpired, t0.Add(approvalTTL+time.Second))
			},
		)
		for _, err := range errs {
			if err != nil && !errors.Is(err, errApprovalNotPending) {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		approved, cancelled, expired := errs[0] == nil, errs[1] == nil, errs[2] == nil
		a := fx.get(t, id)
		switch {
		case cancelled && expired:
			t.Fatalf("round %d: both terminal moves landed", round)
		case cancelled && a.State != approvalCancelled, expired && a.State != approvalExpired:
			t.Fatalf("round %d: a terminal move landed but the row is %s (approve landed %v)", round, a.State, approved)
		case !cancelled && !expired && (!approved || a.State != approvalReady):
			t.Fatalf("round %d: only the approve can have landed, row %s approve %v", round, a.State, approved)
		}
		// The approve landed only if it came first: a terminal row is
		// never revived, and the approver is recorded exactly when it did.
		if approved != (a.ApprovedBy == apRequester) {
			t.Fatalf("round %d: approve landed %v but approved_by %q", round, approved, a.ApprovedBy)
		}
		if err := fx.approve(id, approvalPending, approvalReady, apRequester, t0); !errors.Is(err, errApprovalNotPending) {
			t.Fatalf("round %d: approving the %s row again = %v", round, a.State, err)
		}
		if a.State == approvalReady {
			// Clear the instance's cap for the next round.
			if err := fx.st.CancelApproval(ctx, hash, approvalCancelGone, t0); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The requester-wide cap spans apps, whose creations take different name
// locks, so it holds only if the count and the insert are serialized by the
// database transaction itself.
func TestApprovalConcurrentCapAcrossApps(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	var calls []func() error
	for _, app := range []string{"a1", "a2", "a3", "a4", "a5", "a6"} {
		if _, err := fx.st.CreateAppIn(fx.acct, app, apOwner, now); err != nil {
			t.Fatal(err)
		}
		a := fx.session("box-" + app)
		a.App, a.Lifetime = app, mustLife(t, fx.st, fx.acct, app).Lifetime
		calls = append(calls, func() error { _, _, err := fx.st.NewSessionApproval(context.Background(), a, now); return err })
	}
	if n := wins(t, raceCalls(calls...), errApprovalCap); n != approvalCapRequester {
		t.Fatalf("%d concurrent creations across apps landed, want the cap %d", n, approvalCapRequester)
	}
	var live int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM session_approvals WHERE requester = ? AND state = 'pending'`, apRequester).Scan(&live); err != nil || live != approvalCapRequester {
		t.Fatalf("live rows %d (%v), want %d", live, err, approvalCapRequester)
	}
}

func TestApprovalConcurrentCapOneInstance(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	calls := make([]func() error, 6)
	for i := range calls {
		calls[i] = func() error {
			_, _, err := fx.st.NewSessionApproval(context.Background(), fx.session("box-1"), now)
			return err
		}
	}
	if n := wins(t, raceCalls(calls...), errApprovalCap); n != approvalCapInstance {
		t.Fatalf("%d concurrent creations on one instance landed, want %d", n, approvalCapInstance)
	}
}

func TestSettingApprovalConcurrentOneLive(t *testing.T) {
	fx := newApprovalFixture(t)
	now := time.Now()
	calls := make([]func() error, 6)
	for i := range calls {
		a := fx.setting()
		a.Requester = "owner" + strings.Repeat("x", i) + "@example.com"
		calls[i] = func() error { _, _, err := fx.st.NewSessionApproval(context.Background(), a, now); return err }
	}
	if n := wins(t, raceCalls(calls...), errSettingApprovalLive); n != 1 {
		t.Fatalf("%d concurrent settings approvals for one app landed, want 1", n)
	}
}

// A database that held live approvals when the console was claims-off opens
// in claim mode with none live, so the app's trash and purge, whose cancels
// the gate would refuse on a live row, still land (Astra Task 4 R1 P1).
func TestApprovalsEndedWhenClaimModeOpens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	plain, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := plain.EnsureAccount(gateAcct, "acct7", "seven", now); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.CreateAppIn(gateAcct, "blog", apOwner, now); err != nil {
		t.Fatal(err)
	}
	claimAppID(t, plain, gateAcct, "blog", "app-A")
	fx := &approvalFixture{st: plain, acct: gateAcct, lifetime: mustLife(t, plain, gateAcct, "blog").Lifetime, tokenHash: hashToken("cli-bearer")}
	a := fx.session("box-1")
	a.App = "blog"
	s := fx.setting()
	s.App = "blog"
	sess, _ := fx.create(t, a, now)
	set, _ := fx.create(t, s, now)
	ready, _ := fx.create(t, func() SessionApproval { r := a; r.Host = "box-2"; return r }(), now)
	if err := fx.approve(ready, approvalPending, approvalReady, apRequester, now); err != nil {
		t.Fatal(err)
	}
	// A lapsed one too, left live by a console that never swept it.
	lapsed, _ := fx.create(t, func() SessionApproval { r := a; r.Host = "box-3"; return r }(), now.Add(-time.Hour))
	if err := plain.Close(); err != nil {
		t.Fatal(err)
	}

	gated, err := OpenGated(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gated.Close() })
	fx.st = gated
	for _, id := range []string{sess, set, ready} {
		if a := fx.get(t, id); a.State != approvalCancelled || a.CancelReason != approvalCancelClaimMode {
			t.Fatalf("%s row after a claim-mode open: %s/%q", a.Kind, a.State, a.CancelReason)
		}
	}
	if a := fx.get(t, lapsed); a.State != approvalExpired {
		t.Fatalf("lapsed row after a claim-mode open: %s", a.State)
	}
	trash := claimSQLScope{AccountID: gateAcct, App: "blog", AppID: "app-A", Mode: claimModeTrash}
	if err := gated.withClaimSQL(gateCtx(t), []claimSQLScope{trash}, allowAllClaimSQL, func(v *Store) error {
		ok, err := v.TrashClaimAppRow(gateAcct, "blog", "app-A", time.Now())
		if err == nil && !ok {
			err = errors.New("trash changed no row")
		}
		return err
	}); err != nil {
		t.Fatalf("trash in claim mode: %v", err)
	}
	purge := scopeMode(trash, claimModePurge)
	if err := gated.withClaimSQL(gateCtx(t), []claimSQLScope{purge}, allowAllClaimSQL, func(v *Store) error {
		if err := v.BindClaimAppOperation(gateAcct, "blog", "app-A", "purge-1", 9); err != nil {
			return err
		}
		if err := v.MarkClaimAppRetired(gateAcct, "blog", "app-A", time.Now()); err != nil {
			return err
		}
		return v.PurgeClaimAppRow(gateCtx(t), gateAcct, "blog", "app-A", "purge-1")
	}); err != nil {
		t.Fatalf("purge in claim mode: %v", err)
	}
	if n := countWhere(t, gated, "apps", "app = 'blog'"); n != 0 {
		t.Fatal("the purge left the app row")
	}
}

// Every approval the app's lifecycle cancels gets exactly one
// interactive-approval-cancelled activity row from the sweep (§8), saying
// why; approvals that had already ended get none, and a second sweep adds
// nothing.
func TestApprovalLifecycleCancelAudited(t *testing.T) {
	for _, c := range []struct {
		name string
		why  string
		act  func(t *testing.T, fx *approvalFixture)
	}{
		{"Trash", auditCancelAppTrashed, func(t *testing.T, fx *approvalFixture) {
			if err := fx.st.TrashAppRow(fx.acct, "web", time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"Rename", auditCancelAppRenamed, func(t *testing.T, fx *approvalFixture) {
			if err := fx.st.RenameAppIn(fx.acct, "web", "www"); err != nil {
				t.Fatal(err)
			}
		}},
		{"Move", auditCancelAppMoved, func(t *testing.T, fx *approvalFixture) {
			if err := fx.st.MoveApp("web", fx.acct, policyAccount(t, fx.st)); err != nil {
				t.Fatal(err)
			}
		}},
		{"Purge", auditCancelAppRemoved, func(t *testing.T, fx *approvalFixture) {
			if err := fx.st.TrashAppRow(fx.acct, "web", time.Now()); err != nil {
				t.Fatal(err)
			}
			fx.revive(t)
			if err := fx.st.PurgeAppRow(fx.acct, "web"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newApprovalFixture(t)
			ctx := context.Background()
			now := time.Now()
			mustPutPolicy(t, fx.st, fx.lifetime, strictPolicy)
			// Two approvals that ended before the app did.
			denied, _ := fx.create(t, fx.session("box-d"), now)
			fx.force(t, denied, approvalDenied)
			expired, _ := fx.create(t, fx.session("box-e"), now)
			fx.force(t, expired, approvalExpired)
			// Three live ones: pending, ready, and a settings request.
			fx.create(t, fx.session("box-1"), now)
			ready, _ := fx.create(t, fx.session("box-2"), now)
			if err := fx.approve(ready, approvalPending, approvalReady, apRequester, now); err != nil {
				t.Fatal(err)
			}
			fx.create(t, fx.setting(), now)

			c.act(t, fx)
			for i := 0; i < 2; i++ {
				if err := fx.st.AuditEndedApprovals(ctx, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := fx.st.db.Query(`SELECT detail FROM audit WHERE action = ? AND account_id = ?`, auditActionApprovalCancelled, fx.acct)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var details []string
			for rows.Next() {
				var d string
				if err := rows.Scan(&d); err != nil {
					t.Fatal(err)
				}
				details = append(details, d)
			}
			if len(details) != 3 {
				t.Fatalf("%d cancellation rows, want 3: %q", len(details), details)
			}
			for _, d := range details {
				if !strings.HasSuffix(d, c.why) {
					t.Fatalf("row %q does not end with %q", d, c.why)
				}
				if strings.Contains(d, "box-d") || strings.Contains(d, "box-e") {
					t.Fatalf("row %q is for an already-ended approval", d)
				}
			}
		})
	}
}

// expiredRows is the interactive-approval-expired rows of fx's account:
// address and detail.
func expiredRows(t *testing.T, fx *approvalFixture) [][2]string {
	t.Helper()
	rows, err := fx.st.db.Query(`SELECT address, detail FROM audit WHERE action = ? AND account_id = ? ORDER BY id`, auditActionApprovalExpired, fx.acct)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var r [2]string
		if err := rows.Scan(&r[0], &r[1]); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every expiry gets exactly one interactive-approval-expired row (§8),
// whoever expires the row first: the sweep, another approval's creation,
// or the door. The loser's transition is refused and writes nothing; the
// run sweep's audit writes the row once, however often it runs.
func TestApprovalExpiryAuditedOnce(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		expire func(t *testing.T, fx *approvalFixture, id string, now time.Time)
	}{
		{"SweepFirst", func(t *testing.T, fx *approvalFixture, id string, now time.Time) {
			if err := fx.st.SweepInteractive(ctx, now); err != nil {
				t.Fatal(err)
			}
		}},
		{"CreationFirst", func(t *testing.T, fx *approvalFixture, id string, now time.Time) {
			fx.create(t, fx.session("box-later"), now)
		}},
		{"DoorFirst", func(t *testing.T, fx *approvalFixture, id string, now time.Time) {
			if err := fx.st.MoveApproval(ctx, hashToken(id), []string{approvalPending}, approvalExpired, now); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newApprovalFixture(t)
			t0 := time.Now()
			id, _ := fx.create(t, fx.session("box-1"), t0)
			now := t0.Add(approvalTTL + time.Second)
			c.expire(t, fx, id, now)
			if a := fx.get(t, id); a.State != approvalExpired {
				t.Fatalf("approval %s, want expired", a.State)
			}
			// Every other expirer comes after and finds nothing to move.
			if err := fx.st.MoveApproval(ctx, hashToken(id), []string{approvalPending}, approvalExpired, now); !errors.Is(err, errApprovalNotPending) {
				t.Fatalf("the door after: %v, want errApprovalNotPending", err)
			}
			if err := fx.st.SweepInteractive(ctx, now); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := fx.st.AuditEndedApprovals(ctx, now); err != nil {
					t.Fatal(err)
				}
			}
			got := expiredRows(t, fx)
			if len(got) != 1 || got[0] != [2]string{apRequester, fmt.Sprintf(auditSessionExpired, "box-1")} {
				t.Fatalf("expired rows %q, want one for box-1 by %s", got, apRequester)
			}
		})
	}
	// A settings approval has no door: the sweep expires it, and its row
	// names the change.
	t.Run("Setting", func(t *testing.T) {
		fx := newApprovalFixture(t)
		t0 := time.Now()
		fx.create(t, fx.setting(), t0)
		now := t0.Add(approvalTTL + time.Second)
		if err := fx.st.SweepInteractive(ctx, now); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := fx.st.AuditEndedApprovals(ctx, now); err != nil {
				t.Fatal(err)
			}
		}
		off := true
		want := fmt.Sprintf(auditPolicyExpired, policyChangeWords(InteractivePolicyChange{PasskeyOff: &off}), "web")
		if got := expiredRows(t, fx); len(got) != 1 || got[0] != [2]string{apOwner, want} {
			t.Fatalf("expired rows %q, want one %q by %s", got, want, apOwner)
		}
	})
}

// A console restart cancels the session approvals of the other boot; the
// sweep writes one interactive-approval-cancelled row for each, and none for
// settings approvals or rows that had already ended.
func TestApprovalRestartCancelAudited(t *testing.T) {
	fx := newApprovalFixture(t)
	ctx := context.Background()
	now := time.Now()
	mustPutPolicy(t, fx.st, fx.lifetime, strictPolicy)
	old := func(host string) SessionApproval {
		a := fx.session(host)
		a.ConsoleBoot = "boot-old"
		return a
	}
	denied, _ := fx.create(t, old("box-d"), now)
	fx.force(t, denied, approvalDenied)
	fx.create(t, old("box-1"), now)
	ready, _ := fx.create(t, old("box-2"), now)
	if err := fx.approve(ready, approvalPending, approvalReady, apRequester, now); err != nil {
		t.Fatal(err)
	}
	fx.create(t, fx.setting(), now)

	if err := fx.st.CancelOtherBootApprovals(ctx, apBoot, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := fx.st.AuditEndedApprovals(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := fx.st.db.Query(`SELECT detail FROM audit WHERE action = ? AND account_id = ?`, auditActionApprovalCancelled, fx.acct)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		details = append(details, d)
	}
	if len(details) != 2 {
		t.Fatalf("%d cancellation rows, want 2: %q", len(details), details)
	}
	for _, d := range details {
		if !strings.HasSuffix(d, auditCancelConsoleRestarted) || strings.Contains(d, "box-d") {
			t.Fatalf("unexpected row %q", d)
		}
	}
}
