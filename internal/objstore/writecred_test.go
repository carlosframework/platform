package objstore

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestValidWritePrefix(t *testing.T) {
	ok := []string{
		"recordings/",
		"recordings/2026/",
		"a/",
		"Live_Streams-1.0/raw/",
		strings.Repeat("a", 199) + "/",
	}
	for _, p := range ok {
		if err := ValidWritePrefix(p); err != nil {
			t.Errorf("ValidWritePrefix(%q) = %v, want nil", p, err)
		}
	}
	bad := []string{
		"",                             // the whole store
		"/",                            // the whole store again
		"recordings",                   // would also match recordings-private/
		"/recordings/",                 // leading slash
		"recordings//",                 // empty segment
		"./recordings/",                // dot segment
		"recordings/../",               // dot-dot segment
		"rec*/",                        // IAM wildcard
		"rec?/",                        // IAM wildcard
		"${aws:username}/",             // policy variable
		"rec ordings/",                 // space
		"récordings/",                  // non-ASCII
		"rec\"/",                       // JSON-breaking
		"derived/",                     // media conversion's outputs
		"derived/x/",                   // under them
		strings.Repeat("a", 200) + "/", // 201 bytes
	}
	for _, p := range bad {
		if err := ValidWritePrefix(p); err == nil {
			t.Errorf("ValidWritePrefix(%q) = nil, want a refusal", p)
		} else if !errors.Is(err, ErrBadWritePrefix) {
			t.Errorf("ValidWritePrefix(%q) = %v, want ErrBadWritePrefix", p, err)
		}
	}
}

func TestValidWriteTTL(t *testing.T) {
	for _, d := range []time.Duration{15 * time.Minute, 4 * time.Hour, 24 * time.Hour} {
		if err := ValidWriteTTL(d); err != nil {
			t.Errorf("ValidWriteTTL(%v) = %v, want nil", d, err)
		}
	}
	for _, d := range []time.Duration{0, -time.Hour, 15*time.Minute - time.Second, 24*time.Hour + time.Second, 36 * time.Hour} {
		if err := ValidWriteTTL(d); !errors.Is(err, ErrBadWriteTTL) {
			t.Errorf("ValidWriteTTL(%v) = %v, want ErrBadWriteTTL", d, err)
		}
	}
	// Whole seconds only: STS takes DurationSeconds.
	if err := ValidWriteTTL(time.Hour + time.Millisecond); !errors.Is(err, ErrBadWriteTTL) {
		t.Errorf("ValidWriteTTL(1h1ms) = %v, want ErrBadWriteTTL", err)
	}
}

// The two renderings of one scope, byte for byte. AWS's denies every
// action but the three writes with NotAction (Paul's option 1, 2026-11-25);
// MinIO's, which its STS takes, names the object action families instead
// and never says NotAction. Everything else is the same statements.
func TestWriteSessionPolicyShapes(t *testing.T) {
	scope := WriteScope{Bucket: "carlos-store-bab-titogo", Prefix: "recordings/"}
	r := "arn:aws:s3:::carlos-store-bab-titogo/recordings/*"
	w := `["s3:PutObject","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"]`
	allow := `{"Effect":"Allow","Action":` + w + `,"Resource":"` + r + `"},`
	outside := `{"Effect":"Deny","Action":["s3:*"],"NotResource":"` + r + `"},`
	tagged := `{"Effect":"Deny","Action":["s3:PutObject"],"Resource":"arn:aws:s3:::*","Condition":{"Null":{"s3:RequestObjectTagKeys":"false"}}}]}`
	head := `{"Version":"2012-10-17","Statement":[`

	aws := awsWriteSessionPolicy(scope)
	if want := head + allow + `{"Effect":"Deny","NotAction":` + w + `,"Resource":"*"},` + outside + tagged; aws != want {
		t.Fatalf("awsWriteSessionPolicy =\n%s\nwant\n%s", aws, want)
	}
	minio := minioWriteSessionPolicy(scope)
	denies, _ := json.Marshal(minioObjectDenies)
	if want := head + allow + `{"Effect":"Deny","Action":` + string(denies) + `,"Resource":"arn:aws:s3:::*"},` + outside + tagged; minio != want {
		t.Fatalf("minioWriteSessionPolicy =\n%s\nwant\n%s", minio, want)
	}
	if strings.Contains(minio, "NotAction") {
		t.Fatal("MinIO's session policy uses NotAction, which MinIO's STS refuses")
	}
}

