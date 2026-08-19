package console

// The SNS ingest door (tenant-email spec §9): SNS delivers send, bounce and
// complaint notifications here. It is unauthenticated — SNS is not a signed-
// in member — so what stands between a forged bounce and an automatic pause
// on a stranger's say-so is exactly what these tests pin: the TopicArn
// allowlist, the SigningCertURL/SubscribeURL host check (pinned to this
// deployment's own region when known), certificate chain and subject
// verification, a redirect guard on both outbound fetches, and the ordering
// that runs all of it before any network call or trusted field.

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// errFakeSignature stands in for a real crypto failure in the seam tests —
// the specific error doesn't matter, only that a non-nil one from snsVerify
// stops the handler before it dispatches.
var errFakeSignature = errors.New("fake: signature does not verify")

// newConfirmServer stands in for AWS at the far end of a SubscribeURL: a GET
// landing on it proves the handler actually fetched the confirmation link
// rather than silently dropping SubscriptionConfirmation on the floor.
func newConfirmServer(t *testing.T, confirmed chan struct{}) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case confirmed <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
}

// notReached fails the test if its handler is ever invoked. Used where a
// status code alone is not evidence — a timeout and an active refusal can
// both produce a non-2xx, and only one of them proves the far end was never
// asked.
func notReached(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("hostile server was reached: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusOK)
	}))
}

// The SigningCertURL check is the ENTIRETY of SNS signature security — half
// of it, along with fetchVerifiedCertKey's chain/subject check. If an
// attacker can point it at a host they control, they sign their own message
// with their own certificate and it verifies — which means forging the
// bounce events that trigger an automatic pause, on any tenant.
//
// This test exercises the FALLBACK shape check (region == ""): a
// region-shaped middle label, never a bare service name. The stricter
// exact-region pin is TestSigningCertURLPinsToConfiguredRegionExactly.
func TestSigningCertURLMustBeAmazon(t *testing.T) {
	ok := []string{
		"https://sns.eu-west-1.amazonaws.com/SimpleNotificationService-abc.pem",
		"https://sns.us-east-1.amazonaws.com/x.pem",
		"https://sns.us-gov-west-1.amazonaws.com/x.pem",
		"https://sns.ap-southeast-4.amazonaws.com/x.pem",
		// The real SubscribeURL shape: a query string, not a bare path —
		// validSigningCertURL is reused unchanged to check SubscribeURL too.
		"https://sns.eu-west-1.amazonaws.com/?Action=ConfirmSubscription&TopicArn=arn:aws:sns:eu-west-1:1:carlos-mail&Token=abc123",
	}
	for _, u := range ok {
		if err := validSigningCertURL(u, ""); err != nil {
			t.Fatalf("validSigningCertURL(%q, \"\") = %v, want nil", u, err)
		}
	}
	bad := []struct{ url, why string }{
		{"http://sns.eu-west-1.amazonaws.com/x.pem", "plain http"},
		{"https://evil.com/x.pem", "not amazon at all"},
		{"https://sns.eu-west-1.amazonaws.com.evil.com/x.pem", "suffix lookalike"},
		{"https://amazonaws.com.evil.com/x.pem", "suffix lookalike"},
		{"https://evilamazonaws.com/x.pem", "no dot before the suffix"},
		{"https://sns.eu-west-1.amazonaws.com/../x", "path traversal"},
		{"", "empty"},
		{"not a url", "unparseable"},
		// A bare "*.amazonaws.com" allowlist accepts these: they are real,
		// currently-issuable AWS hosts belonging to OTHER services, not SNS.
		// Any AWS customer — free tier, ten minutes — can stand one up and
		// get a genuine, publicly-trusted certificate for it.
		{"https://evil-bucket.s3.amazonaws.com/x.pem", "S3 bucket, not SNS"},
		{"https://evil-bucket.s3.eu-west-1.amazonaws.com/attacker.pem", "regional S3 bucket, not SNS"},
		{"https://xyz.execute-api.eu-west-1.amazonaws.com/p/x.pem", "API Gateway stage, not SNS"},
		// C1-RESIDUAL: pinning only the "sns." label and leaving the second
		// label free is the documented sns-validator bypass shape — "sns"
		// itself is a real, registered (and reachable — 403 AccessDenied,
		// i.e. owned by someone) S3 bucket name.
		{"https://sns.s3.amazonaws.com/x.pem", "sns-named S3 bucket — the documented sns-validator bypass"},
		{"https://sns.s3-us-west-2.amazonaws.com/x.pem", "sns-named regional S3 bucket — same bypass shape"},
	}
	for _, c := range bad {
		if err := validSigningCertURL(c.url, ""); err == nil {
			t.Fatalf("validSigningCertURL(%q, \"\") accepted — %s", c.url, c.why)
		}
	}
}

