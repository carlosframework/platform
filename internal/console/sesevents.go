// The SES event ingest endpoint (tenant-email spec §9): SNS delivers send,
// bounce and complaint notifications here, and they become the per-tenant
// counts that enforce a cap and trip an automatic pause (Task 16).
//
// UNAUTHENTICATED, UNLIKE EVERY OTHER DOOR IN THIS PACKAGE. SNS is not a
// signed-in member — it cannot present a session cookie, a CSRF token, or
// prove account ownership — so handleSESEvents has none of those gates.
// What replaces them, in the order they run below, is the door's entire
// security model: bound the body, refuse a topic that isn't ours, validate
// where the verifying certificate may come from, and verify the signature
// before trusting any field the message carries.
//
// SECURITY: validSigningCertURL is the entirety of SNS signature security.
// SNS tells the receiver where to fetch the certificate that verifies the
// message — so an unvalidated URL lets anyone who can reach this endpoint
// host their own certificate, sign their own payload, and have it verify.
// The consequence here is not merely bad data: forged bounce events trip
// the automatic pause, so it is a remote off-switch for any tenant's email.
package console

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/mail"
)

// sesEventMaxBody bounds the request body this door reads. SNS messages are
// small (an SES notification is at most a few KB); an unbounded read on an
// unauthenticated endpoint is memory exhaustion anyone can trigger.
const sesEventMaxBody = 256 << 10

// sesCertMaxBody bounds the signing certificate this door fetches. AWS's
// SNS certificates are a few KB; anything vastly larger than that is not a
// certificate this code needs to finish reading.
const sesCertMaxBody = 64 << 10

// sesFetchTimeout bounds both outbound calls this door makes — fetching the
// signing certificate and confirming a subscription. Neither should ever
// approach it against a healthy AWS endpoint; it exists so a wedged
// far end costs one request this long, not a goroutine forever.
const sesFetchTimeout = 10 * time.Second

// snsCertHost is the only host family a signing certificate may come from.
const snsCertHost = "amazonaws.com"

// validSigningCertURL refuses anything that is not an https URL on an
// amazonaws.com host.
//
// The suffix check is LABEL-AWARE. A bare strings.HasSuffix would accept
// "evilamazonaws.com" — it genuinely ends with the string "amazonaws.com",
// with no dot separating the two, so it is a completely different
// registered domain that merely happens to end the right way. Requiring
// either an exact match or a "."-prefixed suffix is what tells a real AWS
// subdomain apart from that lookalike.
func validSigningCertURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("sns: unparseable SigningCertURL")
	}
	if u.Scheme != "https" {
		return fmt.Errorf("sns: SigningCertURL is not https")
	}
	host := strings.ToLower(u.Hostname())
	if host != snsCertHost && !strings.HasSuffix(host, "."+snsCertHost) {
		return fmt.Errorf("sns: SigningCertURL host %q is not an AWS host", host)
	}
	// A traversal in the path can walk off the certificate route on a host
	// that serves more than certificates.
	if strings.Contains(u.Path, "..") {
		return fmt.Errorf("sns: SigningCertURL path contains a traversal")
	}
	return nil
}

// snsEnvelope is the outer SNS message shape — the fields this door reads
// off of every delivery, notification or confirmation alike. Field names
// and casing match SNS's own JSON exactly; there is no tolerance for a
// renamed field because these are also exactly the fields the signature
// covers (canonicalString below).
type snsEnvelope struct {
	Type             string `json:"Type"`
	MessageID        string `json:"MessageId"`
	Token            string `json:"Token,omitempty"`
	TopicArn         string `json:"TopicArn"`
	Subject          string `json:"Subject,omitempty"`
	Message          string `json:"Message"`
	SubscribeURL     string `json:"SubscribeURL,omitempty"`
	Timestamp        string `json:"Timestamp"`
	SignatureVersion string `json:"SignatureVersion"`
	Signature        string `json:"Signature"`
	SigningCertURL   string `json:"SigningCertURL"`
}

