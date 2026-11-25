package console

// The console's own outbound client for Slack and webhook connectors (spec
// §5.3). Unlike mailpush, which only ever POSTs to platform hosts it built
// itself, these URLs are typed in by operators and, later, customers, so
// everything about where a POST may go is checked here:
//
//   - the URL is https on 443 with a DNS name and no userinfo, and a Slack
//     connector's host is hooks.slack.com. It is checked when saved and again
//     on every send, so a stored row is never trusted on its own.
//   - the address actually dialled is checked in the dialler's Control hook,
//     after Unmap, so a name that resolves (or rebinds) to loopback, a
//     private or CGNAT range, or the metadata service is refused at the
//     socket, whatever DNS said at save time.
//   - there is no proxy. With one, the dial check would vouch for the proxy
//     and the destination would never be looked at.
//   - redirects are not followed, no connection is kept for the next send,
//     at most 1 KiB of a response body (and 16 KiB of headers) is read, and
//     the whole exchange has 5 seconds.
//   - a failure is reduced to a category (sendErr) here, before anything can
//     store or log it. A *url.Error names the URL, and a Slack or webhook
//     URL's path is its secret.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	alertSendTimeout = 5 * time.Second
	// alertReadLimit is the most of a response read: enough to drain a
	// short reply, never enough to be a cost.
	alertReadLimit = 1 << 10
	slackHookHost  = "hooks.slack.com"
)

// validConnectorURL parses raw as a kind connector's target. Its errors name
// the rule broken and never the URL.
func validConnectorURL(kind, raw string) (*url.URL, error) {
	if kind != alertConnectorSlack && kind != alertConnectorWebhook {
		return nil, fmt.Errorf(alertCopy["url.kind"], kind)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New(alertCopy["url.parse"])
	}
	if u.Scheme != "https" || u.Opaque != "" {
		return nil, errors.New(alertCopy["url.scheme"])
	}
	if u.User != nil {
		return nil, errors.New(alertCopy["url.userinfo"])
	}
	if p := u.Port(); p != "" && p != "443" {
		return nil, errors.New(alertCopy["url.port"])
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New(alertCopy["url.host"])
	}
	if _, err := netip.ParseAddr(host); err == nil || numericLastLabel(host) {
		return nil, errors.New(alertCopy["url.ip"])
	}
	// ASCII only, then an ASCII comparison: strings.EqualFold would let
	// "hooks.\u017flack.com" (long s) or a Kelvin sign stand in for the
	// Slack host.
	if kind == alertConnectorSlack && (!isASCII(host) || strings.ToLower(host) != slackHookHost) {
		return nil, errors.New(alertCopy["url.slack"])
	}
	return u, nil
}

// numericLastLabel is true for a host some resolvers read as an IPv4
// address though netip does not: 127.1, 2130706433, 0x7f000001. A DNS name's
// last label is never all digits, nor hex.
func numericLastLabel(host string) bool {
	host = strings.TrimSuffix(host, ".")
	last := host[strings.LastIndexByte(host, '.')+1:]
	if strings.HasPrefix(strings.ToLower(last), "0x") {
		return true
	}
	for i := 0; i < len(last); i++ {
		if last[i] < '0' || last[i] > '9' {
			return false
		}
	}
	return true
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

var (
	awsMetadata4 = netip.MustParseAddr("169.254.169.254")
	awsMetadata6 = netip.MustParseAddr("fd00:ec2::254")
	// refusedPrefixes are the ranges netip has no predicate for. The v6
	// ones carry, or translate to, a v4 address the v4 checks never see:
	// NAT64 (well-known and local-use), IPv4-compatible, 6to4 and Teredo.
	refusedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),      // this network
		netip.MustParsePrefix("100.64.0.0/10"),  // CGNAT, Tailscale
		netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
		netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
		netip.MustParsePrefix("240.0.0.0/4"),    // reserved, and broadcast
		netip.MustParsePrefix("64:ff9b::/96"),   // NAT64
		netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
		netip.MustParsePrefix("::/96"),          // IPv4-compatible
		netip.MustParsePrefix("2002::/16"),      // 6to4
		netip.MustParsePrefix("2001::/32"),      // Teredo
		netip.MustParsePrefix("fec0::/10"),      // site-local
	}
)

// refusedAddr is true for an address no alert may be sent to: anything not
// on the public internet, Tailscale's CGNAT range and the metadata service.
// The metadata addresses already fall in link-local and ULA; they are named
// so that no later narrowing of those classes can let them through.
func refusedAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() ||
		ip.IsUnspecified() || ip == awsMetadata4 || ip == awsMetadata6 {
		return true
	}
	for _, p := range refusedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// errRefusedAddr is the dialler's refusal; postAlert reports it as
// "refused".
var errRefusedAddr = errors.New("alert dial: address refused")

// newAlertHTTPClient is the client every Slack and webhook send goes
// through. Production passes refusedAddr; only a test passes anything else.
func newAlertHTTPClient(refused func(netip.Addr) bool) *http.Client {
	return newGuardedHTTPClient(refused, alertSendTimeout)
}

// newGuardedHTTPClient is the dial-guarded client behind the alert sends and
// the legal-document fetch: dial-time refusal, no proxy, no redirects, no
// kept connections, and timeout for the whole exchange.
func newGuardedHTTPClient(refused func(netip.Addr) bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		// Control runs on the address being connected to, after any DNS
		// answer, so a name that rebinds between save and send is caught.
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errRefusedAddr
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || refused(ip.Unmap()) {
				return errRefusedAddr
			}
			return nil
		},
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: timeout,
			ForceAttemptHTTP2:   true,
			// No idle connection to a host a tenant chose outlives its send,
			// HTTP/2 included. Alerts are rare; a fresh dial each time also
			// means every send passes Control again.
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 16 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       timeout,
	}
}

// sendErr is a failed send reduced to something safe to store and show:
// "refused", "timeout", "connect", "tls", "status <N>" or "invalid". The
// empty sendErr is success.
type sendErr string

// postAlert POSTs body to raw with hdr set (Content-Type defaults to JSON).
// It does not wrap, return or log the client's error, which names the URL.
func postAlert(ctx context.Context, c *http.Client, kind, raw string, body []byte, hdr map[string]string) sendErr {
	u, err := validConnectorURL(kind, raw)
	if err != nil {
		return "invalid"
	}
	// The request carries the URL that was validated, not a re-parse of it.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "", bytes.NewReader(body))
	if err != nil {
		return "invalid"
	}
	req.URL = u
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return sendErrOf(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, alertReadLimit))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return sendErr(fmt.Sprintf("status %d", resp.StatusCode))
	}
	return ""
}

// sendErrOf maps a client error to its category. The refusal is checked
// first: it is a dial error, and must not read as an ordinary "connect".
func sendErrOf(err error) sendErr {
	var (
		netErr    net.Error
		recordErr tls.RecordHeaderError
		alertErr  tls.AlertError
		verifyErr *tls.CertificateVerificationError
		authErr   x509.UnknownAuthorityError
		hostErr   x509.HostnameError
		certErr   x509.CertificateInvalidError
	)
	switch {
	case errors.Is(err, errRefusedAddr):
		return "refused"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &verifyErr), errors.As(err, &recordErr), errors.As(err, &alertErr),
		errors.As(err, &authErr), errors.As(err, &hostErr), errors.As(err, &certErr):
		return "tls"
	}
	return "connect"
}
