package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/doorkey"
	"github.com/carlosframework/platform/internal/svcrole"
)

// TestRemoveMemberRevokesEveryKindTheyMinted (security hunt H4-M1): every
// credential kind revokeMemberCredentialsTx lists, minted by the removed
// member, is refused once the removal commits; the same kinds minted by
// the owner, and the member's credentials in another account, are not.
func TestRemoveMemberRevokesEveryKindTheyMinted(t *testing.T) {
	fx := newConsoleFixture(t)
	st := fx.st
	now := time.Now()
	const alice, paul = "alice@keymail.dev", "paul@keymail.dev"
	if _, err := st.CreateAppIn(OpsAccountID, "titogo", paul, now); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMember(OpsAccountID, alice, RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(42, "bbw", "other", alice, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAppIn(42, "elsewhere", alice, now); err != nil {
		t.Fatal(err)
	}

	type minted struct{ instance, service, link, linkID, door, invite string }
	mint := func(who, tag string, accountID int64, app string) minted {
		t.Helper()
		var m minted
		var err error
		if m.instance, err = st.NewAppToken(accountID, app, who, "inst-"+tag, now); err != nil {
			t.Fatal(err)
		}
		if m.service, err = st.NewServicePrincipal(accountID, "svc-"+tag, app, svcrole.Publish, who, now); err != nil {
			t.Fatal(err)
		}
		tx, err := st.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if m.link, err = randomToken(); err != nil {
			t.Fatal(err)
		}
		if m.linkID, err = mintLinkTx(tx, st.linkIDSource(), accountID, "home-"+tag, who, "", m.link, now); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		m.door = tag + strings.Repeat("0", 16-len(tag))
		if _, err := st.DoorKeyInsert(accountID, app, doorkey.Entry{ID: m.door, SHA256: strings.Repeat("a", 64)}, who); err != nil {
			t.Fatal(err)
		}
		if m.invite, err = st.CreateInvite(accountID, tag+"-invitee@example.com", who, now); err != nil {
			t.Fatal(err)
		}
		return m
	}
	gone := mint(alice, "a", OpsAccountID, "titogo")
	kept := mint(paul, "b", OpsAccountID, "titogo")
	elsewhere := mint(alice, "c", 42, "elsewhere")
	_, revBefore, err := st.DoorKeysLive(OpsAccountID, "titogo")
	if err != nil {
		t.Fatal(err)
	}

	if err := st.RemoveMember(OpsAccountID, alice); err != nil {
		t.Fatal(err)
	}

	check := func(label string, m minted, accountID int64, app string, wantLive bool) {
		t.Helper()
		for kind, tok := range map[string]string{"instance token": m.instance, "service credential": m.service, "link credential": m.link} {
			if _, ok := st.CLIPrincipal(tok, now); ok != wantLive {
				t.Errorf("%s: %s resolves = %v, want %v", label, kind, ok, wantLive)
			}
		}
		l, err := st.LinkByID(m.linkID)
		if err != nil || l == nil {
			t.Fatalf("%s: link %s: %+v %v", label, m.linkID, l, err)
		}
		if l.RevokedAt.IsZero() != wantLive {
			t.Errorf("%s: link revoked at %v, want live %v", label, l.RevokedAt, wantLive)
		}
		keys, _, err := st.DoorKeysLive(accountID, app)
		if err != nil {
			t.Fatal(err)
		}
		live := false
		for _, k := range keys {
			live = live || k.ID == m.door
		}
		if live != wantLive {
			t.Errorf("%s: door key %s live = %v, want %v", label, m.door, live, wantLive)
		}
		if _, ok := st.PendingInviteAddress(m.invite, now); ok != wantLive {
			t.Errorf("%s: invite pending = %v, want %v", label, ok, wantLive)
		}
	}
	check("removed member", gone, OpsAccountID, "titogo", false)
	check("owner", kept, OpsAccountID, "titogo", true)
	check("removed member's other account", elsewhere, 42, "elsewhere", true)
	if _, revAfter, err := st.DoorKeysLive(OpsAccountID, "titogo"); err != nil || revAfter <= revBefore {
		t.Errorf("door-key revision %d -> %d (%v); a revoke must bump it so the record is re-signed", revBefore, revAfter, err)
	}
}

// TestDoorKeyMinterBackfilledFromAudit: a key minted before created_by
// existed takes its minter from the mint's audit row, so removing that
// member revokes it too.
func TestDoorKeyMinterBackfilledFromAudit(t *testing.T) {
	fx := newConsoleFixture(t)
	st := fx.st
	now := time.Now()
	if _, err := st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef"
	if _, err := st.DoorKeyInsert(OpsAccountID, "titogo", doorkey.Entry{ID: id, SHA256: strings.Repeat("a", 64)}, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordEvent(OpsAccountID, "titogo", "alice@keymail.dev", "door-key", "minted door key "+id+" for titogo (cli)", now); err != nil {
		t.Fatal(err)
	}
	if err := st.migrateDoorKeys(); err != nil {
		t.Fatal(err)
	}
	var by string
	if err := st.db.QueryRow(`SELECT created_by FROM door_keys WHERE id = ?`, id).Scan(&by); err != nil || by != "alice@keymail.dev" {
		t.Fatalf("created_by = %q, %v; want the audit row's minter", by, err)
	}
	if err := st.RemoveMember(OpsAccountID, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if keys, _, err := st.DoorKeysLive(OpsAccountID, "titogo"); err != nil || len(keys) != 0 {
		t.Fatalf("live keys after removing their minter = %+v, %v; want none", keys, err)
	}
}

// pausedBody is a request body whose first Read runs pause before any
// byte is returned: the handler has passed its membership gate and is
// waiting on the body when pause runs.
type pausedBody struct {
	pause func()
	body  *strings.Reader
	once  bool
}

func (p *pausedBody) Read(b []byte) (int, error) {
	if !p.once {
		p.once = true
		p.pause()
	}
	return p.body.Read(b)
}

// TestMintInFlightDuringRemovalLandsNothing (security hunt H4-M1, review
// round 1): a member's instance-token and door-key mints that passed the
// membership gate, then waited on their body while the member was
// removed, write no credential. The insert re-reads membership itself.
func TestMintInFlightDuringRemovalLandsNothing(t *testing.T) {
	for _, door := range []string{"instance-token", "door-keys"} {
		t.Run(door, func(t *testing.T) {
			fx, member := instanceFixture(t, "code-mint-race-"+door)
			removed := false
			body := &pausedBody{body: strings.NewReader(`{"label":"race"}`), pause: func() {
				if err := fx.st.RemoveMember(OpsAccountID, "alice@keymail.dev"); err != nil {
					t.Error(err)
				}
				removed = true
			}}
			req := httptest.NewRequest(http.MethodPost, "/api/cli/apps/bab/titogo/"+door, body)
			req.Header.Set("Authorization", "Bearer "+member)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			fx.srv.ServeHTTP(rec, req)
			if !removed {
				t.Fatalf("the handler answered %d %s before reading the body; the race was not staged", rec.Code, rec.Body)
			}
			if rec.Code == http.StatusCreated {
				t.Fatalf("mint after removal = %d %s, want refusal", rec.Code, rec.Body)
			}
			var n int
			q := `SELECT COUNT(*) FROM cli_tokens WHERE kind = 'app' AND address = ? AND revoked_at = 0`
			if door == "door-keys" {
				q = `SELECT COUNT(*) FROM door_keys WHERE created_by = ? AND revoked_at = 0`
			}
			if err := fx.st.db.QueryRow(q, "alice@keymail.dev").Scan(&n); err != nil || n != 0 {
				t.Fatalf("live credentials minted by the removed member = %d (%v), want 0", n, err)
			}
		})
	}
}

// mustMember makes address a member of accountID unless it already holds a
// role there: credential mints re-read the minter's membership (H4-M1), so
// a store-level test that mints as an address must make it a member.
func mustMember(t *testing.T, s *Store, accountID int64, address string) {
	t.Helper()
	if role, err := s.Role(accountID, address); err != nil {
		t.Fatal(err)
	} else if role != "" {
		return
	}
	if err := s.AddMember(accountID, address, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// TestRemoveMemberRevokesUnattributedDoorKeys (review round 1): a key with
// no recorded minter (an empty created_by) fails safe: removing any member of
// its account revokes it. Another account's unattributed key stays.
func TestRemoveMemberRevokesUnattributedDoorKeys(t *testing.T) {
	fx := newConsoleFixture(t)
	st := fx.st
	now := time.Now()
	if _, err := st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(42, "bbw", "other", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAppIn(42, "elsewhere", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	for _, k := range []struct {
		acct int64
		app  string
		id   string
	}{{OpsAccountID, "titogo", "aaaaaaaaaaaaaaaa"}, {42, "elsewhere", "bbbbbbbbbbbbbbbb"}} {
		if _, err := st.DoorKeyInsert(k.acct, k.app, doorkey.Entry{ID: k.id, SHA256: strings.Repeat("a", 64)}, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RemoveMember(OpsAccountID, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if keys, _, err := st.DoorKeysLive(OpsAccountID, "titogo"); err != nil || len(keys) != 0 {
		t.Errorf("the account's unattributed key after a removal = %+v, %v; want revoked", keys, err)
	}
	if keys, _, err := st.DoorKeysLive(42, "elsewhere"); err != nil || len(keys) != 1 {
		t.Errorf("another account's unattributed key = %+v, %v; want it live", keys, err)
	}
}

// TestRemovalDoorKeyPublicationIsDurable (review round 1): a removal that
// publishes nothing itself (the box-side member tool, or a browser
// removal whose publish failed) leaves a queue row, and the link sync
// pass republishes the record and clears the row.
func TestRemovalDoorKeyPublicationIsDurable(t *testing.T) {
	fx, member := instanceFixture(t, "code-revoke-durable")
	key := mintDoorKey(t, fx, member)
	if !readDoorRecord(t, fx).Admits(key) {
		t.Fatal("test bug: the minted key is not published")
	}
	if err := fx.st.MembershipTransition(fx.st.RemoveMemberWrite(OpsAccountID, "alice@keymail.dev")); err != nil {
		t.Fatal(err)
	}
	if rows, err := fx.st.pendingMemberRevocations(context.Background(), 0); err != nil || len(rows) != 1 {
		t.Fatalf("queued follow-ups = %+v, %v; want one", rows, err)
	}
	if !readDoorRecord(t, fx).Admits(key) {
		t.Fatal("test bug: the record changed with no publish")
	}
	if err := fx.srv.linkSyncPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readDoorRecord(t, fx).Admits(key) {
		t.Error("the link sync pass did not republish the record without the removed member's key")
	}
	if rows, err := fx.st.pendingMemberRevocations(context.Background(), 0); err != nil || len(rows) != 0 {
		t.Errorf("queued follow-ups after the drain = %+v, %v; want none", rows, err)
	}
}

// TestDemotedOwnersServiceLosesOwnerDoors (review round 1, Fable P2-3): a
// service credential is held to its minter's current role at every owner
// gate. Minted by an owner it passes; once that owner steps down to
// member, it meets the owner gate's 403.
func TestDemotedOwnersServiceLosesOwnerDoors(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	svc, err := fx.st.NewServicePrincipal(OpsAccountID, "ci", "titogo", svcrole.Publish, "alice@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	detach := domainsURL(fx, "bab", "titogo") + "/nothing.example.com"
	if code, _, out := rawReq(t, http.MethodDelete, detach, svc, ""); code != http.StatusOK {
		t.Fatalf("owner-minted service at an owner door = %d %s, want 200", code, out)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if code, _, out := rawReq(t, http.MethodDelete, detach, svc, ""); code != http.StatusForbidden {
		t.Fatalf("a demoted owner's service at an owner door = %d %s, want 403", code, out)
	}
}

// TestServiceMintInFlightDuringRemovalLandsNothing (review round 2, Astra
// P1-1 / Fable N1): an owner's `carlos services create` that passed the
// owner gate, then waited on its body while the owner was removed (or
// stepped down to member), writes no credential. The insert re-reads the
// minter's role in its own transaction.
func TestServiceMintInFlightDuringRemovalLandsNothing(t *testing.T) {
	for _, change := range []string{"removed", "demoted"} {
		t.Run(change, func(t *testing.T) {
			fx, _ := instanceFixture(t, "code-svc-race-"+change)
			const alice = "alice@keymail.dev"
			if err := fx.st.AddMember(OpsAccountID, alice, RoleOwner, time.Now()); err != nil {
				t.Fatal(err)
			}
			bearer := mintUserToken(t, fx.st, alice, time.Now())
			changed := false
			body := &pausedBody{body: strings.NewReader(`{"name":"ci","role":"publish","app":"titogo"}`), pause: func() {
				var err error
				if change == "removed" {
					err = fx.st.RemoveMember(OpsAccountID, alice)
				} else {
					err = fx.st.AddMember(OpsAccountID, alice, RoleMember, time.Now())
				}
				if err != nil {
					t.Error(err)
				}
				changed = true
			}}
			req := httptest.NewRequest(http.MethodPost, "/api/cli/services/bab", body)
			req.Header.Set("Authorization", "Bearer "+bearer)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			fx.srv.ServeHTTP(rec, req)
			if !changed {
				t.Fatalf("the handler answered %d %s before reading the body; the race was not staged", rec.Code, rec.Body)
			}
			if rec.Code == http.StatusCreated {
				t.Fatalf("service mint after the minter was %s = %d %s, want refusal", change, rec.Code, rec.Body)
			}
			var n int
			if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM cli_tokens WHERE kind = 'service' AND address = ? AND revoked_at = 0`,
				alice).Scan(&n); err != nil || n != 0 {
				t.Fatalf("live service credentials minted by the %s owner = %d (%v), want 0", change, n, err)
			}
		})
	}
}

// TestRemovalPublicationWaitsForASigningKey (review round 2, Astra new
// finding 4): a console with no signing key cannot republish the door-key
// record, so the queued row stays and the pass says so; once the key is
// back, the first pass after the row's backoff publishes and clears it. A
// row queued past memberRevocationOverdue is reported as overdue.
func TestRemovalPublicationWaitsForASigningKey(t *testing.T) {
	fx, member := instanceFixture(t, "code-revoke-nokey")
	key := mintDoorKey(t, fx, member)
	if err := fx.st.MembershipTransition(fx.st.RemoveMemberWrite(OpsAccountID, "alice@keymail.dev")); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.Exec(`UPDATE member_revocations SET created_at = ?`, time.Now().Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	signing := fx.srv.cfg.Key
	fx.srv.cfg.Key = nil
	err := fx.srv.linkSyncPass(context.Background())
	if err == nil || !strings.Contains(err.Error(), "overdue") {
		t.Fatalf("pass with no signing key = %v; want the row reported, overdue", err)
	}
	if rows, err := fx.st.pendingMemberRevocations(context.Background(), 0); err != nil || len(rows) != 1 {
		t.Fatalf("queue after a pass that could not publish = %+v, %v; want the row kept", rows, err)
	}
	fx.srv.cfg.Key = signing
	if err := fx.srv.linkSyncPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !readDoorRecord(t, fx).Admits(key) {
		t.Fatal("a pass inside the row's backoff published; want it to wait")
	}
	if _, err := fx.st.db.Exec(`UPDATE member_revocations SET next_at = 0`); err != nil { // the backoff elapses
		t.Fatal(err)
	}
	if err := fx.srv.linkSyncPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readDoorRecord(t, fx).Admits(key) {
		t.Error("the record still admits the removed member's key once the key is back")
	}
	if rows, err := fx.st.pendingMemberRevocations(context.Background(), 0); err != nil || len(rows) != 0 {
		t.Errorf("queue after publishing = %+v, %v; want empty", rows, err)
	}
}

// TestRemovingAPlatformOwnerEndsTheirCustomerCredentials (review round 3,
// Astra P1 / Fable P2): removing an owner of a platform account ends the
// per-customer credentials they minted in person and every one their own
// platform credential minted, in the removal's transaction. Another
// owner's platform credential, and what it minted, go on working.
func TestRemovingAPlatformOwnerEndsTheirCustomerCredentials(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	const alice = "alice@example.com"
	if err := fx.st.AddMember(p.ID, alice, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	person := cliToken(t, fx, alice, "code-platform-owner-removal")
	status, out := postJSON(t, servicesURL(fx, p.Sqid), map[string]any{"name": "alice-cms", "role": "platform"}, person)
	if status != http.StatusCreated {
		t.Fatalf("alice's platform credential = %d %v, want 201", status, out)
	}
	aliceCMS, _ := out["token"].(string)
	if _, err := fx.st.CreateAppIn(cust.ID, "site", "service:"+p.Sqid+"/cms", time.Now()); err != nil {
		t.Fatal(err)
	}
	publish := map[string]any{"role": "publish"}
	deploy := map[string]any{"role": "deploy", "app": "site", "rungs": []string{"edge"}}
	gone := map[string]string{
		"alice's platform credential":         aliceCMS,
		"its publish mint":                    tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, aliceCMS, publish)),
		"its deploy mint":                     tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, aliceCMS, deploy)),
		"the publish credential alice minted": tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, person, publish)),
	}
	kept := map[string]string{
		"the other owner's platform credential": tok,
		"its mint":                              tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok, publish)),
	}

	if err := fx.st.RemoveMember(p.ID, alice); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for what, raw := range gone {
		if pr, ok := fx.st.CLIPrincipal(raw, now); ok {
			t.Errorf("after alice's removal, %s resolves to %+v", what, pr)
		}
	}
	for what, raw := range kept {
		if _, ok := fx.st.CLIPrincipal(raw, now); !ok {
			t.Errorf("after alice's removal, %s no longer resolves", what)
		}
	}
}

// TestDemotingAPlatformOwnerEndsTheirCustomerCredentials (review round 4):
// an owner of a platform account who stops being an owner, by a transfer
// or a role change, loses the per-customer credentials they minted in
// person and every one their platform credential minted, in the demotion's
// own transaction, as removal does: a per-customer Publish credential is an
// owner of its customer, so leaving them live keeps owner reach after the
// demotion. Their platform credential itself stays (it mints nothing while
// its minter is a member), and another owner's go on working. A re-role
// that leaves an owner an owner ends nothing.
func TestDemotingAPlatformOwnerEndsTheirCustomerCredentials(t *testing.T) {
	const alice, bob = "alice@example.com", "bob@example.com"
	for _, path := range []struct {
		name   string
		demote func(st *Store, platformID int64) error
	}{
		{"transfer", func(st *Store, platformID int64) error {
			if err := st.AddMember(platformID, bob, RoleMember, time.Now()); err != nil {
				return err
			}
			return st.TransferOwnership(platformID, alice, bob, time.Now())
		}},
		{"role change", func(st *Store, platformID int64) error {
			return st.AddMember(platformID, alice, RoleMember, time.Now())
		}},
		{"box member tool", func(st *Store, platformID int64) error {
			return st.MembershipTransition(AddMemberWrite(platformID, alice, RoleMember, time.Now()))
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			fx, p, tok, cust := customerWorld(t, "free")
			if err := fx.st.AddMember(p.ID, alice, RoleOwner, time.Now()); err != nil {
				t.Fatal(err)
			}
			person := cliToken(t, fx, alice, "code-platform-owner-demotion")
			status, out := postJSON(t, servicesURL(fx, p.Sqid), map[string]any{"name": "alice-cms", "role": "platform"}, person)
			if status != http.StatusCreated {
				t.Fatalf("alice's platform credential = %d %v, want 201", status, out)
			}
			aliceCMS, _ := out["token"].(string)
			if _, err := fx.st.CreateAppIn(cust.ID, "site", "service:"+p.Sqid+"/cms", time.Now()); err != nil {
				t.Fatal(err)
			}
			publish := map[string]any{"role": "publish"}
			deploy := map[string]any{"role": "deploy", "app": "site", "rungs": []string{"edge"}}
			gone := map[string]string{
				"its publish mint":                    tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, aliceCMS, publish)),
				"its deploy mint":                     tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, aliceCMS, deploy)),
				"the publish credential alice minted": tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, person, publish)),
			}
			kept := map[string]string{
				"alice's platform credential":           aliceCMS,
				"the other owner's platform credential": tok,
				"its mint":                              tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok, publish)),
			}

			// Re-affirming an owner is not a demotion.
			if err := fx.st.AddMember(p.ID, alice, RoleOwner, time.Now()); err != nil {
				t.Fatal(err)
			}
			for what, raw := range gone {
				if _, ok := fx.st.CLIPrincipal(raw, time.Now()); !ok {
					t.Fatalf("re-adding alice as an owner ended %s", what)
				}
			}

			if err := path.demote(fx.st, p.ID); err != nil {
				t.Fatal(err)
			}
			if role, err := fx.st.Role(p.ID, alice); err != nil || role != RoleMember {
				t.Fatalf("alice's role after the %s = %q %v, want member", path.name, role, err)
			}
			now := time.Now()
			for what, raw := range gone {
				if pr, ok := fx.st.CLIPrincipal(raw, now); ok {
					t.Errorf("after alice's %s, %s resolves to %+v", path.name, what, pr)
				}
			}
			for what, raw := range kept {
				if _, ok := fx.st.CLIPrincipal(raw, now); !ok {
					t.Errorf("after alice's %s, %s no longer resolves", path.name, what)
				}
			}
		})
	}
}

// TestRemovingAPlatformOwnerUnderTheGateEndsTheirCustomerCredentials is
// the same removal with the host claim's SQL gate armed: a per-customer
// credential, app-bound or not, is revoked with no permit, so the removal
// ends it in its own transaction rather than leaving it to a queue.
func TestRemovingAPlatformOwnerUnderTheGateEndsTheirCustomerCredentials(t *testing.T) {
	s, _, _ := sqlIngestFixture(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	grantPlatform(t, s, p)
	if _, err := s.db.ExecContext(ctx, `UPDATE accounts SET platform = 'bcd', platform_ref = 'census' WHERE id = ?`, gateAcct); err != nil {
		t.Fatal(err)
	}
	const alice = "alice@example.com"
	if err := s.AddMember(p, alice, RoleOwner, platformNow); err != nil {
		t.Fatal(err)
	}
	platformTok, err := s.NewServicePrincipal(p, "alice-cms", "", svcrole.Platform, alice, platformNow)
	if err != nil {
		t.Fatal(err)
	}
	minter, ok := s.CLIPrincipal(platformTok, time.Now())
	if !ok {
		t.Fatal("platform credential does not resolve")
	}
	now := time.Now()
	viaService, _, err := s.NewPlatformCustomerCredential(ctx, PlatformCredentialRequest{CustomerID: gateAcct, PlatformAccountID: p,
		Generation: minter.PlatformGeneration, Minter: minter, MinterTokenHash: hashToken(platformTok), Name: "alice-cms",
		MintedBy: "service:bcd/alice-cms", Role: svcrole.Deploy, App: "blog", Rungs: []string{"edge"}}, now)
	if err != nil {
		t.Fatalf("gated mint by the platform credential: %v", err)
	}
	inPerson, _, err := s.NewPlatformCustomerCredential(ctx, PlatformCredentialRequest{CustomerID: gateAcct, PlatformAccountID: p,
		Generation: minter.PlatformGeneration, Minter: Principal{Kind: PrincipalUser, Address: alice}, Name: alice,
		MintedBy: alice, Role: svcrole.Publish}, now)
	if err != nil {
		t.Fatalf("gated mint in person: %v", err)
	}

	if err := s.RemoveMember(p, alice); err != nil {
		t.Fatalf("RemoveMember under the gate = %v", err)
	}
	for what, raw := range map[string]string{"platform credential": platformTok, "its deploy mint": viaService, "alice's own mint": inPerson} {
		if tokenRevokedAt(t, s, hashToken(raw)) == 0 {
			t.Errorf("%s not revoked by the removal", what)
		}
		if pr, ok := s.CLIPrincipal(raw, time.Now()); ok {
			t.Errorf("%s resolves to %+v after the removal", what, pr)
		}
	}
}
