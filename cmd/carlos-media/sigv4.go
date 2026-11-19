package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"
	"time"
)

// A stdlib AWS Signature Version 4 signer, for the endpoint drill's two
// signed API calls (ECR GetAuthorizationToken and CloudWatch Logs
// PutLogEvents) made with the foreign user's key. The provider boundary
// keeps the AWS SDK out of cmd/carlos-media (plan 3 Task 13), so this
// is the whole of what the drill needs and no more: a request with an
// empty query, a body known in full, and the headers it sets itself.

// sigv4Algorithm is the only algorithm signed here.
const sigv4Algorithm = "AWS4-HMAC-SHA256"

// sigv4Key is one access key: no session token (the drill's foreign
// user has a long-term key).
type sigv4Key struct {
	AccessKeyID, SecretAccessKey string
}

// signV4 signs req, whose body is body (already set on req), for
// service in region at now: it sets X-Amz-Date and Authorization,
// signing the host and every header req carries. req's URL must have
// an empty query and a path that needs no escaping beyond what it has.
func signV4(req *http.Request, body []byte, key sigv4Key, region, service string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", amzDate)
	scope := amzDate[:8] + "/" + region + "/" + service + "/aws4_request"
	canonical, signed := canonicalRequest(req, body)
	toSign := sigv4Algorithm + "\n" + amzDate + "\n" + scope + "\n" + hexSHA256([]byte(canonical))
	k := hmacSHA256([]byte("AWS4"+key.SecretAccessKey), amzDate[:8])
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", sigv4Algorithm+" Credential="+key.AccessKeyID+"/"+scope+
		", SignedHeaders="+signed+", Signature="+sig)
}

// canonicalRequest is SigV4's canonical request for req and body, and
// its signed header list: the method, the path ("/" when empty), an
// empty query, every header of req plus host, lower-cased, sorted, each
// value trimmed with inner runs of spaces folded, and the body's
// SHA-256.
func canonicalRequest(req *http.Request, body []byte) (canonical, signed string) {
	headers := map[string]string{"host": req.Host}
	if headers["host"] == "" {
		headers["host"] = req.URL.Host
	}
	for name, values := range req.Header {
		lower := strings.ToLower(name)
		if lower == "authorization" {
			continue
		}
		folded := make([]string, len(values))
		for i, v := range values {
			folded[i] = strings.Join(strings.Fields(v), " ")
		}
		headers[lower] = strings.Join(folded, ",")
	}
	names := make([]string, 0, len(headers))
	for n := range headers {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	b.WriteString(req.Method + "\n" + path + "\n" + req.URL.RawQuery + "\n")
	for _, n := range names {
		b.WriteString(n + ":" + headers[n] + "\n")
	}
	signed = strings.Join(names, ";")
	b.WriteString("\n" + signed + "\n" + hexSHA256(body))
	return b.String(), signed
}

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
