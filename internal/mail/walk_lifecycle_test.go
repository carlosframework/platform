package mail

import (
	"testing"

	"github.com/carlosframework/platform/internal/dnsrec"
)

// Rotation leaves the OLD key ACTIVE. Adoption swaps a symlink; it does not
// restart processes, so an instance may still be using the old credential
// for minutes after delivery. Killing it at rotation time is an outage.
func TestRotateKeepsTheOldKeyLive(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	first, err := Enable(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	if err != nil {
		t.Fatalf("Enable: %v", err)
	}
	old := first.Provisioned.KeyID

	rec, err := Rotate(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if rec.Provisioned.KeyID == old {
		t.Fatal("Rotate did not mint a new key")
	}
	if rec.Provisioned.PrevKeyID != old {
		t.Fatalf("PrevKeyID = %q, want %q", rec.Provisioned.PrevKeyID, old)
	}
	keys := p.Users[UserName("bag", "seapointish")].Keys
	if _, ok := keys[old]; !ok {
		t.Fatal("the old key was deleted at rotation — instances still using it would fail")
	}
	if !keys[old].Active {
		t.Fatal("the old key was deactivated at rotation")
	}
}

// Finish is the only walk that destroys a credential an app might still be
// using, so it is explicit and separate.
func TestRotateFinishClosesTheWindow(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	Enable(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	rec, _ := Rotate(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	old := rec.Provisioned.PrevKeyID

	done, err := RotateFinish(ctx, s, p, "bag", "seapointish")
	if err != nil {
		t.Fatalf("RotateFinish: %v", err)
	}
	if done.Provisioned.PrevKeyID != "" {
		t.Fatal("PrevKeyID survived the finish")
	}
	if _, ok := p.Users[UserName("bag", "seapointish")].Keys[old]; ok {
		t.Fatal("the old key survived the finish")
	}
}

// The pause is SetKeyActive, and it must be reversible with no policy
// rewrite — a policy rewrite would have to be undone correctly to resume
// and could half-fail into a broken grant.
func TestPauseAndResumeToggleTheKeyNotThePolicy(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	rec, _ := Enable(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	user := UserName("bag", "seapointish")
	policyBefore := p.Users[user].Policy

	paused, err := SetPaused(ctx, s, p, "bag", "seapointish", true, now)
	if err != nil {
		t.Fatalf("SetPaused(true): %v", err)
	}
	if paused.Provisioned.Active {
		t.Fatal("record still says active after a pause")
	}
	if p.Users[user].Keys[rec.Provisioned.KeyID].Active {
		t.Fatal("the key is still active after a pause")
	}
	if p.Users[user].Policy != policyBefore {
		t.Fatal("the pause rewrote the policy — it must only toggle the key")
	}

	resumed, err := SetPaused(ctx, s, p, "bag", "seapointish", false, now)
	if err != nil {
		t.Fatalf("SetPaused(false): %v", err)
	}
	if !resumed.Provisioned.Active || !p.Users[user].Keys[rec.Provisioned.KeyID].Active {
		t.Fatal("resume did not reactivate")
	}
}

// SetPaused must toggle BOTH keys — an app mid-rotation still holds the
// previous credential, so pausing only the current one leaves it sending.
func TestPauseTogglesBothKeysDuringARotationOverlap(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	Enable(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	rec, err := Rotate(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	user := UserName("bag", "seapointish")
	current := rec.Provisioned.KeyID
	prev := rec.Provisioned.PrevKeyID
	if prev == "" {
		t.Fatal("fixture broken: expected a PrevKeyID after Rotate")
	}

	paused, err := SetPaused(ctx, s, p, "bag", "seapointish", true, now)
	if err != nil {
		t.Fatalf("SetPaused(true): %v", err)
	}
	if paused.Provisioned.Active {
		t.Fatal("record still says active after a pause")
	}
	if p.Users[user].Keys[current].Active {
		t.Fatal("the current key is still active after a pause")
	}
	if p.Users[user].Keys[prev].Active {
		t.Fatal("the previous key (mid-rotation overlap) is still active after a pause — it could still be sending")
	}
}

// A standalone credential lives on its OWN IAM user, because the delivered
// user's two key slots are spent on the delivered key and the rotation
// overlap. Sharing would work until the first rotation and then break it.
func TestStandaloneGetsItsOwnUserAndDoesNotDisturbDelivery(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	rec, _ := Enable(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	delivered := rec.Provisioned.KeyID

	creds, err := CreateStandalone(ctx, s, p, testDeployment(), "bag", "seapointish", "laptop", "paul@rslw.com", now)
	if err != nil {
		t.Fatalf("CreateStandalone: %v", err)
	}
	if creds.Password == "" || creds.Username == "" {
		t.Fatalf("standalone creds incomplete: %+v", creds)
	}
	if creds.Host != "email-smtp.eu-west-1.amazonaws.com" || creds.Port != "587" {
		t.Fatalf("standalone coordinates wrong: %+v", creds)
	}
	own := StandaloneUserName("bag", "seapointish", "laptop")
	if _, ok := p.Users[own]; !ok {
		t.Fatal("standalone credential did not get its own IAM user")
	}
	// The delivered user still holds exactly its own key.
	if len(p.Users[UserName("bag", "seapointish")].Keys) != 1 {
		t.Fatal("standalone minting touched the delivered user's key slots")
	}

	if err := RevokeStandalone(ctx, s, p, "bag", "seapointish", "laptop"); err != nil {
		t.Fatalf("RevokeStandalone: %v", err)
	}
	if _, ok := p.Users[own]; ok {
		t.Fatal("revoke left the standalone user behind")
	}
	after, _, _ := Get(ctx, s, "bag", "seapointish")
	if after.Provisioned.KeyID != delivered {
		t.Fatal("revoking a standalone credential disturbed delivery")
	}
}

// CreateStandalone must refuse an invalid name — a credential name is not
// an env prefix, so ValidEnvPrefix must play no part in the guard (F5).
func TestCreateStandaloneRefusesAnInvalidName(t *testing.T) {
	ctx, s, p, _, now := enableFixture(t)
	if _, err := CreateStandalone(ctx, s, p, testDeployment(), "bag", "seapointish",
		"Not Valid!", "paul@rslw.com", now); err == nil {
		t.Fatal("CreateStandalone accepted an invalid name")
	}
}

// Teardown removes the identity only when the LAST app referencing it goes.
// Otherwise one app's teardown revokes a sibling's verified domain.
func TestTeardownKeepsASharedDomainAlive(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	Enable(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)
	// A sibling app joins the same domain.
	if _, _, err := EnsureDomain(ctx, s, p, memWriterForTest(), testDeployment(),
		"bag", "marketing", "seapointish.bag.oncarlos.com", now); err != nil {
		t.Fatalf("sibling EnsureDomain: %v", err)
	}

	if err := Teardown(ctx, s, p, memWriterForTest(), testDeployment(), "bag", "seapointish"); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	if _, ok := p.Identities[identityKey("eu-west-1", "seapointish.bag.oncarlos.com")]; !ok {
		t.Fatal("teardown deleted an identity a sibling app still references")
	}
	dom, _, _ := GetDomain(ctx, s, "bag", "seapointish.bag.oncarlos.com")
	if len(dom.Apps) != 1 || dom.Apps[0] != "marketing" {
		t.Fatalf("apps = %v, want [marketing]", dom.Apps)
	}
}

// Teardown removes the identity and the app's record once it is the LAST
// referrer.
func TestTeardownRemovesTheIdentityWhenTheLastAppGoes(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	Enable(ctx, s, p, pub, testDeployment(), "bag", "seapointish", now)

	if err := Teardown(ctx, s, p, memWriterForTest(), testDeployment(), "bag", "seapointish"); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	if _, ok := p.Identities[identityKey("eu-west-1", "seapointish.bag.oncarlos.com")]; ok {
		t.Fatal("teardown left the identity behind after the last app went")
	}
	if _, ok := p.Users[UserName("bag", "seapointish")]; ok {
		t.Fatal("teardown left the delivered IAM user behind")
	}
	rec, _, err := Get(ctx, s, "bag", "seapointish")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec != nil {
		t.Fatal("teardown left the app's email record behind")
	}
}

func memWriterForTest() dnsrec.Writer { return dnsrec.NewMemWriter() }