// canonicalString builds the exact byte string SNS signs, per AWS's
// documented format: alternating field name and value, each followed by a
// newline, fields in ALPHABETICAL order, and only the fields that apply to
// this message's Type. Subject is included only when the message actually
// carries one (SNS omits it from the signed string otherwise);
// SubscribeURL/Token belong to confirmation messages only.
func (e snsEnvelope) canonicalString() string {
	var b strings.Builder
	add := func(k, v string) {
		b.WriteString(k)
		b.WriteByte('\n')
		b.WriteString(v)
		b.WriteByte('\n')
	}
	add("Message", e.Message)
	add("MessageId", e.MessageID)
	switch e.Type {
	case "SubscriptionConfirmation", "UnsubscribeConfirmation":
		add("SubscribeURL", e.SubscribeURL)
		add("Timestamp", e.Timestamp)
		add("Token", e.Token)
		add("TopicArn", e.TopicArn)
		add("Type", e.Type)
	default:
		if e.Subject != "" {
			add("Subject", e.Subject)
		}
		add("Timestamp", e.Timestamp)
		add("TopicArn", e.TopicArn)
		add("Type", e.Type)
	}
	return b.String()
}

// handleSESEvents is where SNS delivers every SES send, bounce and
// complaint notification for this deployment.
//
// The checks below run in this exact order, and the order is the whole
// point:
//
//  1. Bound the body. Nothing about an unauthenticated endpoint should read
//     an unbounded amount of attacker-controlled data before anything else
//     has a chance to refuse it.
//  2. Refuse a foreign TopicArn. This runs before ANY network call this
//     handler might make (the certificate fetch in step 4, the subscribe
//     GET in dispatch) — otherwise a stranger's POST decides who this
//     console makes outbound requests to, which is SSRF wearing an
//     AWS-shaped alibi.
//  3. Validate SigningCertURL's shape — https, an amazonaws.com host,
//     label-aware, no path traversal — before it is ever fetched.
//  4. Verify the signature over SNS's canonical string. Nothing past this
//     point trusts a single field of the message, including SubscribeURL,
//     until this has succeeded.
//  5. Dispatch: confirm a subscription, or parse a notification. Anything
//     this deployment deliberately does not act on still answers 200 —
//     SNS retries non-2xx, so refusing an unknown case with a failure
//     status would turn one unrecognised field into an unbounded retry
//     flood against the console.
func (s *Server) handleSESEvents(w http.ResponseWriter, r *http.Request) {
	// 1. Bound the body first.
	r.Body = http.MaxBytesReader(w, r.Body, sesEventMaxBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			jsonError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		jsonError(w, http.StatusBadRequest, "could not read request body")
		return
	}

	var env snsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		jsonError(w, http.StatusBadRequest, "malformed SNS envelope")
		return
	}

	// 2. Refuse a foreign TopicArn before fetching anything. An unconfigured
	// SNSTopicARN ("") never matches — a deployment with no topic set
	// accepts nothing, rather than accepting whatever a caller who also
	// sends "" happens to send.
	if s.cfg.MailDeployment.SNSTopicARN == "" || env.TopicArn != s.cfg.MailDeployment.SNSTopicARN {
		jsonError(w, http.StatusForbidden, "unrecognised SNS topic")
		return
	}

	// 3. Validate SigningCertURL before it is ever fetched.
	if err := validSigningCertURL(env.SigningCertURL); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}

	// 4. Verify the signature before acting on ANY field, including
	// SubscribeURL. snsVerify is the test seam — nil means "do the real
	// verification" (verifySNSSignature, which fetches the certificate over
	// the network). The seam is signature verification ONLY: both checks
	// above already ran unconditionally, for real, regardless of the seam.
	verify := s.snsVerify
	if verify == nil {
		verify = s.verifySNSSignature
	}
	if err := verify(env); err != nil {
		log.Printf("console: ses events: signature verification failed: %v", err)
		jsonError(w, http.StatusForbidden, "signature verification failed")
		return
	}

	// 5. Dispatch.
	switch env.Type {
	case "SubscriptionConfirmation", "UnsubscribeConfirmation":
		// Handled, not ignored: without confirming, SNS never delivers
		// another event to this endpoint.
		ctx, cancel := context.WithTimeout(r.Context(), sesFetchTimeout)
		defer cancel()
		if err := s.confirmSNSSubscription(ctx, env.SubscribeURL); err != nil {
			log.Printf("console: ses events: subscription confirm: %v", err)
			jsonError(w, http.StatusBadGateway, "could not confirm the SNS subscription")
			return
		}
		w.WriteHeader(http.StatusOK)
	case "Notification":
		ev, err := mail.ParseEvent([]byte(env.Message))
		if err != nil {
			// Logged and dropped, not retried: an unparseable or
			// unattributable message will never become parseable by SNS
			// resending the identical bytes, so a non-2xx here would only
			// buy a permanent retry loop.
			log.Printf("console: ses events: parse notification: %v", err)
			w.WriteHeader(http.StatusOK)
			return
		}
		// Recording the per-tenant counts and enforcing the cap/pause is
		// Task 16 (mailcounts.go); this door's job ends at having proven
		// the event is authentic and parsed it.
		_ = ev
		w.WriteHeader(http.StatusOK)
	default:
		// An SES event type this deployment does not act on (SES has more
		// types than the five this package names). Deliberately ignored,
		// so it is a 200 — see the dispatch comment on the handler above.
		w.WriteHeader(http.StatusOK)
	}
}

