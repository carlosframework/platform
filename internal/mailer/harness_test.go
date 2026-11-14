package mailer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"

	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const (
	tAcct   = "abcxyz"
	tApp    = "docs"
	tHost   = "a.docs.example.com"
	tDomain = "docs.example.com"
	tFrom   = "hello@docs.example.com"
	tRegion = "eu-west-1"
)

// fakeSES records every SendEmail and answers as told.
type fakeSES struct {
	mu    sync.Mutex
	calls []*sesv2.SendEmailInput
	err   error
	block chan struct{} // when set, SendEmail waits on it
}

func (f *fakeSES) SendEmail(ctx context.Context, in *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	f.mu.Lock()
	f.calls = append(f.calls, in)
	n, err, block := len(f.calls), f.err, f.block
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	if err != nil {
		return nil, err
	}
	return &sesv2.SendEmailOutput{MessageId: aws.String(fmt.Sprintf("ses-%d", n))}, nil
}

func (f *fakeSES) n() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func (f *fakeSES) last() *sesv2.SendEmailInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

// harness is one mailer over a DirStore holding a route on this box, a
// switched app sender and a verified domain, with a fake SES and a clock.
type harness struct {
	t       *testing.T
	store   *release.DirStore
	wrapped release.Store // what the mailer is handed as its store, before the wrapper
	ses     *fakeSES
	m       *Mailer
	h       http.Handler
	now     time.Time
	keyPath string
	logs    *logBuf
	builds  []Key
}

type logBuf struct {
	mu    sync.Mutex
	lines []string
}

func (l *logBuf) add(f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(f, a...))
}

func (l *logBuf) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// noOwnerCheck stands in for root:carlos-mailer, which a test cannot chown.
func noOwnerCheck(t *testing.T) {
	t.Helper()
	prev := keyOwnerCheck
	keyOwnerCheck = func(os.FileInfo) error { return nil }
	t.Cleanup(func() { keyOwnerCheck = prev })
}

func writeKeys(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
}

type harnessOpt func(*harnessCfg)

type harnessCfg struct {
	scope  provision.BoxScope
	record *provision.Record // nil: the default record
	sender map[string]any
	domain map[string]any
	extra  map[string]map[string]any // more domain records, by domain
	store  func(release.Store) release.Store
}