// When this deployment's own region is known, the host must equal
// sns.<region>.amazonaws.com EXACTLY — not merely "look like" a region.
// Without this, a deployment in eu-west-1 would still accept a validly-
// shaped certificate URL for an entirely different region, which is more
// host than any single deployment's SNS topic ever needs to trust, and the
// bucket-name bypass shape (C1-residual) is refused a second, independent
// way.
func TestSigningCertURLPinsToConfiguredRegionExactly(t *testing.T) {
	if err := validSigningCertURL("https://sns.eu-west-1.amazonaws.com/x.pem", "eu-west-1"); err != nil {
		t.Fatalf("the deployment's own region was refused: %v", err)
	}
	bad := []struct{ url, why string }{
		{"https://sns.us-east-1.amazonaws.com/x.pem", "a different, but validly-shaped, region"},
		{"https://sns.s3.amazonaws.com/x.pem", "the bypass shape, now doubly refused"},
		{"https://sns.eu-west-1.amazonaws.com.evil.com/x.pem", "suffix lookalike"},
		{"http://sns.eu-west-1.amazonaws.com/x.pem", "plain http"},
	}
	for _, c := range bad {
		if err := validSigningCertURL(c.url, "eu-west-1"); err == nil {
			t.Fatalf("validSigningCertURL(%q, \"eu-west-1\") accepted — %s", c.url, c.why)
		}
	}
}

// sesPost drives the ingest endpoint the way SNS would.
func sesPost(t *testing.T, fx *consoleFixture, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, fx.ts.URL+"/api/ses/events", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "text/plain")
	resp, err := fx.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// A message whose TopicArn is not ours is refused BEFORE any certificate is
// fetched — otherwise this endpoint makes outbound requests on a stranger's
// say-so, which is an SSRF with an AWS-shaped alibi.
func TestSESEventsRefusesForeignTopic(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	resp := sesPost(t, fx, `{"Type":"Notification","TopicArn":"arn:aws:sns:eu-west-1:9:someone-else",`+
		`"Message":"{}","SigningCertURL":"https://evil.com/x.pem","Signature":"x"}`)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("a foreign TopicArn was accepted")
	}
}

// TestSESEventsRefusesForeignTopic above pairs its bad TopicArn with an
// invalid SigningCertURL, so a broken TopicArn check would still be masked
// by the cert-host check that runs after it — the request would be refused
// either way, for the wrong reason. This test isolates the TopicArn check
// by giving it an otherwise-VALID cert URL and a signature seam that always
// succeeds: nothing but the TopicArn comparison stands between this request
// and a 200.
func TestSESEventsRefusesForeignTopicEvenWithAnOtherwiseValidRequest(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	fx.srv.snsVerify = func(_ snsEnvelope) error { return nil } // isolate: not a signature test
	resp := sesPost(t, fx, `{"Type":"Notification","TopicArn":"arn:aws:sns:eu-west-1:9:someone-else",`+
		`"Message":"{\"eventType\":\"Send\",\"mail\":{\"source\":\"a@b.com\"}}",`+
		`"SigningCertURL":"https://sns.eu-west-1.amazonaws.com/x.pem","Signature":"x"}`)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("a foreign TopicArn was accepted once every other check would have passed")
	}
}

