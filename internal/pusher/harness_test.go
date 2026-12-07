package pusher

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/pushsubmit"
)

// Test identities. The account is a sqid's shape; the key is generated in
// each test and never committed.
const (
	testAcct   = "kqyvzx"
	testApp    = "equipo"
	testHost   = "lagged.equipo.oficina.works"
	testTeam   = "9U4A84C4WK"
	testKeyID  = "NS36T57NS4"
	testKeyID2 = "AB12CD34EF"
	testBundle = "works.oficina.equipo"
	// distinctive, so a log search for them cannot miss
	testToken      = "c0ffee00deadbeef0badf00d5ca1ab1e0ddba11c0ffee00deadbeef0badf00d5"
	testPayloadTag = "zq-payload-canary-71"
)

// noOwnerCheck lets a test's files, owned by the test's user, pass the
// root:carlos-pusher check.
func noOwnerCheck(t *testing.T) {
	t.Helper()
	prev := ownerCheck
	ownerCheck = func(os.FileInfo) error { return nil }
	t.Cleanup(func() { ownerCheck = prev })
}

// genP8 is a fresh P-256 key as Apple ships one: PEM "PRIVATE KEY",
// PKCS #8.
func genP8(t *testing.T) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), priv
}

// writeFile writes b at dir/name, mode 0640, replacing what was there
// with a new inode, as `install` does.
func writeFile(t *testing.T, dir, name string, b []byte) {
	t.Helper()
	tmp := filepath.Join(dir, "."+name+".tmp")
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

// armDir is a key directory with one key, testKeyID, and conf as its
// grant file. It returns the directory and the key's private half.
func armDir(t *testing.T, conf string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	noOwnerCheck(t)
	dir := t.TempDir()
	p8, priv := genP8(t)
	writeFile(t, dir, "AuthKey_"+testKeyID+".p8", p8)
	writeFile(t, dir, ConfName, []byte(conf))
	return dir, priv
}

// equipoConf is the runbook's file, with the test account.
var equipoConf = "key " + testKeyID + " " + testTeam + " production " + testBundle + "\n" +
	"grant " + testAcct + "/" + testApp + " " + testBundle + "\n"

// lines is a captured journal.
type lines struct {
	mu sync.Mutex
	l  []string
}

func (c *lines) logf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.l = append(c.l, fmt.Sprintf(format, args...))
}

func (c *lines) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.l...)
}

func (c *lines) count(sub string) int {
	n := 0
	for _, l := range c.all() {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// clock is a fake clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// seenReq is one request the fake Apple received.
type seenReq struct {
	conn   string
	path   string
	header http.Header
	body   []byte
	kid    string
	token  string
}

// fakeApple is an HTTP/2 APNs. It binds each connection to the first kid
// it sees on it, answering 403 UnrelatedKeyIdInToken to any other, and
// fixes the connection's topics when it binds (from portal, the topics
// Apple's portal gives each key at that moment), answering 400
// TopicDisallowed to any other: Apple's two connection rules (round 1
// P1-1, round 2 P1-1). answer decides every other answer.
type fakeApple struct {
	srv *httptest.Server

	mu       sync.Mutex
	portal   map[string][]string // kid -> topics
	bound    map[string]string   // conn -> kid
	topics   map[string][]string // conn -> topics, fixed at bind
	opened   []string
	closed   map[string]bool
	closedCh chan struct{}
	reqs     []seenReq
	answer   func(r seenReq) (status int, reason string, ts int64)
	blockFor func(r seenReq) bool
}

type connCtxKey struct{}

func newFakeApple(t *testing.T) *fakeApple {
	t.Helper()
	f := &fakeApple{portal: map[string][]string{}, bound: map[string]string{}, topics: map[string][]string{}, closed: map[string]bool{}, closedCh: make(chan struct{}, 1)}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.EnableHTTP2 = true
	f.srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, connCtxKey{}, c.RemoteAddr().String())
	}
	f.srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch s {
		case http.StateNew:
			f.opened = append(f.opened, c.RemoteAddr().String())
		case http.StateClosed, http.StateHijacked:
			f.closed[c.RemoteAddr().String()] = true
			select {
			case f.closedCh <- struct{}{}:
			default:
			}
		}
	}
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeApple) setPortal(kid string, topics ...string) {
	f.mu.Lock()
	f.portal[kid] = topics
	f.mu.Unlock()
}

// client is an APNs client that trusts the fake and sends both
// environments to it.
func (f *fakeApple) client() *apnsClient {
	c := newAPNsClient()
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	c.tlsConfig = &tls.Config{RootCAs: pool}
	c.baseURL = func(string) string { return f.srv.URL }
	return c
}