func defaultRecord() provision.Record {
	return provision.Record{Schema: 1, Host: tHost, Slug: "a", App: tApp, Account: tAcct, Region: "ie", Channel: "stable",
		CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
}

func defaultSender() map[string]any {
	return map[string]any{
		"id":         mailwire.SenderAppID,
		"declared":   map[string]any{"from": tFrom},
		"grant":      map[string]any{"domains": []string{tDomain}, "daily_cap": 1000},
		"submission": map[string]any{"on": true, "at": "2026-11-13T00:00:00Z"},
	}
}

func defaultDomain() map[string]any {
	return map[string]any{
		"domain": tDomain, "apps": []string{tApp},
		"regions": map[string]any{tRegion: map[string]any{
			"identity_arn": "arn:aws:ses:eu-west-1:1:identity/" + tDomain, "config_set": "carlos-" + tAcct, "status": "verified"}},
	}
}

func putJSON(t *testing.T, s release.Store, key string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	_, etag, _ := s.Get(context.Background(), key)
	if _, err := s.Put(context.Background(), key, b, etag); err != nil {
		t.Fatal(err)
	}
}

func newHarness(t *testing.T, opts ...harnessOpt) *harness {
	t.Helper()
	noOwnerCheck(t)
	cfg := harnessCfg{scope: provision.BoxScope{Region: "ie"}, sender: defaultSender(), domain: defaultDomain()}
	for _, o := range opts {
		o(&cfg)
	}
	h := &harness{t: t, store: release.NewDirStore(t.TempDir()), ses: &fakeSES{},
		now: time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC), logs: &logBuf{}}
	rec := defaultRecord()
	if cfg.record != nil {
		rec = *cfg.record
	}
	if rec.Host != "" {
		putJSON(t, h.store, provision.RecordKey(rec.Account, rec.App, tHost), rec)
	}
	if cfg.sender != nil {
		putJSON(t, h.store, mailwire.SenderKey(tAcct, tApp, mailwire.SenderAppID), cfg.sender)
	}
	if cfg.domain != nil {
		putJSON(t, h.store, mailwire.DomainKey(tAcct, tDomain), cfg.domain)
	}
	for d, rec := range cfg.extra {
		putJSON(t, h.store, mailwire.DomainKey(tAcct, d), rec)
	}
	h.wrapped = h.store
	if cfg.store != nil {
		h.wrapped = cfg.store(h.store)
	}
	h.keyPath = filepath.Join(t.TempDir(), "keys")
	writeKeys(t, h.keyPath, "AKIDOLD secret-old 2026-11-01T00:00:00Z\n")
	keys, err := OpenKeyFile(h.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	counter, err := OpenCounter(t.TempDir(), h.now, h.logs.add)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(context.Background(), Options{
		Scope: cfg.scope, MailRegion: tRegion, Keys: keys, Counter: counter, Logf: h.logs.add,
		Now: func() time.Time { return h.now },
		Clients: func(_ context.Context, k Key) (SES, release.Store, error) {
			h.builds = append(h.builds, k)
			return h.ses, h.wrapped, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	h.h = NewHandler(m, m.Healthy)
	return h
}

func message(from string) string {
	return "From: Docs <" + from + ">\r\nTo: Someone <x@example.org>\r\nSubject: hi\r\n\r\nbody\r\n"
}

func (h *harness) request(mut ...func(*mailsubmit.SendRequest)) mailsubmit.SendRequest {
	req := mailsubmit.SendRequest{Account: tAcct, App: tApp, Host: tHost, From: tFrom, To: []string{"x@example.org"}, Raw: []byte(message(tFrom))}
	for _, f := range mut {
		f(&req)
	}
	return req
}

type sent struct {
	status     int
	ans        mailsubmit.Answer
	retryAfter string
}

func (h *harness) send(req mailsubmit.SendRequest) sent {
	h.t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		h.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/send", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.h.ServeHTTP(w, r)
	var ans mailsubmit.Answer
	_ = json.Unmarshal(w.Body.Bytes(), &ans)
	return sent{status: w.Code, ans: ans, retryAfter: w.Header().Get("Retry-After")}
}

func (h *harness) want(got sent, status int, code string) {
	h.t.Helper()
	if got.status != status || got.ans.Code != code {
		h.t.Fatalf("got %d %+v (Retry-After %q), want %d %s", got.status, got.ans, got.retryAfter, status, code)
	}
}

// addApp puts a route on this box and a switched app sender for app, at
// host. The harness's domain record must list the app.
func (h *harness) addApp(app, host string) {
	h.t.Helper()
	rec := defaultRecord()
	rec.App, rec.Host = app, host
	putJSON(h.t, h.store, provision.RecordKey(tAcct, app, host), rec)
	putJSON(h.t, h.store, mailwire.SenderKey(tAcct, app, mailwire.SenderAppID), defaultSender())
}

// forApp is a request mutator sending as app from host.
func forApp(app, host string) func(*mailsubmit.SendRequest) {
	return func(r *mailsubmit.SendRequest) { r.App, r.Host = app, host }
}

// sendWithin is send for a request that must be answered at once (a
// refusal at a limit): if it is still waiting after 3 s it was let through
// to a blocked SES, and the test fails rather than hangs.
func (h *harness) sendWithin(req mailsubmit.SendRequest) sent {
	h.t.Helper()
	done := make(chan sent, 1)
	go func() { done <- h.send(req) }()
	select {
	case got := <-done:
		return got
	case <-time.After(3 * time.Second):
		if h.ses.block != nil {
			close(h.ses.block)
			h.ses.block = nil
		}
		h.t.Fatal("a send that should have been refused at once reached SES")
		return sent{}
	}
}