// An unknown event type is a 200. SNS retries non-2xx, so answering 500
// turns one unrecognised field into an unbounded retry flood against the
// console.
func TestSESEventsAnswers200ForUnknownTypes(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	fx.srv.snsVerify = func(_ snsEnvelope) error { return nil } // seam: skip signature in tests
	resp := sesPost(t, fx, `{"Type":"Notification","TopicArn":"arn:aws:sns:eu-west-1:1:carlos-mail",`+
		`"Message":"{\"eventType\":\"Subscription\",\"mail\":{\"source\":\"a@b.com\"}}",`+
		`"SigningCertURL":"https://sns.eu-west-1.amazonaws.com/x.pem","Signature":"x"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 — a non-2xx makes SNS retry forever", resp.StatusCode)
	}
}

// TestSESEventsAnswers200ForUnknownTypes above sends a recognised SNS
// envelope Type ("Notification") whose INNER SES eventType is the unknown
// part — it never reaches the dispatch switch's default case at all. This
// test isolates that case directly: an SNS envelope Type this deployment
// does not recognise must still answer 200, or SNS retries a message this
// handler will never understand forever.
func TestSESEventsAnswers200ForAnUnknownEnvelopeType(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	fx.srv.snsVerify = func(_ snsEnvelope) error { return nil }
	resp := sesPost(t, fx, `{"Type":"SomeFutureSNSType","TopicArn":"arn:aws:sns:eu-west-1:1:carlos-mail",`+
		`"Message":"{}","SigningCertURL":"https://sns.eu-west-1.amazonaws.com/x.pem","Signature":"x"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 for an unrecognised envelope Type", resp.StatusCode)
	}
}

// The body is size-limited: an unbounded read on an unauthenticated endpoint
// is a memory exhaustion anyone can trigger.
func TestSESEventsRefusesAnOversizeBody(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	resp := sesPost(t, fx, `{"Type":"Notification","Message":"`+strings.Repeat("a", 300<<10)+`"}`)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("an oversize body was accepted")
	}
}

// TestSESEventsRefusesAnOversizeBody above sends an otherwise-empty envelope
// (no TopicArn, no SigningCertURL), so it is also refused by the TopicArn
// check — the size limit could be entirely absent and this request would
// still not get a 200. This test isolates the size limit: every other check
// would pass (matching TopicArn, a valid cert URL, a signature seam that
// always succeeds, an event type this door ignores) — the only thing that
// can still refuse a 300KB body is the limit itself.
func TestSESEventsRefusesAnOversizeBodyEvenWhenOtherwiseValid(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	fx.srv.snsVerify = func(_ snsEnvelope) error { return nil }
	resp := sesPost(t, fx, `{"Type":"SomeFutureSNSType","TopicArn":"arn:aws:sns:eu-west-1:1:carlos-mail",`+
		`"SigningCertURL":"https://sns.eu-west-1.amazonaws.com/x.pem","Signature":"x",`+
		`"Message":"`+strings.Repeat("a", 300<<10)+`"}`)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("an oversize body was accepted once every other check would have passed")
	}
}

