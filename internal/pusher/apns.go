package pusher

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/pushsubmit"
)

// Apple's provider API hosts (design §5, "The connection"), on port 443.
const (
	ProductionURL  = "https://api.push.apple.com"
	DevelopmentURL = "https://api.sandbox.push.apple.com"
)

// appleDeadline is each request's deadline at Apple.
const appleDeadline = 15 * time.Second

// maxAppleBody bounds what the pusher reads of Apple's answer.
const maxAppleBody = 4 << 10

// Reply is Apple's answer to one push: its HTTP status, the apns-id it
// answered with, its reason on a refusal, and on a 410 its timestamp in
// milliseconds.
type Reply struct {
	Status    int
	APNsID    string
	Reason    string
	Timestamp int64
}

// APNs sends one push to Apple, signed with token, on k's connection. An
// error is no answer from Apple: a dial, TLS, timeout or stream failure,
// including one after the request was written. Its text never carries the
// device token (the URL's path) or the payload.
type APNs interface {
	Push(ctx context.Context, k *Key, token string, req pushsubmit.SendRequest, payload []byte) (Reply, error)
}

// connKey is a connection pool's whole configuration (spec §11 item 5,
// option (c), ruled by Paul 2026-11-20): Apple binds a connection to the
// key that first authenticated on it, and fixes its team-to-topic mapping
// when it opens. So a pool is never shared by two signing identities, two
// environments or two topic sets.
type connKey struct {
	id     identity
	env    string
	topics string
}

// connKeyOf is the one function that says which pool a key's requests
// travel on. apnsClient.acquire is the only way to obtain a transport, and
// it asks this; TestConnectionFollowsConnKey is its guard.
func connKeyOf(k *Key) connKey {
	return connKey{id: k.identity(), env: k.Env, topics: strings.Join(k.Topics, " ")}
}

// pool is one connKey's transport, and the requests using it.
type pool struct {
	client   *http.Client
	tr       *http.Transport
	inflight int
	retired  bool
}

// apnsClient is the production APNs: one HTTP/2 transport per connKey,
// each keeping one long-lived connection to Apple, as Apple asks.
type apnsClient struct {
	// baseURL is Apple's host for an environment; nil is the constants.
	baseURL func(env string) string
	// tlsConfig is the TLS client config to clone; nil is the system roots.
	tlsConfig *tls.Config
	// dial, when set, replaces the dialer (tests).
	dial func(ctx context.Context, network, addr string) (net.Conn, error)

	mu    sync.Mutex
	pools map[connKey]*pool
	// live is the connKeys of the last Sync; nil before the first. A
	// request that read the configuration before a reload can still ask
	// for a pool Sync retired: it gets one that is retired already, so
	// its connection closes when it ends rather than staying open with a
	// configuration that is gone.
	live map[connKey]bool
}

func newAPNsClient() *apnsClient { return &apnsClient{pools: map[connKey]*pool{}} }

func (c *apnsClient) base(env string) string {
	if c.baseURL != nil {
		return c.baseURL(env)
	}
	if env == pushsubmit.EnvDevelopment {
		return DevelopmentURL
	}
	return ProductionURL
}

// acquire is k's pool, made if it has none. The pool is held until release.
func (c *apnsClient) acquire(k *Key) *pool {
	ck := connKeyOf(k)
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pools[ck]
	if p == nil {
		p = c.newPool()
		if c.live != nil && !c.live[ck] {
			p.retired = true
		} else {
			c.pools[ck] = p
		}
	}
	p.inflight++
	return p
}

// release ends one request's hold on p. A retired pool's connections are
// closed when its last request ends.
func (c *apnsClient) release(p *pool) {
	c.mu.Lock()
	p.inflight--
	closeNow := p.retired && p.inflight == 0
	c.mu.Unlock()
	if closeNow {
		closeRetired(p.tr)
	}
}

// retiredCloseAfter are the delays at which a retired pool's idle
// connections are closed again. An HTTP/2 connection counts a stream as
// active until its read loop has seen the stream end, which can come just
// after the request returned; a single CloseIdleConnections then misses
// it, and with no idle timeout the connection would stay open for good.
var retiredCloseAfter = []time.Duration{0, 100 * time.Millisecond, time.Second, 5 * time.Second, 30 * time.Second}

