package vendor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/inference/wire"
)

const (
	dialTimeout = 10 * time.Second
	tlsTimeout  = 10 * time.Second

	// maxErrorBody is how much of a refusal body is read for its param;
	// maxDrain how much more is discarded so the connection can be reused.
	// A longer body is cut off when the connection closes.
	maxErrorBody = 64 << 10
	maxDrain     = 256 << 10

	maxRequestID  = 128
	maxKey        = 4096
	maxRetryAfter = 24 * time.Hour
)

// HTTPConfig configures the HTTP adapter. Plan 3's key file supplies
// BaseURL, the key and Caps (R11).
type HTTPConfig struct {
	// BaseURL is the API root, such as https://api.openai.com/v1; the
	// adapter posts to BaseURL/chat/completions. Plain http is allowed
	// only to a loopback host, since the key rides in a header.
	BaseURL string
	// Key is read on every Send, so plan 3's key-file watch rotates the
	// key without a restart (R4, §5.1).
	Key  func() string
	Caps wire.Caps
	// Client is optional. Nil gets the default: dial 10 s, TLS handshake
	// 10 s, no overall timeout (Send's ctx bounds the call), no
	// compression, no proxy. A supplied client is copied with no jar, a
	// cloned *http.Transport with compression off, and no redirects
	// (clientFor); any other RoundTripper is refused.
	Client *http.Client
}

// HTTP is the adapter for an OpenAI-compatible chat-completions endpoint.
type HTTP struct {
	endpoint string
	key      func() string
	caps     wire.Caps
	client   *http.Client
}

var _ Vendor = (*HTTP)(nil)

// NewHTTP checks cfg and builds the adapter. Errors name the problem, not
// the key.
func NewHTTP(cfg HTTPConfig) (*HTTP, error) {
	if cfg.Key == nil {
		return nil, errors.New("inference vendor: no key source")
	}
	endpoint, err := chatEndpoint(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	client, err := clientFor(cfg.Client)
	if err != nil {
		return nil, err
	}
	caps := cfg.Caps
	caps.ReasoningEcho = slices.Clone(caps.ReasoningEcho)
	return &HTTP{endpoint: endpoint, key: cfg.Key, caps: caps, client: client}, nil
}

// clientFor makes the client Send uses, so that nothing it carries can add
// a header (F14) or follow a redirect. A supplied client is copied and
// keeps its Timeout. Its Jar is dropped, since a jar adds Cookie. Its
// Transport is cloned with compression off, since compression adds
// Accept-Encoding; a nil Transport gets the default one. Any other
// RoundTripper is refused, because the adapter could not configure it.
func clientFor(supplied *http.Client) (*http.Client, error) {
	if supplied == nil {
		return &http.Client{Transport: defaultTransport(), CheckRedirect: noRedirect}, nil
	}
	c := *supplied
	c.Jar = nil
	c.CheckRedirect = noRedirect
	switch t := supplied.Transport.(type) {
	case nil:
		c.Transport = defaultTransport()
	case *http.Transport:
		clone := t.Clone()
		clone.DisableCompression = true
		c.Transport = clone
	default:
		return nil, errors.New("inference vendor: a supplied client's transport must be nil or an *http.Transport")
	}
	return &c, nil
}

// chatEndpoint checks the base URL and appends the chat path.
func chatEndpoint(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return "", errors.New("inference vendor: base URL is not an absolute http(s) URL")
	}
	switch {
	case u.User != nil:
		return "", errors.New("inference vendor: base URL carries credentials")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return "", errors.New("inference vendor: base URL has a query or fragment")
	case u.Scheme == "https":
	case u.Scheme == "http" && loopback(u.Hostname()):
	case u.Scheme == "http":
		return "", errors.New("inference vendor: plain http is for loopback only")
	default:
		return "", errors.New("inference vendor: base URL is not an absolute http(s) URL")
	}
	return strings.TrimRight(u.String(), "/") + "/chat/completions", nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// defaultTransport dials and handshakes within 10 s each and sets no
// overall timeout: a stream lasts as long as Send's ctx allows. Gzip is off
// (F14): it would add Accept-Encoding, and buffering compressed SSE is
// unwanted. The proxy is off: the base URL is the only hop.
func defaultTransport() *http.Transport {
	d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	return &http.Transport{
		DialContext:         d.DialContext,
		TLSHandshakeTimeout: tlsTimeout,
		DisableCompression:  true,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	}
}

// noRedirect answers a 3xx as itself (so a refusal): following it would
// resend the body and the key to another URL.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (h *HTTP) Caps() wire.Caps {
	c := h.caps
	c.ReasoningEcho = slices.Clone(c.ReasoningEcho)
	return c
}