// A verified signature only proves AWS put a string in SubscribeURL — not
// that the string points somewhere safe to GET. Without a host check on it
// this door is a blind SSRF dispatcher: an authentic message can carry a
// SubscribeURL aimed at anything reachable from the console, including
// link-local instance-metadata endpoints.
//
// ROUND-3 FIX: the previous version of this test pointed SubscribeURL at
// 169.254.169.254 and asserted on the STATUS CODE alone. That is vacuous —
// removing the host-check constraint entirely still leaves this test green,
// because the fetch to that address simply times out into a 502 in this
// sandbox, which looks identical to a deliberate refusal. This version
// stands up a REAL local server as the hostile target and asserts its
// handler is NEVER invoked — the only way to prove the request was refused
// BEFORE any fetch was attempted, not merely that some fetch eventually
// failed.
func TestSESEventsRefusesASubscribeURLOffAWS(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	fx.srv.snsVerify = func(_ snsEnvelope) error { return nil }

	hostile := notReached(t)
	defer hostile.Close()

	resp := sesPost(t, fx, `{"Type":"SubscriptionConfirmation","TopicArn":"arn:aws:sns:eu-west-1:1:carlos-mail",`+
		`"Message":"You have chosen to subscribe...",`+
		`"SubscribeURL":"`+hostile.URL+`",`+
		`"SigningCertURL":"https://sns.eu-west-1.amazonaws.com/x.pem","Signature":"x"}`)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("a SubscribeURL off an SNS host was accepted")
	}
	// notReached's own handler calls t.Errorf if it is ever invoked — by the
	// time sesPost has returned, the request (refusal or fetch) is already
	// complete, so no further synchronization is needed here.
}

// The mechanical half of subscription handling: confirmSNSSubscription
// itself — reached only after both the signature and the SubscribeURL host
// check have passed — must actually GET the URL. A SubscriptionConfirmation
// silently dropped means SNS never delivers another event to this endpoint.
// Tested directly (below the host-check layer) because a real SubscribeURL
// is always an sns.<region>.amazonaws.com URL, which nothing in this test
// suite can stand a fake server up as.
func TestConfirmSNSSubscriptionFetchesTheURL(t *testing.T) {
	fx := newConsoleFixture(t)
	confirmed := make(chan struct{}, 1)
	ts := newConfirmServer(t, confirmed)
	defer ts.Close()
	if err := fx.srv.confirmSNSSubscription(context.Background(), ts.URL); err != nil {
		t.Fatalf("confirmSNSSubscription: %v", err)
	}
	select {
	case <-confirmed:
	default:
		t.Fatal("the SubscribeURL was never fetched — SNS will never deliver another event")
	}
}

// IMPORTANT fix: neither outbound fetch this door makes may follow a
// redirect. For SubscribeURL specifically, validSigningCertURL only ever
// inspects the URL SNS's own signed message named — a redirect response
// from that (now-verified) host is a completely different, UNvalidated
// target, so following it defeats the host pin outright.
func TestConfirmSNSSubscriptionDoesNotFollowARedirect(t *testing.T) {
	hostile := notReached(t)
	defer hostile.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, hostile.URL, http.StatusFound)
	}))
	defer redirector.Close()

	fx := newConsoleFixture(t)
	if err := fx.srv.confirmSNSSubscription(context.Background(), redirector.URL); err == nil {
		t.Fatal("a redirect response was treated as a successful confirmation")
	}
}

// Same guard, same reasoning, for the certificate fetch: a redirect there
// would hand an attacker-controlled host the chance to serve the bytes this
// door treats as SNS's own signing certificate.
func TestFetchVerifiedCertKeyDoesNotFollowARedirect(t *testing.T) {
	hostile := notReached(t)
	defer hostile.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, hostile.URL, http.StatusFound)
	}))
	defer redirector.Close()

	if _, err := fetchVerifiedCertKey(context.Background(), redirector.URL); err == nil {
		t.Fatal("a redirect response was treated as a successful cert fetch")
	}
}

// A signature that does not verify must never reach the dispatch switch —
// proof the seam only bypasses the crypto, not the rest of the pipeline.
func TestSESEventsRefusesABadSignature(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	fx.srv.snsVerify = func(_ snsEnvelope) error { return errFakeSignature }
	resp := sesPost(t, fx, `{"Type":"Notification","TopicArn":"arn:aws:sns:eu-west-1:1:carlos-mail",`+
		`"Message":"{\"eventType\":\"Send\",\"mail\":{\"source\":\"a@b.com\"}}",`+
		`"SigningCertURL":"https://sns.eu-west-1.amazonaws.com/x.pem","Signature":"x"}`)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("a message that failed signature verification was accepted")
	}
}

