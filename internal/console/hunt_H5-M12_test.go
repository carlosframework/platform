package console

// Hunt H5-M12 (verifier: opus). POST /api/ses/events is unauthenticated. With
// the deployment's (non-secret) TopicArn and a SigningCertURL on the pinned
// regional SNS host, validSigningCertURL accepts any fragment (and any query),
// verifiedCertKey caches by the WHOLE URL string, and the entry is stored
// before the signature is checked. So each distinct fragment is a fresh
// outbound fetch and a new map entry that lives forever, with the URL string
// itself (up to the 256 KiB body ceiling) as the retained key.
//
// Production wiring: the real registered route, snsVerify left nil so the
// real verifySNSSignature -> verifiedCertKey -> fetchVerifiedCertKey path
// runs. Only the network under snsFetchClient is pointed at a local TLS
// listener (hijackFetchClient, the existing seam), and TLS hostname
// verification still runs against sns.eu-west-1.amazonaws.com.

import (
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHunt_H5_M12_FragmentsGrowCertCache(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.MailDeployment.SNSTopicARN = "arn:aws:sns:eu-west-1:1:carlos-mail"
	fx.srv.cfg.MailDeployment.Region = "eu-west-1"
	if fx.srv.snsVerify != nil {
		t.Fatal("test bug: the real signature path must run")
	}

	const regional = "sns.eu-west-1.amazonaws.com"
	tlsDER, tlsLeaf, tlsKey := genLeafCert(t, regional)
	pemDER, _, _ := genLeafCert(t, snsCertDNSName)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pemDER})
	var fetches atomic.Int64
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		w.Write(certPEM)
	}))
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{tlsDER}, PrivateKey: tlsKey}}}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	hijackFetchClient(t, ts.Listener.Addr().String(), tlsLeaf)

	post := func(certURL string) int {
		env := map[string]string{
			"Type": "Notification", "MessageId": "m", "TopicArn": fx.srv.cfg.MailDeployment.SNSTopicARN,
			"Message": "{}", "Timestamp": "2026-10-25T00:00:00Z", "SignatureVersion": "1",
			"Signature": "Ym9ndXM=", "SigningCertURL": certURL,
		}
		b, _ := json.Marshal(env)
		resp := sesPost(t, fx, string(b))
		resp.Body.Close()
		return resp.StatusCode
	}

	const n = 25
	base := "https://" + regional + "/SimpleNotificationService-0123456789abcdef.pem"
	for i := 0; i < n; i++ {
		if code := post(fmt.Sprintf("%s#%d", base, i)); code != http.StatusForbidden {
			t.Fatalf("request %d = %d, want 403 (bogus signature)", i, code)
		}
	}
	// One long fragment: the retained key is the attacker's string.
	long := base + "#" + strings.Repeat("A", 200<<10)
	if code := post(long); code != http.StatusForbidden {
		t.Fatalf("long-fragment request = %d, want 403", code)
	}

	fx.srv.snsCerts.mu.Lock()
	entries, keyBytes := len(fx.srv.snsCerts.keys), 0
	for k := range fx.srv.snsCerts.keys {
		keyBytes += len(k)
	}
	fx.srv.snsCerts.mu.Unlock()

	if entries > 1 || fetches.Load() > 1 {
		t.Fatalf("H5-M12: %d unauthenticated requests with invalid signatures, differing only in the URL fragment, "+
			"caused %d outbound certificate fetches and left %d cache entries retaining %d bytes of attacker-chosen keys "+
			"(want one canonical entry and one fetch)", n+1, fetches.Load(), entries, keyBytes)
	}
}