func (f *fakeApple) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	conn, _ := r.Context().Value(connCtxKey{}).(string)
	tok := strings.TrimPrefix(r.Header.Get("authorization"), "bearer ")
	kid := jwtKid(tok)
	sr := seenReq{conn: conn, path: r.URL.Path, header: r.Header.Clone(), body: body, kid: kid, token: tok}
	f.mu.Lock()
	f.reqs = append(f.reqs, sr)
	bound, ok := f.bound[conn]
	if !ok {
		f.bound[conn] = kid
		f.topics[conn] = append([]string(nil), f.portal[kid]...)
		bound = kid
	}
	topics := f.topics[conn]
	answer, block := f.answer, f.blockFor
	f.mu.Unlock()
	w.Header().Set("apns-id", "0a6f8c1e-6c1b-4b8e-9d3c-2f0a1b2c3d4e")
	if block != nil && block(sr) {
		<-r.Context().Done()
		return
	}
	if bound != kid {
		reply(w, http.StatusForbidden, "UnrelatedKeyIdInToken", 0)
		return
	}
	topic := pushsubmit.Bundle(r.Header.Get("apns-topic"))
	allowed := false
	for _, t := range topics {
		if t == topic {
			allowed = true
		}
	}
	if !allowed {
		reply(w, http.StatusBadRequest, "TopicDisallowed", 0)
		return
	}
	status, reason, ts := http.StatusOK, "", int64(0)
	if answer != nil {
		status, reason, ts = answer(sr)
	}
	if status == -1 {
		panic(http.ErrAbortHandler) // resets the stream
	}
	reply(w, status, reason, ts)
}

func reply(w http.ResponseWriter, status int, reason string, ts int64) {
	if reason == "" {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	if ts != 0 {
		fmt.Fprintf(w, `{"reason":%q,"timestamp":%d}`, reason, ts)
		return
	}
	fmt.Fprintf(w, `{"reason":%q}`, reason)
}

func (f *fakeApple) requests() []seenReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seenReq(nil), f.reqs...)
}

func (f *fakeApple) conns() (opened []string, closed map[string]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := map[string]bool{}
	for k, v := range f.closed {
		c[k] = v
	}
	return append([]string(nil), f.opened...), c
}

func (f *fakeApple) setAnswer(a func(r seenReq) (int, string, int64)) {
	f.mu.Lock()
	f.answer = a
	f.mu.Unlock()
}

// jwtKid is the kid of a provider token's header, or "".
func jwtKid(tok string) string {
	h, _, ok := strings.Cut(tok, ".")
	if !ok {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(h)
	if err != nil {
		return ""
	}
	var v struct {
		Kid string `json:"kid"`
	}
	_ = json.Unmarshal(raw, &v)
	return v.Kid
}

// rig is a pusher over a key directory and the fake Apple.
type rig struct {
	dir   string
	priv  *ecdsa.PrivateKey
	apple *fakeApple
	apns  *apnsClient
	watch *ConfWatch
	p     *Pipeline
	clk   *clock
	log   *lines
}

func newRig(t *testing.T, conf string) *rig {
	t.Helper()
	dir, priv := armDir(t, conf)
	apple := newFakeApple(t)
	apple.setPortal(testKeyID, testBundle)
	r := &rig{dir: dir, priv: priv, apple: apple, apns: apple.client(), clk: newClock(), log: &lines{}}
	r.watch = OpenConfWatch(dir, r.log.logf, r.apns.Sync)
	r.p = NewPipeline(r.watch, r.apns, r.log.logf)
	r.p.now = r.clk.now
	return r
}

// push is the instance's alert to testToken, stamped as testHost.
func push() pushsubmit.SendRequest {
	return pushsubmit.SendRequest{
		Account: testAcct, App: testApp, Host: testHost,
		Request: pushsubmit.Request{
			DeviceToken: testToken, Topic: testBundle, PushType: "alert", Priority: 10,
			Environment: "production",
			Payload:     json.RawMessage(`{"aps": {"alert": {"title": "<b>` + testPayloadTag + `</b>"}}}`),
		},
	}
}

// send posts req to the pipeline and returns the status, the decoded
// answer and Retry-After.
func (r *rig) send(t *testing.T, req pushsubmit.SendRequest) (int, pushsubmit.Answer, string) {
	t.Helper()
	return r.sendCtx(t, context.Background(), req)
}

func (r *rig) sendCtx(t *testing.T, ctx context.Context, req pushsubmit.SendRequest) (int, pushsubmit.Answer, string) {
	t.Helper()
	body, err := pushsubmit.Encode(req)
	if err != nil {
		t.Fatal(err)
	}
	return r.sendRaw(t, ctx, body)
}

func (r *rig) sendRaw(t *testing.T, ctx context.Context, body []byte) (int, pushsubmit.Answer, string) {
	t.Helper()
	hreq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/send", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	r.p.ServeHTTP(rec, hreq)
	var ans pushsubmit.Answer
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
		t.Fatalf("answer %d is not JSON: %q", rec.Code, rec.Body.String())
	}
	return rec.Code, ans, rec.Header().Get("Retry-After")
}

// waitClosed waits until the fake has seen conn close.
func (f *fakeApple) waitClosed(t *testing.T, step, conn string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		if _, closed := f.conns(); closed[conn] {
			return
		}
		select {
		case <-f.closedCh:
		case <-timeout:
			t.Fatalf("%s: the old connection was not closed", step)
		}
	}
}
