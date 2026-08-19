package console

// The SNS ingest door (tenant-email spec §9): SNS delivers send, bounce and
// complaint notifications here. It is unauthenticated — SNS is not a signed-
// in member — so what stands between a forged bounce and an automatic pause
// on a stranger's say-so is exactly what these tests pin: the TopicArn
// allowlist, the SigningCertURL/SubscribeURL host check, certificate chain
// verification, and the ordering that runs all of it before any network call
// or trusted field.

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

// The SigningCertURL check is the ENTIRETY of SNS signature security. If an
// attacker can point it at a host they control, they sign their own message
// with their own certificate and it verifies — which means forging the
// bounce events that trigger an automatic pause, on any tenant.
//
// The host pattern is pinned to SNS's own regional endpoint shape
// ("sns.<region>.amazonaws.com"), not the wider amazonaws.com family: that
// wider family is every AWS customer's identity, not Amazon's — an S3
// bucket or an API Gateway stage can serve a genuine, publicly-trusted
// certificate from a host that satisfies a bare "ends in amazonaws.com".
func TestSigningCertURLMustBeAmazon(t *testing.T) {
	ok := []string{
		"https://sns.eu-west-1.amazonaws.com/SimpleNotificationService-abc.pem",
		"https://sns.us-east-1.amazonaws.com/x.pem",
	}
	for _, u := range ok {
		if err := validSigningCertURL(u); err != nil {
			t.Fatalf("validSigningCertURL(%q) = %v, want nil", u, err)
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
	}
	for _, c := range bad {
		if err := validSigningCertURL(c.url); err == nil {
			t.Fatalf("validSigningCertURL(%q) accepted — %s", c.url, c.why)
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
// link-local instance-metadata endpoints. This must be refused before any
// fetch of SubscribeURL is attempted, which is also why no confirm server is
// stood up here — one being reached at all would be the failure.
func TestSESEventsRefusesASubscribeURLOffAWS(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	fx.srv.snsVerify = func(_ snsEnvelope) error { return nil }
	resp := sesPost(t, fx, `{"Type":"SubscriptionConfirmation","TopicArn":"arn:aws:sns:eu-west-1:1:carlos-mail",`+
		`"Message":"You have chosen to subscribe...",`+
		`"SubscribeURL":"http://169.254.169.254/latest/meta-data/iam/security-credentials/",`+
		`"SigningCertURL":"https://sns.eu-west-1.amazonaws.com/x.pem","Signature":"x"}`)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("a SubscribeURL off an SNS host was accepted")
	}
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

// ---- fetchVerifiedCertKey: the certificate chain check -------------------

// selfSignedTestCertPEM builds a certificate that is internally well-formed
// — it parses, it has a matching DNSName — but is signed by nothing anyone
// trusts: exactly what an attacker running `openssl req -x509` on their own
// laptop produces.
func selfSignedTestCertPEM(t *testing.T, cn string) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		DNSNames:              []string{cn},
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

// CRITICAL-2 regression test: a certificate that parses fine and even names
// the right host must still be REFUSED if nothing trusted signed it. Without
// this check, an attacker who can point SigningCertURL at their own
// (host-pinned-lookalike-proof) server — or who can otherwise get bytes onto
// a URL that passes the host check — could serve a self-signed certificate
// and have it accepted as SNS's own.
func TestFetchVerifiedCertKeyRefusesASelfSignedCert(t *testing.T) {
	certPEM := selfSignedTestCertPEM(t, "sns.eu-west-1.amazonaws.com")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(certPEM)
	}))
	defer ts.Close()

	_, err := fetchVerifiedCertKey(context.Background(), ts.URL)
	if err == nil {
		t.Fatal("a self-signed certificate passed chain verification")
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