// The longest prefix and bucket still fit STS's 2,048-character limit, in
// both renderings.
func TestWriteSessionPolicyFitsSTSLimit(t *testing.T) {
	scope := WriteScope{Bucket: strings.Repeat("b", 63), Prefix: strings.Repeat("a", 199) + "/"}
	for name, doc := range map[string]string{"aws": awsWriteSessionPolicy(scope), "minio": minioWriteSessionPolicy(scope)} {
		if n := len(doc); n > 2048 {
			t.Fatalf("longest %s session policy is %d bytes, over STS's 2,048", name, n)
		}
	}
}

func TestWriterName(t *testing.T) {
	for store, want := range map[string]string{
		UserNameIn("bab", "titogo", ""):     "carlos-w-bab-titogo",
		UserNameIn("bab", "titogo", "live"): "carlos-w-bab-titogo-live",
	} {
		if got := WriterName(store); got != want {
			t.Errorf("WriterName(%q) = %q, want %q", store, got, want)
		}
		if len(WriterName(store)) >= len(store) {
			t.Errorf("writer name %q is not shorter than its store user %q", WriterName(store), store)
		}
	}
}

// The writer's policy, byte for byte at its plainest, then with the
// storage-grace Deny and a revocation appended.
func TestWriterPolicyShape(t *testing.T) {
	arn := "arn:aws:s3:::carlos-store-bab-titogo"
	o := arn + "/*"
	base := `{"Version":"2012-10-17","Statement":[` +
		`{"Effect":"Allow","Action":["s3:PutObject","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],"Resource":"` + o + `"},` +
		`{"Effect":"Allow","Action":["sts:GetFederationToken"],"Resource":"*"},` +
		`{"Effect":"Deny","Action":["s3:PutObjectTagging","s3:DeleteObjectTagging","s3:PutObjectVersionTagging","s3:DeleteObjectVersionTagging"],"Resource":"` + o + `"},` +
		`{"Effect":"Deny","Action":["s3:PutObject"],"Resource":"` + o + `","Condition":{"ForAnyValue:StringEquals":{"s3:RequestObjectTagKeys":["carlos-scan","carlos-scan-version","carlos-scan-at"]}}},` +
		`{"Effect":"Deny","Action":["s3:DeleteObjectVersion","s3:PutObjectRetention","s3:PutObjectLegalHold","s3:BypassGovernanceRetention"],"Resource":"` + o + `"}`
	wc := &WriteCredentials{At: time.Now(), By: "m@example.com"}
	if got, want := writerPolicyJSON(arn, DenyNone, wc), base+`]}`; got != want {
		t.Fatalf("writer policy =\n%s\nwant\n%s", got, want)
	}
	rb := time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC)
	wc.RevokedBefore = &rb
	want := base + `,{"Effect":"Deny","Action":["s3:PutObject"],"Resource":"` + o + `"}` +
		`,{"Effect":"Deny","Action":["*"],"Resource":"*","Condition":{"DateLessThan":{"aws:TokenIssueTime":"2026-11-25T11:00:00Z"}}}]}`
	if got := writerPolicyJSON(arn, DenyWrites, wc); got != want {
		t.Fatalf("denied and revoked writer policy =\n%s\nwant\n%s", got, want)
	}
	// It names the store's one bucket and nothing else in S3, and grants
	// no read, list or delete at all.
	for _, banned := range []string{"s3:GetObject", "s3:ListBucket", `"s3:DeleteObject"`, "s3:*", "s3:PutBucket", "s3:PutObjectAcl"} {
		if strings.Contains(want, banned) {
			t.Fatalf("writer policy mentions %s: %s", banned, want)
		}
	}
}

// IAM caps a user's inline policies at 2,048 characters together. The
// writer has one, and at its largest it must still fit, or PutUserPolicy
// fails exactly when a revocation or the storage-grace Deny matters.
func TestWriterPolicyFitsIAMLimit(t *testing.T) {
	rb := time.Now()
	doc := writerPolicyJSON("arn:aws:s3:::"+strings.Repeat("b", 63), DenyWrites, &WriteCredentials{RevokedBefore: &rb})
	if len(doc) > 2048 {
		t.Fatalf("largest writer policy is %d characters, over IAM's 2,048", len(doc))
	}
}