// closeRetired closes tr's idle connections now and at each of
// retiredCloseAfter. Nothing uses tr again, so every connection it holds
// is idle once its last stream ends.
func closeRetired(tr *http.Transport) {
	for _, d := range retiredCloseAfter {
		if d == 0 {
			tr.CloseIdleConnections()
			continue
		}
		time.AfterFunc(d, tr.CloseIdleConnections)
	}
}

// Sync keeps the pools of keys' connKeys and retires every other: a key
// whose identity, environment or topic set changed gets a new pool on its
// next request, and the old pool's connections are closed once no request
// is using them. ConfWatch calls it on every good load.
func (c *apnsClient) Sync(keys []*Key) {
	keep := map[connKey]bool{}
	for _, k := range keys {
		keep[connKeyOf(k)] = true
	}
	var idle []*http.Transport
	c.mu.Lock()
	c.live = keep
	for ck, p := range c.pools {
		if keep[ck] {
			continue
		}
		delete(c.pools, ck)
		p.retired = true
		if p.inflight == 0 {
			idle = append(idle, p.tr)
		}
	}
	c.mu.Unlock()
	for _, tr := range idle {
		closeRetired(tr)
	}
}

func (c *apnsClient) newPool() *pool {
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.tlsConfig != nil {
		tlsConf = c.tlsConfig.Clone()
		if tlsConf.MinVersion < tls.VersionTLS12 {
			tlsConf.MinVersion = tls.VersionTLS12
		}
	}
	dial := c.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	var protos http.Protocols
	protos.SetHTTP2(true) // Apple's provider API is HTTP/2 only
	tr := &http.Transport{
		// No Proxy: the pusher reaches Apple directly, and its unit
		// allows nothing else.
		DialContext:         dial,
		TLSClientConfig:     tlsConf,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
		Protocols:           &protos,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: 60 * time.Second,
			PingTimeout:     15 * time.Second,
		},
		// Apple asks providers to keep the connection open.
		IdleConnTimeout:     0,
		MaxIdleConnsPerHost: 1,
	}
	return &pool{tr: tr, client: &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// errNoAnswer is a push Apple did not answer. Its text is the transport's
// own failure, never the request's URL.
type errNoAnswer struct{ cause error }

func (e errNoAnswer) Error() string { return "apns: no answer: " + e.cause.Error() }
func (e errNoAnswer) Unwrap() error { return e.cause }

// Push sends one push to Apple (design §5, "Headers sent to Apple").
func (c *apnsClient) Push(ctx context.Context, k *Key, token string, req pushsubmit.SendRequest, payload []byte) (Reply, error) {
	p := c.acquire(k)
	defer c.release(p)
	ctx, cancel := context.WithTimeout(ctx, appleDeadline)
	defer cancel()
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base(k.Env)+"/3/device/"+req.DeviceToken, bytes.NewReader(payload))
	if err != nil {
		return Reply{}, errNoAnswer{errors.New("the request could not be built")}
	}
	h := hreq.Header
	h.Set("authorization", "bearer "+token)
	h.Set("apns-topic", req.Topic)
	h.Set("apns-push-type", req.PushType)
	h.Set("apns-priority", strconv.Itoa(req.Priority))
	if req.CollapseID != "" {
		h.Set("apns-collapse-id", req.CollapseID)
	}
	if req.Expiration != nil {
		h.Set("apns-expiration", strconv.FormatInt(*req.Expiration, 10))
	}
	if req.APNsID != "" {
		h.Set("apns-id", req.APNsID)
	}
	h.Set("content-type", "application/json")
	resp, err := p.client.Do(hreq)
	if err != nil {
		// *url.Error's text quotes the URL, whose path is the device
		// token: only the cause below it is kept.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return Reply{}, errNoAnswer{err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAppleBody))
	if err != nil {
		// The status arrived, the body did not: Apple's answer is not
		// whole, so it is not passed on as one.
		return Reply{}, errNoAnswer{errors.New("the answer's body did not arrive")}
	}
	r := Reply{Status: resp.StatusCode, APNsID: resp.Header.Get("apns-id")}
	if len(bytes.TrimSpace(body)) > 0 {
		var ans struct {
			Reason    string `json:"reason"`
			Timestamp int64  `json:"timestamp"`
		}
		if json.Unmarshal(body, &ans) == nil {
			r.Reason, r.Timestamp = ans.Reason, ans.Timestamp
		}
	}
	return r, nil
}
