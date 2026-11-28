package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// TestClaimsModeRemovalRevokesAppCredentials (security hunt H4-M1, review
// round 1): with the host claim on, cli_tokens and door_keys are gated
// tables. Removing a member who minted an instance token and a door key
// still succeeds, and both credentials stop working: the app-scoped
// revocations take each app's own SQL permit.
func TestClaimsModeRemovalRevokesAppCredentials(t *testing.T) {
	cx := newClaimCase(t)
	const kim = "kim@keymail.dev"
	if err := cx.st.AddMember(OpsAccountID, kim, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	bearer := mintUserToken(t, cx.st, kim, time.Now())
	status, _, out := rawReq(t, http.MethodPost, cx.ts.URL+"/api/cli/apps/bab/titogo/instance-token", bearer, `{}`)
	if status != http.StatusCreated {
		t.Fatalf("mint instance token = %d %s", status, out)
	}
	var minted struct{ Token string }
	if err := json.Unmarshal([]byte(out), &minted); err != nil || minted.Token == "" {
		t.Fatalf("instance token answer %s: %v", out, err)
	}
	status, _, out = rawReq(t, http.MethodPost, cx.ts.URL+"/api/cli/apps/bab/titogo/door-keys", bearer, `{"label":"router"}`)
	if status != http.StatusCreated {
		t.Fatalf("mint door key = %d %s", status, out)
	}
	cx.form(t, "/a/bab/members/remove", "address", kim)
	if role, err := cx.st.Role(OpsAccountID, kim); err != nil || role != "" {
		t.Fatalf("kim's role after removal = %q, %v; want removed", role, err)
	}
	if _, ok := cx.st.CLIPrincipal(minted.Token, time.Now()); ok {
		t.Error("the removed member's instance token still resolves")
	}
	if keys, _, err := cx.st.DoorKeysLive(OpsAccountID, "titogo"); err != nil || len(keys) != 0 {
		t.Errorf("live door keys after removal = %+v, %v; want none", keys, err)
	}
}

// TestBlockedAppDoesNotHoldBackOtherAppsRevocation (review round 2, Astra
// P1-4 and new finding 1, Fable N2): with the host claim on, a removal
// made by the box-side member tool queues its app revocations for the
// link sync loop. One app under a stuck operation does not hold back
// another: the healthy app's credentials are revoked and its door-key
// record is republished on the same pass, the row stays (backed off) for
// the stuck app, whose credentials go on the first pass after its
// operation clears.
func TestBlockedAppDoesNotHoldBackOtherAppsRevocation(t *testing.T) {
	cx := newClaimCase(t)
	const kim = "kim@keymail.dev"
	if err := cx.st.AddMember(OpsAccountID, kim, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	bearer := mintUserToken(t, cx.st, kim, time.Now())
	instance := map[string]string{}
	for _, app := range []string{"kass", "titogo"} {
		status, _, out := rawReq(t, http.MethodPost, cx.ts.URL+"/api/cli/apps/bab/"+app+"/instance-token", bearer, `{}`)
		if status != http.StatusCreated {
			t.Fatalf("mint %s instance token = %d %s", app, status, out)
		}
		var minted struct{ Token string }
		if err := json.Unmarshal([]byte(out), &minted); err != nil || minted.Token == "" {
			t.Fatalf("%s instance token answer %s: %v", app, out, err)
		}
		instance[app] = minted.Token
	}
	key := mintDoorKey(t, cx.consoleFixture, bearer)
	if !readDoorRecord(t, cx.consoleFixture).Admits(key) {
		t.Fatal("test bug: the minted key is not published")
	}

	// kass sorts first and is held by an operation this console does not own.
	restore := cx.foreign(t, claimAppRef{Account: release.OpsAccount, App: "kass"})
	if err := cx.st.MembershipTransition(cx.st.RemoveMemberWrite(OpsAccountID, kim)); err != nil {
		t.Fatal(err)
	}
	err := cx.srv.linkSyncPass(context.Background())
	if err == nil || !strings.Contains(err.Error(), "kass") || strings.Contains(err.Error(), "titogo") {
		t.Fatalf("first pass = %v; want only kass's row failing", err)
	}
	if _, ok := cx.st.CLIPrincipal(instance["titogo"], time.Now()); ok {
		t.Error("titogo's instance token still resolves while kass is blocked")
	}
	if keys, _, err := cx.st.DoorKeysLive(OpsAccountID, "titogo"); err != nil || len(keys) != 0 {
		t.Errorf("titogo's live door keys = %+v, %v; want none", keys, err)
	}
	if readDoorRecord(t, cx.consoleFixture).Admits(key) {
		t.Error("titogo's door-key record still admits the removed member's key while kass is blocked")
	}
	if _, ok := cx.st.CLIPrincipal(instance["kass"], time.Now()); !ok {
		t.Fatal("test bug: kass's token was revoked through a stuck operation")
	}
	if rows, err := cx.st.pendingMemberRevocations(context.Background(), 0); err != nil || len(rows) != 1 || rows[0].NextAt <= time.Now().Unix() {
		t.Fatalf("queue after the first pass = %+v, %v; want the row kept, backed off", rows, err)
	}

	restore()
	// As if the row's backoff had elapsed.
	if _, err := cx.st.db.Exec(`UPDATE member_revocations SET next_at = 0`); err != nil {
		t.Fatal(err)
	}
	if err := cx.srv.linkSyncPass(context.Background()); err != nil {
		t.Fatalf("pass after kass's operation cleared: %v", err)
	}
	if _, ok := cx.st.CLIPrincipal(instance["kass"], time.Now()); ok {
		t.Error("kass's instance token still resolves after its operation cleared")
	}
	if rows, err := cx.st.pendingMemberRevocations(context.Background(), 0); err != nil || len(rows) != 0 {
		t.Errorf("queue after the second pass = %+v, %v; want empty", rows, err)
	}
}