// Send posts req.Body with exactly Authorization, Content-Type and, for a
// stream, Accept (the transport adds Host and Content-Length). A 2xx is
// returned unread; anything else is a *RefusedError.
func (h *HTTP) Send(ctx context.Context, req Request) (*Response, error) {
	key := h.key()
	if !sendableKey(key) {
		return nil, &unreachableError{cause: errNoKey}
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, h.endpoint, bytes.NewReader(req.Body))
	if err != nil {
		return nil, &unreachableError{cause: err}
	}
	hr.Header = http.Header{
		"Authorization": {"Bearer " + key},
		"Content-Type":  {"application/json"},
		// Present and empty, so the transport sends no User-Agent (F14).
		"User-Agent": {""},
	}
	if req.Stream {
		hr.Header["Accept"] = []string{"text/event-stream"}
	}
	resp, err := h.client.Do(hr)
	if err != nil {
		return nil, &unreachableError{cause: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, refusal(resp)
	}
	return &Response{Body: resp.Body, RequestID: requestID(resp.Header.Get("X-Request-Id"))}, nil
}

// sendableKey is a key that fits a header unchanged: visible ASCII, no
// spaces, bounded. Anything else is never sent.
func sendableKey(k string) bool {
	return k != "" && len(k) <= maxKey && visibleASCII(k)
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// refusal reads what it needs from a non-2xx answer and drops the rest.
func refusal(resp *http.Response) error {
	defer resp.Body.Close()
	head, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrain))
	return &RefusedError{
		Status:     resp.StatusCode,
		RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now()),
		Param:      vendorParam(head),
	}
}

// retryAfter reads delta-seconds or an HTTP date. Anything unreadable, or
// in the past, is 0; anything past a day is a day.
func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if v[0] >= '0' && v[0] <= '9' {
		n, err := strconv.ParseUint(v, 10, 64)
		if errors.Is(err, strconv.ErrRange) || (err == nil && n > uint64(maxRetryAfter/time.Second)) {
			return maxRetryAfter
		}
		if err != nil {
			return 0
		}
		return time.Duration(n) * time.Second
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0
	}
	return min(max(at.Sub(now), 0), maxRetryAfter)
}

// paramName is a field path a client could have written: the gateway may
// echo it (copy: vendor_rejected), so nothing else gets through.
var paramName = regexp.MustCompile(`^[A-Za-z0-9_.\[\]-]{1,64}$`)

func vendorParam(body []byte) string {
	var v struct {
		Error struct {
			Param json.RawMessage `json:"param"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &v) != nil {
		return ""
	}
	var p string
	if json.Unmarshal(v.Error.Param, &p) != nil || !paramName.MatchString(p) {
		return ""
	}
	return p
}

// requestID keeps the vendor's id only when it is safe to store and log.
func requestID(v string) string {
	if len(v) > maxRequestID || !visibleASCII(v) {
		return ""
	}
	return v
}

var errNoKey = errors.New("no usable key")

// unreachableError is ErrUnreachable with its cause kept for errors.Is
// (context.Canceled, say). Its text names the cause only when the cause is
// ours or the context's; a transport error can quote vendor bytes.
type unreachableError struct{ cause error }

func (e *unreachableError) Error() string {
	for _, known := range []error{errNoKey, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(e.cause, known) {
			return fmt.Sprintf("%v: %v", ErrUnreachable, known)
		}
	}
	return ErrUnreachable.Error()
}

func (e *unreachableError) Unwrap() []error { return []error{ErrUnreachable, e.cause} }