// ---- verifySNSSignatureBytes: the pure cryptographic check --------------
//
// Split out from verifySNSSignature specifically so the SHA-1/SHA-256
// branches can be exercised with a plain in-memory RSA keypair — no
// network, no certificate, no trust store. This is the piece the
// snsVerify seam always bypasses in the tests above; here it is tested
// directly instead.

func TestVerifySNSSignatureBytesAcceptsAValidSHA1Signature(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	canon := []byte("Message\nhi\nMessageId\n1\n")
	sum := sha1.Sum(canon)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA1, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	sigB64 := base64.StdEncoding.EncodeToString(sig)
	if err := verifySNSSignatureBytes(&key.PublicKey, canon, "1", sigB64); err != nil {
		t.Fatalf("valid SHA1 signature refused: %v", err)
	}
	// SignatureVersion "" (unset) is SNS's historical default and must be
	// treated identically to "1".
	if err := verifySNSSignatureBytes(&key.PublicKey, canon, "", sigB64); err != nil {
		t.Fatalf("valid SHA1 signature refused with unset SignatureVersion: %v", err)
	}
}

func TestVerifySNSSignatureBytesAcceptsAValidSHA256Signature(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	canon := []byte("Message\nhi\nMessageId\n1\n")
	sum := sha256.Sum256(canon)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	sigB64 := base64.StdEncoding.EncodeToString(sig)
	if err := verifySNSSignatureBytes(&key.PublicKey, canon, "2", sigB64); err != nil {
		t.Fatalf("valid SHA256 signature refused: %v", err)
	}
}

func TestVerifySNSSignatureBytesRefusesATamperedMessage(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum([]byte("Message\nhi\nMessageId\n1\n"))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA1, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	sigB64 := base64.StdEncoding.EncodeToString(sig)
	if err := verifySNSSignatureBytes(&key.PublicKey, []byte("Message\nbye\nMessageId\n1\n"), "1", sigB64); err == nil {
		t.Fatal("a signature over a different message verified")
	}
}

func TestVerifySNSSignatureBytesRefusesAnUnknownVersion(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	sigB64 := base64.StdEncoding.EncodeToString([]byte("whatever"))
	if err := verifySNSSignatureBytes(&key.PublicKey, []byte("x"), "3", sigB64); err == nil {
		t.Fatal("an unsupported SignatureVersion was accepted")
	}
}

// ---- fetchVerifiedCertKey: the certificate chain/subject check -----------

// selfSignedTestCertPEM builds a certificate that is internally well-formed
// — it parses, and its SAN matches snsCertDNSName exactly — but is signed
// by nothing anyone trusts: exactly what an attacker running
// `openssl req -x509` on their own laptop produces. The SAN is deliberately
// the FIXED constant, not whatever host happens to serve it (round-3 fix to
// this fixture): fetchVerifiedCertKey no longer checks the fetch host at
// all, so a fixture whose SAN was the serving host's address would trip the
// DNSName check before chain verification is even reached, proving nothing
// about the chain check specifically. See TestFetchVerifiedCertKeyRefusesASelfSignedCert.
func selfSignedTestCertPEM(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: snsCertDNSName},
		DNSNames:              []string{snsCertDNSName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// CRITICAL-2 regression test: a certificate whose SUBJECT matches exactly
// what fetchVerifiedCertKey asserts (snsCertDNSName) must still be REFUSED
// if nothing trusted signed it. Because the SAN matches, the DNSName check
// inside cert.Verify passes trivially — what refuses this certificate is
// ONLY the chain check, which is the property this test needs to isolate
// (see the round-3 fix note on selfSignedTestCertPEM: the previous fixture
// used a SAN that did not match the check at all, so it was refused by the
// hostname mismatch and never reached the chain logic — a mutation that
// deleted chain verification entirely still passed).
func TestFetchVerifiedCertKeyRefusesASelfSignedCert(t *testing.T) {
	certPEM := selfSignedTestCertPEM(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(certPEM)
	}))
	defer ts.Close()

	_, err := fetchVerifiedCertKey(context.Background(), ts.URL)
	if err == nil {
		t.Fatal("a self-signed certificate (with a matching subject) passed chain verification")
	}
}