// writeFixture is a provisioned store, bab/titogo, on the in-memory
// provisioner.
func writeFixture(t *testing.T) (release.Store, *MemProvisioner, *ecdh.PublicKey) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	rotateFixture(t, s, pub, p)
	return s, p, pub
}

func mint(t *testing.T, s release.Store, p Provisioner, prefix string, ttl time.Duration, now time.Time) (*WriteCredential, error) {
	t.Helper()
	return MintWriteCredentialIn(context.Background(), s, p, "bab", "titogo", "", "m@example.com", prefix, ttl, now)
}

func TestMintWriteCredential(t *testing.T) {
	s, p, _ := writeFixture(t)
	storeUser := UserNameIn("bab", "titogo", "")
	storePolicy := p.PolicyFor(storeUser)
	now := time.Now().UTC()

	wc, err := mint(t, s, p, "recordings/", 4*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	rec, _, _ := GetIn(context.Background(), s, "bab", "titogo", "")
	if wc.Bucket != rec.Provisioned.Bucket || wc.Region != "eu-west-1" || wc.Prefix != "recordings/" ||
		wc.AccessKeyID == "" || wc.SecretAccessKey == "" || wc.SessionToken == "" || wc.Expires.Sub(wc.Issued) != 4*time.Hour {
		t.Fatalf("credential = %+v", wc)
	}
	// Minted as the writer, narrowed by the core's session policy.
	if len(p.Sessions) != 1 {
		t.Fatalf("%d sessions minted, want 1", len(p.Sessions))
	}
	ms := p.Sessions[0]
	if ms.User != WriterName(storeUser) || ms.Scope != (WriteScope{Bucket: rec.Provisioned.Bucket, Prefix: "recordings/"}) || ms.TTL != 4*time.Hour {
		t.Fatalf("session = %+v", ms)
	}
	// The writer exists with its policy and no key; the app's own user and
	// policy are untouched, and the app's user still cannot call STS.
	w, ok := p.Users[WriterName(storeUser)]
	if !ok || w.Policy != writerPolicyJSON("arn:aws:s3:::"+rec.Provisioned.Bucket, DenyNone, mustState(t, s)) || len(w.Keys) != 0 {
		t.Fatalf("writer = %+v", w)
	}
	if got := p.PolicyFor(storeUser); got != storePolicy || strings.Contains(got, "sts:") {
		t.Fatalf("store user's policy changed or names STS: %s", got)
	}
	if _, _, err := s.Get(context.Background(), release.ConsoleStoreWritersFloorKey); err != nil {
		t.Fatalf("the first mint wrote no console floor: %v", err)
	}
	if p.SingleUseKeys != 1 {
		t.Fatalf("%d single-use keys, want 1", p.SingleUseKeys)
	}
	st := mustState(t, s)
	if st.By != "m@example.com" || st.RevokedBefore != nil || st.Account != "bab" || st.App != "titogo" {
		t.Fatalf("state = %+v", st)
	}
	// A second mint reuses the state object, and its first-mint stamp.
	if _, err := mint(t, s, p, "recordings/2026/", time.Hour, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := mustState(t, s); !got.At.Equal(st.At) {
		t.Fatalf("second mint rewrote the first-mint time: %v, was %v", got.At, st.At)
	}
}

func mustState(t *testing.T, s release.Store) *WriteCredentials {
	t.Helper()
	wc, _, err := GetWriteCredentialsIn(context.Background(), s, "bab", "titogo", "")
	if err != nil || wc == nil {
		t.Fatalf("state object: %v, %v", wc, err)
	}
	return wc
}

func TestMintWriteCredentialRefusals(t *testing.T) {
	now := time.Now().UTC()
	t.Run("prefix", func(t *testing.T) {
		s, p, _ := writeFixture(t)
		if _, err := mint(t, s, p, "derived/", time.Hour, now); !errors.Is(err, ErrBadWritePrefix) {
			t.Fatalf("mint under derived/: %v", err)
		}
		assertNothingMinted(t, s, p)
	})
	t.Run("ttl", func(t *testing.T) {
		s, p, _ := writeFixture(t)
		if _, err := mint(t, s, p, "recordings/", 48*time.Hour, now); !errors.Is(err, ErrBadWriteTTL) {
			t.Fatalf("mint for 48h: %v", err)
		}
		assertNothingMinted(t, s, p)
	})
	t.Run("not provisioned", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		p := NewMemProvisioner("eu-west-1")
		declare(t, s, "bab", "titogo", "TITO_S3")
		if _, err := mint(t, s, p, "recordings/", time.Hour, now); !errors.Is(err, ErrNotProvisioned) {
			t.Fatalf("mint on a declared store: %v", err)
		}
		assertNothingMinted(t, s, p)
	})
	t.Run("endpoint", func(t *testing.T) {
		s, p, _ := writeFixture(t)
		rec, etag, _ := GetIn(context.Background(), s, "bab", "titogo", "")
		rec.Provisioned.Endpoint = "https://s3.example.com"
		if _, err := PutIn(context.Background(), s, "bab", "titogo", "", rec, etag); err != nil {
			t.Fatal(err)
		}
		if _, err := mint(t, s, p, "recordings/", time.Hour, now); !errors.Is(err, ErrWriteCredentialsUnsupported) {
			t.Fatalf("mint on an S3-compatible store: %v", err)
		}
		assertNothingMinted(t, s, p)
	})
}

func assertNothingMinted(t *testing.T, s release.Store, p *MemProvisioner) {
	t.Helper()
	if len(p.Sessions) != 0 || p.WriterWrites != 0 {
		t.Fatalf("a refused mint minted %d sessions and wrote the writer %d times", len(p.Sessions), p.WriterWrites)
	}
	if wc, _, _ := GetWriteCredentialsIn(context.Background(), s, "bab", "titogo", ""); wc != nil {
		t.Fatalf("a refused mint wrote the state object: %+v", wc)
	}
	if _, _, err := s.Get(context.Background(), release.ConsoleStoreWritersFloorKey); err == nil {
		t.Fatal("a refused mint wrote the console floor")
	}
}

// Paul, 2026-11-25: no refusal during a rotation. The writer is another
// user, so the app's two key slots do not matter to it.
func TestMintDuringUnfinishedRotation(t *testing.T) {
	s, p, pub := writeFixture(t)
	if _, err := Rotate(context.Background(), s, p, storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := GetIn(context.Background(), s, "bab", "titogo", ""); rec.Provisioned.PrevKeyID == "" {
		t.Fatal("fixture: rotation left no pending key")
	}
	if _, err := mint(t, s, p, "recordings/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatalf("mint during an unfinished rotation: %v", err)
	}
	if n := len(p.Users[UserNameIn("bab", "titogo", "")].Keys); n != 2 {
		t.Fatalf("the mint touched the app's keys: %d left, want 2", n)
	}
}

// A key a crashed mint left on the writer is reaped by the next mint.
func TestMintReapsStrayWriterKeys(t *testing.T) {
	s, p, _ := writeFixture(t)
	if _, err := mint(t, s, p, "recordings/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	writer := WriterName(UserNameIn("bab", "titogo", ""))
	p.Users[writer].Keys["STRAY1"] = "lost"
	p.Users[writer].Keys["STRAY2"] = "lost"
	if _, err := mint(t, s, p, "recordings/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if n := len(p.Users[writer].Keys); n != 0 {
		t.Fatalf("writer holds %d keys after a mint, want 0", n)
	}
}

func TestRevokeWriteCredentials(t *testing.T) {
	ctx := context.Background()
	s, p, _ := writeFixture(t)
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	if _, err := RevokeWriteCredentialsIn(ctx, s, p, "bab", "titogo", "", now); !errors.Is(err, ErrNoWriteCredentials) {
		t.Fatalf("revoke before any mint: %v", err)
	}
	if _, err := mint(t, s, p, "recordings/", time.Hour, now); err != nil {
		t.Fatal(err)
	}
	rb, err := RevokeWriteCredentialsIn(ctx, s, p, "bab", "titogo", "", now)
	if err != nil {
		t.Fatal(err)
	}
	// ε past the console's clock, rounded up to the second.
	if want := now.Add(clockBound + time.Second); !rb.Equal(want) {
		t.Fatalf("revoked before %v, want %v", rb, want)
	}
	rec, _, _ := GetIn(ctx, s, "bab", "titogo", "")
	writer := WriterName(UserNameIn("bab", "titogo", ""))
	if got, want := p.Users[writer].Policy, writerPolicyJSON("arn:aws:s3:::"+rec.Provisioned.Bucket, DenyNone, mustState(t, s)); got != want ||
		!strings.Contains(got, `"aws:TokenIssueTime":"`+rb.Format(time.RFC3339)+`"`) {
		t.Fatalf("writer policy after revoke:\n%s", got)
	}
	// Never moves earlier.
	if rb2, err := RevokeWriteCredentialsIn(ctx, s, p, "bab", "titogo", "", now.Add(-time.Hour)); err != nil || !rb2.Equal(rb) {
		t.Fatalf("an earlier revoke moved the instant: %v, %v", rb2, err)
	}
}

// Mints after a revocation, by both clocks (spec §2.4): refused while the
// console's clock is inside the margin, and refused by AWS's own issue time
// when the console runs ahead of AWS. Allowed once both are clear.
func TestMintAfterRevocationClocks(t *testing.T) {
	ctx := context.Background()
	s, p, _ := writeFixture(t)
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	if _, err := mint(t, s, p, "recordings/", time.Hour, t0); err != nil {
		t.Fatal(err)
	}
	rb, err := RevokeWriteCredentialsIn(ctx, s, p, "bab", "titogo", "", t0)
	if err != nil {
		t.Fatal(err)
	}
	var settling *RevocationSettlingError

	// Inside the console-side holdoff: refused before any session.
	before := len(p.Sessions)
	if _, err := mint(t, s, p, "recordings/", time.Hour, rb.Add(clockBound-time.Second)); !errors.As(err, &settling) {
		t.Fatalf("mint inside the holdoff: %v", err)
	}
	if len(p.Sessions) != before {
		t.Fatal("a mint inside the holdoff minted a session")
	}

	// Console clear of the holdoff but more than ε ahead of AWS: AWS says
	// the session was issued before the revocation, so it is discarded.
	consoleNow := rb.Add(clockBound)
	p.AWSClock = func() time.Time { return rb.Add(-2 * time.Second) }
	if _, err := mint(t, s, p, "recordings/", time.Hour, consoleNow); !errors.As(err, &settling) {
		t.Fatalf("mint whose AWS issue time is before the revocation: %v", err)
	}
	if !settling.Until.After(consoleNow) {
		t.Fatalf("settling until %v, not after now %v", settling.Until, consoleNow)
	}
	// Within the one-second rounding: still refused.
	p.AWSClock = func() time.Time { return rb.Add(500 * time.Millisecond) }
	if _, err := mint(t, s, p, "recordings/", time.Hour, consoleNow); !errors.As(err, &settling) {
		t.Fatalf("mint issued half a second after the revocation: %v", err)
	}
	// Console behind AWS: AWS's issue time is clear, so the mint stands.
	p.AWSClock = func() time.Time { return rb.Add(90 * time.Second) }
	if _, err := mint(t, s, p, "recordings/", time.Hour, consoleNow); err != nil {
		t.Fatalf("mint after the revocation by both clocks: %v", err)
	}
}

// The storage-grace Deny reaches the writer through the grant walk, which
// is how storage-limit convergence applies it.
func TestGrantConvergesWriterPolicy(t *testing.T) {
	ctx := context.Background()
	s, p, pub := writeFixture(t)
	if _, err := mint(t, s, p, "recordings/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	rec, etag, _ := GetIn(ctx, s, "bab", "titogo", "")
	rec.WritesDenied = &WritesDenied{Reason: "storage", At: time.Now().UTC()}
	if _, err := PutIn(ctx, s, "bab", "titogo", "", rec, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "op", GrantSourceOperator, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	writer := WriterName(UserNameIn("bab", "titogo", ""))
	if got, want := p.Users[writer].Policy, writerPolicyJSON("arn:aws:s3:::"+rec.Provisioned.Bucket, DenyWrites, mustState(t, s)); got != want {
		t.Fatalf("writer policy after a grant with writes denied:\n%s\nwant\n%s", got, want)
	}
	// A store with no writer gets none from a grant.
	s2, p2, pub2 := writeFixture(t)
	if _, err := Grant(ctx, s2, p2, testDeployment(), storeTestSealer(pub2, "bab", "titogo"), "bab", "titogo", "op", GrantSourceOperator, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, ok := p2.Users[writer]; ok || p2.WriterWrites != 0 {
		t.Fatal("a grant made a writer for a store that never minted")
	}
}

// Write-then-validate (spec §2.3): a revocation that lands between a grant
// walk's read and its policy write must not be lost. The grant's write is
// computed from the old state; the revocation happens right after it; the
// validation reads the new state and writes again.
func TestWriterPolicySurvivesRacingRevoke(t *testing.T) {
	ctx := context.Background()
	s, p, _ := writeFixture(t)
	now := time.Now().UTC()
	if _, err := mint(t, s, p, "recordings/", time.Hour, now); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := GetIn(ctx, s, "bab", "titogo", "")
	bucket := rec.Provisioned.Bucket
	raced := false
	p.AfterEnsureWriter = func(string) {
		if raced {
			return
		}
		raced = true
		// The revocation's own state write, as a racing revoke door makes
		// it before its policy write.
		wc, etag, err := GetWriteCredentialsIn(ctx, s, "bab", "titogo", "")
		if err != nil {
			t.Error(err)
			return
		}
		rb := now.Add(time.Hour)
		wc.RevokedBefore = &rb
		if _, err := claimRawPutWriteCredentialsIn(ctx, s, "bab", "titogo", "", wc, etag); err != nil {
			t.Error(err)
		}
	}
	if err := claimRawConvergeWriterIn(ctx, s, p, "bab", "titogo", "", bucket); err != nil {
		t.Fatal(err)
	}
	if !raced {
		t.Fatal("the race never ran")
	}
	writer := WriterName(UserNameIn("bab", "titogo", ""))
	if got := p.Users[writer].Policy; !strings.Contains(got, "aws:TokenIssueTime") {
		t.Fatalf("the racing revocation was lost: %s", got)
	}
}

func TestTeardownRemovesWriter(t *testing.T) {
	ctx := context.Background()
	s, p, _ := writeFixture(t)
	if _, err := mint(t, s, p, "recordings/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	writer := WriterName(UserNameIn("bab", "titogo", ""))
	p.Users[writer].Keys["STRAY"] = "lost"
	if err := Teardown(ctx, s, p, nil, "bab", "titogo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Users[writer]; ok {
		t.Fatal("teardown left the writer user")
	}
	if wc, _, err := GetWriteCredentialsIn(ctx, s, "bab", "titogo", ""); err != nil || wc != nil {
		t.Fatalf("teardown left the state object: %+v, %v", wc, err)
	}
}

// The state object refuses a body that names another store.
func TestWriteCredentialsStateMismatch(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	body, _ := json.Marshal(WriteCredentials{Schema: 1, Account: "zzz", App: "titogo"})
	if _, err := s.Put(ctx, WriteCredentialsKey("bab", "titogo", ""), body, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := GetWriteCredentialsIn(ctx, s, "bab", "titogo", ""); !errors.Is(err, ErrWriteCredentialsMismatch) {
		t.Fatalf("mismatched state object: %v", err)
	}
	if got := WriteCredentialsKey("bab", "titogo", "live"); strings.HasPrefix(got, StoresPrefix("bab", "titogo")) {
		t.Fatalf("an environment's state object %s is under the stores collection", got)
	}
}

// Stores whose names collide by construction (app shop-eu, and app shop's
// environment eu) would share one writer. The writer belongs to whichever
// store claimed it; the other can neither mint through it, rewrite its
// policy nor tear it down (Astra code round 1).
func TestWriterBelongsToOneStore(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	declare(t, s, "bab", "shop-eu", "SHOP_S3")
	if _, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "shop-eu"), "bab", "shop-eu", "op", GrantSourceOperator, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := MintWriteCredentialIn(ctx, s, p, "bab", "shop-eu", "", "m@example.com", "recordings/", time.Hour, now); err != nil {
		t.Fatal(err)
	}
	writer := WriterName(UserNameIn("bab", "shop-eu", ""))
	if writer != WriterName(UserNameIn("bab", "shop", "eu")) {
		t.Fatal("fixture: the two stores' writers do not collide")
	}
	if _, err := RevokeWriteCredentialsIn(ctx, s, p, "bab", "shop-eu", "", now); err != nil {
		t.Fatal(err)
	}
	policy := p.Users[writer].Policy

	// The colliding store, as a record from before name claims, carrying a
	// state object of its own.
	a, _, _ := GetIn(ctx, s, "bab", "shop-eu", "")
	b := &Record{Declared: a.Declared, Grant: a.Grant, Provisioned: a.Provisioned}
	if _, err := PutIn(ctx, s, "bab", "shop", "eu", b, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := claimRawPutWriteCredentialsIn(ctx, s, "bab", "shop", "eu", &WriteCredentials{At: now, By: "x"}, ""); err != nil {
		t.Fatal(err)
	}
	sessions := len(p.Sessions)
	if _, err := MintWriteCredentialIn(ctx, s, p, "bab", "shop", "eu", "m@example.com", "recordings/", time.Hour, now.Add(time.Hour)); !errors.Is(err, ErrStoreNameTaken) {
		t.Fatalf("mint through another store's writer: %v", err)
	}
	if _, err := RevokeWriteCredentialsIn(ctx, s, p, "bab", "shop", "eu", now.Add(time.Hour)); !errors.Is(err, ErrStoreNameTaken) {
		t.Fatalf("revoke through another store's writer: %v", err)
	}
	if err := claimRawConvergeWriterIn(ctx, s, p, "bab", "shop", "eu", a.Provisioned.Bucket); !errors.Is(err, ErrStoreNameTaken) {
		t.Fatalf("converge another store's writer: %v", err)
	}
	if len(p.Sessions) != sessions || p.Users[writer].Policy != policy {
		t.Fatal("the colliding store minted through, or rewrote, the other store's writer")
	}
	if err := TeardownIn(ctx, s, p, nil, "bab", "shop", "eu"); err != nil {
		t.Fatal(err)
	}
	if u, ok := p.Users[writer]; !ok || u.Policy != policy {
		t.Fatal("the colliding store's teardown removed or changed the other store's writer")
	}
	if held, err := holdsWriterName(ctx, s, "bab", "shop-eu", ""); err != nil || !held {
		t.Fatalf("the owner lost its writer claim: %v, %v", held, err)
	}
	// The owner's own teardown removes the writer and gives the name back.
	if err := Teardown(ctx, s, p, nil, "bab", "shop-eu"); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Users[writer]; ok {
		t.Fatal("the owner's teardown left its writer")
	}
	if c, err := getNameClaim(ctx, s, userClaimKey(writer)); err != nil || c != nil {
		t.Fatalf("the writer's claim outlived its store: %+v, %v", c, err)
	}
}

// A validation read that fails after a successful policy write fails the
// walk, so the caller runs it again (Astra code round 1, finding 6).
func TestConvergeWriterFailsWhenValidationCannotRead(t *testing.T) {
	ctx := context.Background()
	s, p, _ := writeFixture(t)
	if _, err := mint(t, s, p, "recordings/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := GetIn(ctx, s, "bab", "titogo", "")
	fs := &failAfterStore{Store: s}
	p.AfterEnsureWriter = func(string) { fs.fail = true }
	if err := claimRawConvergeWriterIn(ctx, fs, p, "bab", "titogo", "", rec.Provisioned.Bucket); err == nil {
		t.Fatal("converge succeeded though its validation read failed")
	}
}

type failAfterStore struct {
	release.Store
	fail bool
}

func (f *failAfterStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if f.fail {
		return nil, "", errors.New("store unavailable")
	}
	return f.Store.Get(ctx, key)
}

// A first mint that took the writer's claim and failed before its state
// object leaves only the claim; teardown still gives it back, so a
// colliding store can use the name afterwards (Astra code round 2).
func TestTeardownReleasesAWriterClaimAFailedMintLeft(t *testing.T) {
	ctx := context.Background()
	s, p, _ := writeFixture(t)
	writer := WriterName(UserNameIn("bab", "titogo", ""))
	// The floor write fails, after the claim.
	fs := &failPutStore{Store: s, key: release.ConsoleStoreWritersFloorKey}
	if _, err := MintWriteCredentialIn(ctx, fs, p, "bab", "titogo", "", "m@example.com", "recordings/", time.Hour, time.Now().UTC()); err == nil {
		t.Fatal("a mint whose floor write failed succeeded")
	}
	if held, _ := holdsWriterName(ctx, s, "bab", "titogo", ""); !held {
		t.Fatal("fixture: the failed mint left no claim")
	}
	if wc, _, _ := GetWriteCredentialsIn(ctx, s, "bab", "titogo", ""); wc != nil {
		t.Fatal("fixture: the failed mint wrote a state object")
	}
	if err := Teardown(ctx, s, p, nil, "bab", "titogo"); err != nil {
		t.Fatal(err)
	}
	if c, err := getNameClaim(ctx, s, userClaimKey(writer)); err != nil || c != nil {
		t.Fatalf("teardown left the writer claim: %+v, %v", c, err)
	}
}

type failPutStore struct {
	release.Store
	key string
}

func (f *failPutStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if key == f.key {
		return "", errors.New("store unavailable")
	}
	return f.Store.Put(ctx, key, body, etag)
}
