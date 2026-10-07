package hostactors

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/release"
	"testing"
	"time"
)

func TestEnrollmentRefreshRejectsExpiredSupersededAndConsumedEvidence(t *testing.T) {
	ctx := context.Background()
	d, sg, o := fixture(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	doc := []byte(`{"accountId":"123","region":"eu-west-1","instanceId":"i-new"}`)
	sum := sha256.Sum256(doc)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	rec := boxid.Record{V: 1, Box: "new", IdentityDocument: base64.StdEncoding.EncodeToString(doc), IdentitySignature: base64.StdEncoding.EncodeToString(sig)}
	raw, _ := json.Marshal(rec)
	v := boxid.Verifier{Account: "123", Certs: map[string]*x509.Certificate{"eu-west-1": {PublicKey: &key.PublicKey, PublicKeyAlgorithm: x509.RSA}}}
	in := EnrollmentRequest{Reference: "new", Namespace: "platform", Label: "new", Region: "ie", Pool: "default", AWSRegion: "eu-west-1"}
	next := Clone(o.Roster)
	next.Regions = map[string]Region{"ie": {Account: "123", AWSRegion: "eu-west-1", GroupName: "routers", GroupARN: "group-arn", Namespaces: []string{"platform"}, Pools: []string{"default"}}}
	o, err = d.Replace(ctx, sg, o, next)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Invite(ctx, sg, in.Reference, raw); err != nil {
		t.Fatal(err)
	}
	o, first, err := d.BeginEnrollmentAttempt(ctx, sg, o, in, raw, "i-new")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	confirmation := func(a EnrollmentAttempt, at time.Time) MembershipConfirmation {
		c := MembershipConfirmation{PassID: "pass-1", AttemptID: a.AttemptID, ConfirmationID: a.ConfirmationID, EvidenceSHA256: a.EvidenceSHA256, TargetPlacement: "ie", AWSRegion: "eu-west-1", GroupName: "routers", GroupARN: "group-arn", InstanceID: "i-new", Account: "123", AvailabilityZoneRegion: "eu-west-1", LifecycleState: "InService", InstanceState: "running", ObservedAt: at, RequestIDs: []string{"asg", "ec2"}}
		c.Confirmer.Box = "box"
		c.Confirmer.Enrollment = o.Roster.Boxes["box"].Enrollment
		c.Confirmer.Region = "ie"
		return c
	}
	save := func(a EnrollmentAttempt, c MembershipConfirmation) {
		t.Helper()
		wire, _ := json.Marshal(c)
		if err := release.CreateExact(ctx, d.Store, ConfirmationKey(in.Reference, a.AttemptID, a.ConfirmationID), wire); err != nil {
			t.Fatal(err)
		}
	}
	save(first, confirmation(first, now.Add(-2*time.Minute)))
	in.AttemptID = first.AttemptID
	in.ConfirmationID = first.ConfirmationID
	if _, err = d.EnrollAutomatic(ctx, sg, o, v, in, raw, "i-new", now); err == nil {
		t.Fatal("expired evidence admitted")
	}
	staleRoster := o
	o, second, err := d.BeginEnrollmentAttempt(ctx, sg, o, in, raw, "i-new")
	if err != nil {
		t.Fatal(err)
	}
	if first.AttemptID == second.AttemptID || first.ConfirmationID == second.ConfirmationID {
		t.Fatal("immutable identity reused")
	}
	save(second, confirmation(second, now))
	if _, err = d.EnrollAutomatic(ctx, sg, o, v, in, raw, "i-new", now); err == nil {
		t.Fatal("superseded request admitted")
	}
	if _, err = d.EnrollAutomatic(ctx, sg, o, v, in, raw, "i-new", now.Add(-2*time.Minute)); err == nil {
		t.Fatal("superseded IDs admitted while old evidence was still fresh")
	}
	// Even a still-fresh old confirmation cannot win the stale roster CAS.
	if _, err = d.EnrollAutomatic(ctx, sg, staleRoster, v, in, raw, "i-new", now.Add(-2*time.Minute)); err == nil {
		t.Fatal("superseded snapshot admitted")
	}
	in.AttemptID = second.AttemptID
	in.ConfirmationID = second.ConfirmationID
	admitted, err := d.EnrollAutomatic(ctx, sg, o, v, in, raw, "i-new", now)
	if err != nil {
		t.Fatal(err)
	}
	if !admitted.Roster.EnrollmentAttempts[in.Reference].Consumed {
		t.Fatal("attempt not consumed with roster admission")
	}
	if _, err = d.EnrollAutomatic(ctx, sg, admitted, v, in, raw, "i-new", now); err == nil {
		t.Fatal("consumed confirmation replayed")
	}
	if _, _, err = d.Store.Get(ctx, ConfirmationKey(in.Reference, first.AttemptID, first.ConfirmationID)); err != nil {
		t.Fatal("old immutable evidence removed", err)
	}
}