// The cache sits in front of fetchVerifiedCertKey (verifiedCertKey), so a
// second call for the SAME already-cached URL must not re-fetch — proven
// here by pointing the cache at a URL nothing is listening on: a cache miss
// would fail with a connection error, a hit returns the seeded key.
func TestVerifiedCertKeyServesFromCache(t *testing.T) {
	fx := newConsoleFixture(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const certURL = "https://sns.eu-west-1.amazonaws.com/nothing-listens-here.pem"
	fx.srv.snsCerts.put(certURL, &key.PublicKey)

	pub, err := fx.srv.verifiedCertKey(context.Background(), certURL)
	if err != nil {
		t.Fatalf("verifiedCertKey did not serve from cache: %v", err)
	}
	if pub.N.Cmp(key.PublicKey.N) != 0 {
		t.Fatal("verifiedCertKey returned a different key than the one cached")
	}
}

// ---- decodeCertChain: leaf vs. intermediates -----------------------------

// testCA builds either a self-signed root (parent == nil) or a certificate
// issued by parent/parentKey — enough machinery to build a real,
// independently-verifiable two-level chain entirely offline.
func testCA(t *testing.T, cn string, parent *x509.Certificate, parentKey *rsa.PrivateKey) (*rsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	signerCert, signerKey := tmpl, key
	if parent != nil {
		signerCert, signerKey = parent, parentKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signerCert, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return key, cert
}

// testLeaf builds a non-CA certificate for dnsName, issued by parent.
func testLeaf(t *testing.T, dnsName string, parent *x509.Certificate, parentKey *rsa.PrivateKey) *x509.Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func pemEncodeCert(c *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
}

// ROUND-3 FIX regression test, entirely offline: decodeCertChain must treat
// the FIRST PEM block as the leaf and every subsequent block as an
// intermediate — and the intermediate must actually be NECESSARY for the
// leaf to chain, mirroring the real SNS leaf, which the round-2 review
// proved does not chain to a system root without its own intermediate
// ("Amazon RSA 2048 M01"). A root that is trusted only within this test
// (never the real system pool) makes the whole chain independently
// verifiable without any network access or system trust store changes.
func TestDecodeCertChainSeparatesLeafFromIntermediates(t *testing.T) {
	rootKey, rootCert := testCA(t, "Test Root CA", nil, nil)
	interKey, interCert := testCA(t, "Test Intermediate CA", rootCert, rootKey)
	leafCert := testLeaf(t, snsCertDNSName, interCert, interKey)

	blob := append(pemEncodeCert(leafCert), pemEncodeCert(interCert)...)
	leaf, intermediates, err := decodeCertChain(blob)
	if err != nil {
		t.Fatalf("decodeCertChain: %v", err)
	}
	if leaf.Subject.CommonName != leafCert.Subject.CommonName {
		t.Fatalf("leaf = %q, want %q — the first block must be the leaf", leaf.Subject.CommonName, leafCert.Subject.CommonName)
	}

	roots := x509.NewCertPool()
	roots.AddCert(rootCert)

	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: snsCertDNSName, Intermediates: intermediates, Roots: roots}); err != nil {
		t.Fatalf("leaf+intermediate did not verify against its own trusted root: %v", err)
	}
	// Prove the intermediate is NECESSARY, not incidental: the same leaf,
	// against the same root, with no intermediate supplied, must fail. This
	// is exactly the shape of the real Amazon leaf per the round-2 review —
	// if this assertion did not hold, the fixture would prove nothing about
	// needing decodeCertChain to carry the intermediate through at all.
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: snsCertDNSName, Roots: roots}); err == nil {
		t.Fatal("leaf verified against its root with NO intermediate — the fixture proves nothing about needing one")
	}
}