// confirmSNSSubscription GETs the verified SubscribeURL. It is reached only
// after the enclosing message's signature has verified, which is what makes
// trusting this URL safe: SubscribeURL is itself one of the fields the
// signature covers, so an authentic signature over it means AWS is the one
// who put it there.
func (s *Server) confirmSNSSubscription(ctx context.Context, subscribeURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, subscribeURL, nil)
	if err != nil {
		return fmt.Errorf("sns: building subscribe request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("sns: fetching SubscribeURL: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, sesCertMaxBody))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("sns: SubscribeURL confirm status %d", resp.StatusCode)
	}
	return nil
}

// verifySNSSignature is the real (non-test-seam) verification path: fetch
// the certificate SigningCertURL names — already validated as an
// amazonaws.com https URL by the caller — parse its RSA public key, and
// check the signature over the message's own canonical string.
//
// SNS signs with SHA1withRSA under SignatureVersion "1" (the historical
// default, and what SNS still sends unless a topic opts into version "2",
// SHA256withRSA). Both are verified here; an unrecognised version is
// refused rather than guessed at.
func (s *Server) verifySNSSignature(env snsEnvelope) error {
	ctx, cancel := context.WithTimeout(context.Background(), sesFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.SigningCertURL, nil)
	if err != nil {
		return fmt.Errorf("sns: building cert request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("sns: fetching signing cert: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sns: signing cert fetch status %d", resp.StatusCode)
	}
	certPEM, err := io.ReadAll(io.LimitReader(resp.Body, sesCertMaxBody))
	if err != nil {
		return fmt.Errorf("sns: reading signing cert: %w", err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return fmt.Errorf("sns: signing cert is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("sns: parsing signing cert: %w", err)
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return fmt.Errorf("sns: signing cert public key is not RSA")
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil {
		return fmt.Errorf("sns: signature is not base64: %w", err)
	}
	canon := []byte(env.canonicalString())
	switch env.SignatureVersion {
	case "", "1":
		sum := sha1.Sum(canon)
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA1, sum[:], sig); err != nil {
			return fmt.Errorf("sns: signature verification failed: %w", err)
		}
	case "2":
		sum := sha256.Sum256(canon)
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
			return fmt.Errorf("sns: signature verification failed: %w", err)
		}
	default:
		return fmt.Errorf("sns: unsupported SignatureVersion %q", env.SignatureVersion)
	}
	return nil
}
