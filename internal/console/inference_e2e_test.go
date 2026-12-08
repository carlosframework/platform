package console

// Plan 4 Task 11: the end-to-end test of spec §17. It drives the real loop:
// the console's doors over HTTP, a gateway assembled in process from plan 1
// and plan 2 packages as plan 3's serve assembles it (serve is root main
// and cannot be imported), plan 1's scripted vendor (vendortest, R19) and
// the console's release.DirStore as the deployment bucket. No AWS is in
// reach (§11).
//
// One fake clock drives the console (s.inferenceNow), the reader
// (ReaderConfig.Now) and the gateway (Config.Now) (preflight F13). The
// reader is stepped with ReadOnce (R3), except in step 5, where the
// production wiring, Run with the gateway as its Cutter, has to end a
// stream that ReadOnce never cuts.

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/creds"
	inferencestore "github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
	"github.com/carlosframework/platform/internal/inferencebox"
)

// The prices the operator sets, and what §17's requests are charged in
// micro-units of eur: tokens x price per 1M tokens / 1M, rounded up once
// (store.Charge). Neither script reports cached tokens.
const (
	e2eInputPrice  = 2_500_000  // "2.50" eur per 1M input tokens
	e2eOutputPrice = 10_000_000 // "10.00" eur per 1M output tokens

	// Step 3: 1,000 input and 200 output tokens.
	e2eCharge3 = (1000*e2eInputPrice + 200*e2eOutputPrice) / 1_000_000 // 4,500
	// Step 5: 3,000 input and 700 output tokens.
	e2eCharge5 = (3000*e2eInputPrice + 700*e2eOutputPrice) / 1_000_000 // 14,500

	e2eCredit      = 10_000_000 // step 1's 10.00 eur
	e2eLaterCredit = 2_500_000  // step 6's credit on the recovered console (preflight F26)
)

// The test's bounds. Nothing in it waits without one, so a hung gateway or
// console fails the test instead of holding CI to the package timeout.
const (
	// e2eWait bounds each wait on the loop (the cut, Run's return, the
	// settlement) and each cleanup's join.
	e2eWait = 10 * time.Second
	// e2eHTTPWait bounds each plain HTTP call, the body read included. It
	// is above the console doors' own 20 s publication budget.
	e2eHTTPWait = 30 * time.Second
	// e2eStreamWait is step 5's stream deadline, from the request to the
	// cut. It is longer than everything inside it (an HTTP call per door,
	// then e2eWait for the cut), so the cut is judged by e2eWait and an end
	// at this deadline is never taken for a cut.
	e2eStreamWait = 2*e2eHTTPWait + e2eWait
)

// inferenceE2E is the console (inferenceCustFx: account opsco with apps
// shop and blog, sealing, the owner's CLI token), a system operator's CLI
// token, a second account othco, and the in-process gateway on the same
// bucket and clock.
type inferenceE2E struct {
	*inferenceCustFx
	opTok  string
	fake   *vendortest.Fake
	gst    *inferencestore.Store
	reader *authority.Reader
	gw     *inference.Server
	gts    *httptest.Server
}

// e2eLog keeps the reader's and the gateway's log lines and prints them
// only when the test fails. Goroutines may log after the test returns, so
// it never calls t.Logf from them.
type e2eLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *e2eLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func newInferenceE2E(t *testing.T) *inferenceE2E {
	t.Helper()
	ctx := context.Background()
	f := newInferenceCustFx(t)
	f.srv.cfg.SystemOperators = []string{inferenceTestOperator}
	f.app(t, "blog")
	inferenceAccount(t, f.st, "othco")
	e := &inferenceE2E{inferenceCustFx: f, opTok: mintUserToken(t, f.st, inferenceTestOperator, time.Now())}

	logs := &e2eLog{}
	t.Cleanup(func() {
		if t.Failed() {
			logs.mu.Lock()
			defer logs.mu.Unlock()
			t.Logf("gateway log:\n%s", strings.Join(logs.lines, "\n"))
		}
	})

	// The gateway, as plan 3's serve composes it (inferencebox/serve.go run).
	gst, err := inferencestore.Open(ctx, filepath.Join(t.TempDir(), "inference.db"), inferencestore.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gst.Close() })
	e.gst = gst
	e.fake = vendortest.New(t)
	e.reader, err = authority.NewReader(authority.ReaderConfig{
		Store:    inferencebox.NewBucket(f.rel),
		Pub:      f.srv.cfg.Key.Public().(ed25519.PublicKey),
		BoxLabel: f.srv.cfg.InferenceBox,
		State:    gst,
		Now:      f.clock.Now,
		Logf:     logs.logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.gw, err = inference.NewServer(inference.Config{
		Authority: e.reader,
		Store:     gst,
		Vendors:   map[string]vendor.Vendor{"fake": e.fake.Vendor(wire.Caps{})},
		Now:       f.clock.Now,
		BoxLabel:  f.srv.cfg.InferenceBox,
		Logf:      logs.logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.gw.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	e.gts = httptest.NewServer(e.gw.Handler())
	// httptest's Close waits for every handler: bounded, so a hung one
	// fails the test here instead of hanging it.
	t.Cleanup(func() { e2eBounded(t, "closing the gateway's listener", e.gts.Close) })
	// Before the listener closes: wait for any upstream still open, so no
	// settlement outlives the store.
	t.Cleanup(func() {
		dctx, cancel := context.WithTimeout(context.Background(), e2eWait)
		defer cancel()
		e2eBounded(t, "draining the gateway", func() { e.gw.Drain(dctx) })
	})
	return e
}

// e2eBounded runs f and waits for it at most e2eWait. A cleanup that would
// block forever reports it and returns instead; f's goroutine is then left
// behind, and the test has already failed.
func e2eBounded(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	timer := time.NewTimer(e2eWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Errorf("cleanup: %s did not finish within %s", what, e2eWait)
	}
}

// e2eReq is one HTTP call with bearer, bounded by e2eHTTPWait from the
// request to the last byte of the answer.
func e2eReq(t *testing.T, method, url, bearer, body string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), e2eHTTPWait)
	defer cancel()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%s %s: reading the answer: %v", method, url, err)
	}
	return res.StatusCode, string(out)
}

// gwDo calls the gateway with bearer.
func (e *inferenceE2E) gwDo(t *testing.T, method, path, bearer, body string) (int, string) {
	t.Helper()
	return e2eReq(t, method, e.gts.URL+path, bearer, body)
}

// e2eGwCode is a gateway refusal's error.code.
func e2eGwCode(t *testing.T, body string) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("gateway answer %q is not an error envelope: %v", body, err)
	}
	return env.Error.Code
}

// e2eOpDo is an operator door on the console behind ts.
func e2eOpDo(t *testing.T, ts *httptest.Server, tok, method, path, body string) (int, string) {
	t.Helper()
	return e2eReq(t, method, ts.URL+path, tok, body)
}

// read is ReadOnce, which must install the object.
func (e *inferenceE2E) read(t *testing.T, what string) {
	t.Helper()
	if err := e.reader.ReadOnce(context.Background()); err != nil {
		t.Fatalf("%s: ReadOnce: %v", what, err)
	}
}

// readBeat is a ReadOnce whose heartbeat is read afterwards: the clock
// first moves HeartbeatMinGap, so the reader writes the changed heartbeat
// (preflight F13).
func (e *inferenceE2E) readBeat(t *testing.T, what string) {
	t.Helper()
	e.clock.add(authority.HeartbeatMinGap)
	e.read(t, what)
}

// beat is the gateway's heartbeat as the bucket holds it.
func (e *inferenceE2E) beat(t *testing.T) authority.Heartbeat {
	t.Helper()
	key := authority.HeartbeatKey(inferenceTestBox)
	raw, _, err := e.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := authority.DecodeHeartbeat(key, raw)
	if err != nil {
		t.Fatal(err)
	}
	return hb
}

// appKey is the key opening opsco/app's CARLOS_INFERENCE with the test's
// private key gives (§17 step 1).
func (e *inferenceE2E) appKey(t *testing.T, app string) string {
	t.Helper()
	v, _, ok := inferenceDelivered(t, e.rel, e.priv, e.acct.Sqid, app)
	if !ok {
		t.Fatalf("opsco/%s has no %s", app, inferenceVar)
	}
	if v.URL != e.srv.cfg.InferenceURL+"/v1" || !strings.HasPrefix(v.Key, "cik1.") {
		t.Fatalf("opsco/%s's %s = url %q, key %.5q...", app, inferenceVar, v.URL, v.Key)
	}
	return v.Key
}

// wantKey checks key at GET /v1/models: 200, or 401 invalid_api_key.
func (e *inferenceE2E) wantKey(t *testing.T, what, key string, works bool) {
	t.Helper()
	status, body := e.gwDo(t, http.MethodGet, "/v1/models", key, "")
	switch {
	case works && status != http.StatusOK:
		t.Fatalf("%s: models = %d %s, want 200", what, status, body)
	case works && !strings.Contains(body, `"fast"`):
		t.Fatalf("%s: models = %s, want fast listed", what, body)
	case !works && (status != http.StatusUnauthorized || e2eGwCode(t, body) != "invalid_api_key"):
		t.Fatalf("%s: models = %d %s, want 401 invalid_api_key", what, status, body)
	}
}

// mint is POST /carlos/v1/grants with the app key and a 1.00 cap.
func (e *inferenceE2E) mint(t *testing.T, appKey string) (grant, token string) {
	t.Helper()
	status, body := e.gwDo(t, http.MethodPost, "/carlos/v1/grants", appKey, `{"cap":"1.00"}`)
	if status != http.StatusCreated {
		t.Fatalf("mint = %d %s", status, body)
	}
	var m struct{ Grant, Token, Currency string }
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if tt, err := creds.ParseTaskToken(m.Token); err != nil || tt.Grant != m.Grant || m.Currency != "eur" {
		t.Fatalf("mint = %s (%v), want an eur grant and its task token", body, err)
	}
	return m.Grant, m.Token
}

// e2eCreditWait is the credit wait door for id on the console behind ts.
func e2eCreditWait(t *testing.T, ts *httptest.Server, tok, id string) map[string]any {
	t.Helper()
	status, body := e2eOpDo(t, ts, tok, http.MethodGet, inferenceCreditsPath+id, "")
	if status != http.StatusOK {
		t.Fatalf("credit wait %s = %d %s", id, status, body)
	}
	return inferenceJSON(t, body)
}

// e2eCreditDoor is the credit door on the console behind ts; it returns the id.
func e2eCreditDoor(t *testing.T, ts *httptest.Server, tok, body string) string {
	t.Helper()
	status, out := e2eOpDo(t, ts, tok, http.MethodPost, "/api/cli/system/inference/credits", body)
	if status != http.StatusCreated {
		t.Fatalf("credit %s = %d %s", body, status, out)
	}
	return inferenceJSON(t, out)["id"].(string)
}

// TestInferenceEndToEnd is §17 in order, plus the plan's restore and
// replay steps, the running reader's cut (R2 P2) and the cut stream's
// settlement (R3 P2-4).
func TestInferenceEndToEnd(t *testing.T) {
	e := newInferenceE2E(t)
	shop1 := e.e2eSetUpAndEnable(t)
	grant1 := e.e2eGrantChargeRevoke(t, shop1)
	e.e2eRunningReaderCuts(t, shop1, grant1)
	r := e.e2eRestoreAndRecover(t, shop1)
	e.e2eAccountStatus(t, r)
}

// e2eSetUpAndEnable is steps 1 and 2. It returns shop's key.
func (e *inferenceE2E) e2eSetUpAndEnable(t *testing.T) string {
	t.Helper()
	// 1. The operator's alias, prices and credits, through the doors.
	for _, d := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/cli/system/inference/aliases/fast",
			`{"vendor":"fake","model":"fake-model","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384}`},
		{http.MethodPut, "/api/cli/system/inference/prices/fast", `{"vendor":true,"input":"1.25","output":"5.00"}`},
		{http.MethodPut, "/api/cli/system/inference/prices/fast", `{"currency":"eur","input":"2.50","output":"10.00"}`},
	} {
		if status, body := e2eOpDo(t, e.ts, e.opTok, d.method, d.path, d.body); status != http.StatusOK {
			t.Fatalf("step 1: %s %s = %d %s", d.method, d.path, status, body)
		}
	}
	id := e2eCreditDoor(t, e.ts, e.opTok, `{"account":"opsco","amount":"10.00","currency":"eur"}`)
	e2eCreditDoor(t, e.ts, e.opTok, `{"account":"othco","amount":"3.00","currency":"eur"}`) // another account's facts (step 7)
	e.readBeat(t, "step 1")
	if ans := e2eCreditWait(t, e.ts, e.opTok, id); ans["state"] != "applied" || ans["balance"] != "10.000000" || ans["currency"] != "eur" {
		t.Fatalf("step 1: the credit wait = %v, want applied with 10.000000 eur", ans)
	}

	// 2. A member enables shop through the door; the key is in its config.
	if status, body := e2eDoor(t, e.ts, e.tok, inferenceCustomerDoors[0], e.acct.Sqid, "shop"); status != http.StatusOK {
		t.Fatalf("step 2: enable shop = %d %s", status, body)
	}
	return e.appKey(t, "shop")
}

// e2eGrantChargeRevoke is steps 3 and 4. It returns step 3's grant.
func (e *inferenceE2E) e2eGrantChargeRevoke(t *testing.T, shop string) string {
	t.Helper()
	// 3. A grant, a completion through its token, and the charge.
	e.read(t, "step 3")
	grant, token := e.mint(t, shop)
	e.fake.Push(vendortest.Script{NonStream: true, Usage: &wire.Usage{Prompt: 1000, Completion: 200}})
	status, body := e.gwDo(t, http.MethodPost, "/v1/chat/completions", token,
		`{"model":"fast","messages":[{"role":"user","content":"hello"}]}`)
	if status != http.StatusOK || !strings.Contains(body, `"Hello, world"`) {
		t.Fatalf("step 3: completion = %d %s, want the fake's answer", status, body)
	}
	var u struct {
		Usage struct {
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(body), &u); err != nil || u.Usage.Prompt != 1000 || u.Usage.Completion != 200 {
		t.Fatalf("step 3: completion usage %+v (%v), want 1000 in and 200 out", u.Usage, err)
	}
	g := e.grant(t, shop, grant)
	if g.Spent != inference.FormatMicro(e2eCharge3) || g.Spent != "0.004500" || g.Settling != 0 || g.State != "open" {
		t.Fatalf("step 3: grant %+v, want spent 0.004500 (%d micro-units), settled, open", g, e2eCharge3)
	}

	// 4. Revoke: 200, then the token is 401.
	if status, body := e.gwDo(t, http.MethodDelete, "/carlos/v1/grants/"+grant, shop, ""); status != http.StatusOK {
		t.Fatalf("step 4: revoke = %d %s", status, body)
	}
	status, body = e.gwDo(t, http.MethodPost, "/v1/chat/completions", token,
		`{"model":"fast","messages":[{"role":"user","content":"again"}]}`)
	if status != http.StatusUnauthorized || e2eGwCode(t, body) != "invalid_api_key" {
		t.Fatalf("step 4: the revoked grant's token = %d %s, want 401 invalid_api_key", status, body)
	}
	return grant
}

// e2eGrant is GET /carlos/v1/grants/{id}'s answer.
type e2eGrant struct {
	State, Spent string
	Settling     int
}

func (e *inferenceE2E) grant(t *testing.T, appKey, id string) e2eGrant {
	t.Helper()
	status, body := e.gwDo(t, http.MethodGet, "/carlos/v1/grants/"+id, appKey, "")
	if status != http.StatusOK {
		t.Fatalf("grant %s = %d %s", id, status, body)
	}
	var g e2eGrant
	if err := json.Unmarshal([]byte(body), &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// e2eRunningReaderCuts is step 5 (R2 P2, §17 step 4; R3 P2-4). grant1 is
// step 3's grant, whose charge is asserted beside this step's.
func (e *inferenceE2E) e2eRunningReaderCuts(t *testing.T, shop, grant1 string) {
	t.Helper()
	grant, token := e.mint(t, shop)
	release := make(chan struct{})
	var released sync.Once
	releaseVendor := func() { released.Do(func() { close(release) }) }
	// A failure anywhere below still lets the held upstream finish.
	t.Cleanup(releaseVendor)
	e.fake.Push(vendortest.Script{Gate: 1, Release: release, Usage: &wire.Usage{Prompt: 3000, Completion: 700}})

	// The stream's own deadline bounds the request, its headers and every
	// read; it is not the cut's bound (e2eWait below).
	sctx, stopStream := context.WithTimeout(context.Background(), e2eStreamWait)
	t.Cleanup(stopStream)
	req, err := http.NewRequestWithContext(sctx, http.MethodPost, e.gts.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"fast","stream":true,"messages":[{"role":"user","content":"stream"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("step 5: stream: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("step 5: stream = %d %s", resp.StatusCode, b)
	}
	br := bufio.NewReader(resp.Body)
	if first := e2eEvent(t, br); !strings.Contains(first, `"Hello"`) {
		t.Fatalf("step 5: first event %q, want the first content chunk", first)
	}

	// Disable, then the production wiring: Run with the gateway as Cutter,
	// whose first tick reads the disabled object. No ReadOnce before the
	// cut is proven.
	if status, body := e2eDoor(t, e.ts, e.tok, inferenceCustomerDoors[1], e.acct.Sqid, "shop"); status != http.StatusOK {
		t.Fatalf("step 5: disable shop = %d %s", status, body)
	}
	rctx, stopRun := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		e.reader.Run(rctx, e.gw)
	}()
	// Registered last, so it runs first: it frees everything the join could
	// wait behind (the held vendor, the stream) before it joins Run, and the
	// join is bounded, so a Run that never returns fails the test here
	// instead of hanging it.
	t.Cleanup(func() {
		releaseVendor()
		stopStream()
		resp.Body.Close()
		stopRun()
		e2eBounded(t, "joining the reader's Run", func() { <-ran })
	})

	type tail struct {
		data []byte
		err  error
	}
	ended := make(chan tail, 1)
	go func() {
		b, err := io.ReadAll(br)
		ended <- tail{b, err}
	}()
	cut := time.NewTimer(e2eWait)
	defer cut.Stop()
	select {
	case got := <-ended:
		// An end at the client's own deadline is not a cut.
		if sctx.Err() != nil || errors.Is(got.err, context.DeadlineExceeded) {
			t.Fatalf("step 5: the stream ended at the client's own deadline, not by a cut: %v", got.err)
		}
		if strings.Contains(string(got.data), ", world") || strings.Contains(string(got.data), "[DONE]") {
			t.Fatalf("step 5: the stream went on after the cut: %q (%v)", got.data, got.err)
		}
	case <-cut.C:
		t.Fatalf("step 5: the held stream was not cut within %s of the disable", e2eWait)
	}
	e.wantKey(t, "step 5: shop's key after the disable", shop, false)
	stopRun()
	joined := time.NewTimer(e2eWait)
	defer joined.Stop()
	select {
	case <-ran:
	case <-joined.C:
		t.Fatalf("step 5: Run did not return within %s of its cancel", e2eWait)
	}

	// R3 P2-4: release the vendor; the cut request settles on its usage.
	releaseVendor()
	settleCtx, cancel := context.WithTimeout(context.Background(), e2eWait)
	defer cancel()
	if err := e2eSettled(settleCtx, e.gst, e.acct.Sqid, grant, e.clock.Now()); err != nil {
		t.Fatalf("step 5: %v", err)
	}
	now := e.clock.Now()
	rows, err := e.gst.Usage(context.Background(), inferencestore.UsageQuery{Account: e.acct.Sqid, App: "shop",
		From: now.Add(-time.Hour), To: now.Add(time.Hour), GroupBy: "grant"})
	if err != nil {
		t.Fatal(err)
	}
	want := []inferencestore.UsageRow{
		{Key: grant1, Requests: 1, Input: 1000, Output: 200, Charge: e2eCharge3},
		{Key: grant, Requests: 1, Input: 3000, Output: 700, Charge: e2eCharge5},
	}
	slices.SortFunc(want, func(a, b inferencestore.UsageRow) int { return strings.Compare(a.Key, b.Key) })
	if !slices.Equal(rows, want) {
		t.Fatalf("step 5: usage by grant %+v, want both requests charged %+v", rows, want)
	}
	// The heartbeat, refreshed, carries the balance less both charges.
	e.readBeat(t, "step 5")
	if b := e.beat(t).Balances[e.acct.Sqid]; b.Currency != "eur" || b.Available != e2eCredit-e2eCharge3-e2eCharge5 {
		t.Fatalf("step 5: heartbeat balance %+v, want %d eur", b, e2eCredit-e2eCharge3-e2eCharge5)
	}
}

// e2eEvent reads one server-sent event: its lines up to the blank line.
func e2eEvent(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	var ev strings.Builder
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the stream: %v (so far %q)", err, ev.String()+line)
		}
		if strings.TrimSpace(line) == "" && ev.Len() > 0 {
			return ev.String()
		}
		ev.WriteString(line)
	}
}

// e2eSettled polls the gateway's store until grant has no open hold and
// its usage row shows its one request (store.Grant's OpenHolds.Count is
// the finality signal, preflight F13), or ctx ends.
func e2eSettled(ctx context.Context, gst *inferencestore.Store, account, grant string, now time.Time) error {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		_, holds, ok, err := gst.Grant(ctx, grant)
		if err == nil && ok && holds.Count == 0 {
			rows, uerr := gst.Usage(ctx, inferencestore.UsageQuery{Account: account, App: "shop",
				From: now.Add(-time.Hour), To: now.Add(time.Hour), GroupBy: "grant"})
			if uerr == nil && slices.ContainsFunc(rows, func(r inferencestore.UsageRow) bool { return r.Key == grant && r.Requests == 1 }) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("grant %s did not settle within %s (holds %+v, found %v, %v)", grant, e2eWait, holds, ok, err)
		case <-tick.C:
		}
	}
}

// e2eRecovered is the recovered console of step 6: its HTTP listener, the
// owner's and the operator's CLI tokens on its own store, and the balance
// its later credit was applied on top of.
type e2eRecovered struct {
	ts           *httptest.Server
	st           *Store
	owner, op    string
	creditID     string
	beforeCredit inference.Micro
}

// e2eRestoreAndRecover is step 6 (decision 11), with preflight F26's
// credit on the recovered console. shop1 is step 2's key.
func (e *inferenceE2E) e2eRestoreAndRecover(t *testing.T, shop1 string) e2eRecovered {
	t.Helper()
	ctx := context.Background()
	if status, body := e2eDoor(t, e.ts, e.tok, inferenceCustomerDoors[0], e.acct.Sqid, "shop"); status != http.StatusOK {
		t.Fatalf("step 6: enable shop again = %d %s", status, body)
	}
	shop2 := e.appKey(t, "shop")
	snapshot := inferenceSnapshot(t, e.st)
	if status, body := e2eDoor(t, e.ts, e.tok, inferenceCustomerDoors[0], e.acct.Sqid, "blog"); status != http.StatusOK {
		t.Fatalf("step 6: enable blog = %d %s", status, body)
	}
	blog := e.appKey(t, "blog")
	e.readBeat(t, "step 6: blog enabled")
	e.wantKey(t, "step 6: blog's key", blog, true)
	e.wantKey(t, "step 6: shop's second key", shop2, true)
	pre := inferenceBucketWire(t, e.inferenceFx)
	preObj, err := authority.Open(e.srv.cfg.Key.Public().(ed25519.PublicKey), pre)
	if err != nil {
		t.Fatal(err)
	}

	// A second console on the snapshot, sharing the bucket. Its first
	// re-sign, 15 minutes after the snapshot's publication, finds the
	// bucket ahead: behind, and nothing written.
	s2, st2 := e.restored(t, snapshot, false)
	ts2 := httptest.NewServer(s2)
	t.Cleanup(func() { e2eBounded(t, "closing the recovered console's listener", ts2.Close) })
	r := e2eRecovered{ts: ts2, st: st2, owner: mintUserToken(t, st2, inferenceOpsBy, time.Now()),
		op: mintUserToken(t, st2, inferenceTestOperator, time.Now())}
	resign := time.Unix(inferenceState(t, st2).PublishedAt, 0).Add(inferenceResignEvery)
	if !resign.After(e.clock.Now()) {
		t.Fatalf("step 6: the snapshot's re-sign is due at %v, before now %v", resign, e.clock.Now())
	}
	e.clock.set(resign) // inside the gateway's lease (its last read was 14 minutes ago)
	if err := inferenceTickOn(s2); err == nil {
		t.Fatal("step 6: the restored console's re-sign succeeded over a newer object")
	}
	if inferenceState(t, st2).BehindSince == 0 {
		t.Fatal("step 6: the restored console is not behind")
	}
	if got := inferenceBucketWire(t, e.inferenceFx); string(got) != string(pre) {
		t.Fatal("step 6: the behind console wrote the authority object")
	}

	// recover -confirm, then no pre-recover key works.
	status, body := e2eOpDo(t, ts2, r.op, http.MethodPost, inferenceRecoverPath, `{"confirm":true}`)
	if status != http.StatusOK {
		t.Fatalf("step 6: recover = %d %s", status, body)
	}
	var rec inferenceRecoverAnswer
	if err := json.Unmarshal([]byte(body), &rec); err != nil {
		t.Fatal(err)
	}
	if !rec.Confirmed || rec.PublishError != "" || rec.PublishedRevision <= preObj.Revision ||
		!slices.ContainsFunc(rec.Retire, func(x inferenceRetiree) bool { return x.Account == "opsco" && x.App == "shop" }) {
		t.Fatalf("step 6: recover %+v, want confirmed, shop retired, published above revision %d", rec, preObj.Revision)
	}
	e.read(t, "step 6: after recover")
	for _, k := range []struct{ what, key string }{{"shop's first", shop1}, {"shop's second", shop2}, {"blog's", blog}} {
		e.wantKey(t, "step 6: after recover, "+k.what+" key", k.key, false)
	}

	// The pre-recover object replayed into the bucket is refused.
	inferencePlant(t, e.inferenceFx, pre)
	if err := e.reader.ReadOnce(ctx); !errors.Is(err, authority.ErrRollback) {
		t.Fatalf("step 6: ReadOnce of the replayed revision %d = %v, want a rollback", preObj.Revision, err)
	}
	e.wantKey(t, "step 6: after the replay, shop's second key", shop2, false)
	e.wantKey(t, "step 6: after the replay, blog's key", blog, false)

	// Re-enable shop on the recovered console: its new key works.
	if status, body := e2eDoor(t, ts2, r.owner, inferenceCustomerDoors[0], "opsco", "shop"); status != http.StatusOK {
		t.Fatalf("step 6: re-enable shop on the recovered console = %d %s", status, body)
	}
	shop3 := e.appKey(t, "shop")
	if shop3 == shop2 || shop3 == shop1 {
		t.Fatal("step 6: the recovered console delivered an old key")
	}
	e.read(t, "step 6: shop re-enabled")
	e.wantKey(t, "step 6: shop's new key", shop3, true)

	// Preflight F26: a credit on the recovered console; the gateway applies
	// exactly the new entry.
	r.beforeCredit = e.beat(t).Balances[e.acct.Sqid].Available
	r.creditID = e2eCreditDoor(t, ts2, r.op, `{"account":"opsco","amount":"2.50"}`)
	e.readBeat(t, "step 6: the new credit")
	hb := e.beat(t)
	if !slices.Contains(hb.CreditsApplied[e.acct.Sqid], r.creditID) {
		t.Fatalf("step 6: heartbeat applied %v, want the new credit %s", hb.CreditsApplied[e.acct.Sqid], r.creditID)
	}
	if got := hb.Balances[e.acct.Sqid].Available; got != r.beforeCredit+e2eLaterCredit {
		t.Fatalf("step 6: balance %d after the new credit, want %d + %d only", got, r.beforeCredit, e2eLaterCredit)
	}
	if ans := e2eCreditWait(t, ts2, r.op, r.creditID); ans["state"] != "applied" ||
		ans["balance"] != inference.FormatMicro(r.beforeCredit+e2eLaterCredit) {
		t.Fatalf("step 6: the credit wait = %v", ans)
	}
	return r
}

// e2eDoor calls a customer door pattern on the console behind ts.
func e2eDoor(t *testing.T, ts *httptest.Server, tok, pattern, sqid, app string) (int, string) {
	t.Helper()
	method, path := inferencePath(pattern, sqid, app)
	body := ""
	if method == http.MethodPost {
		body = `{}`
	}
	return e2eReq(t, method, ts.URL+path, tok, body)
}

// e2eAccountStatus is step 7: the recovered console's account status door
// shows 10.00 less both charges (plus step 6's credit), from the gateway's
// heartbeat, and only this account's facts.
func (e *inferenceE2E) e2eAccountStatus(t *testing.T, r e2eRecovered) {
	t.Helper()
	hb := e.beat(t)
	if _, ok := hb.Balances["othco"]; !ok {
		t.Fatalf("step 7: the heartbeat %+v lists no othco: the own-account check would prove nothing", hb.Balances)
	}
	status, body := e2eDoor(t, r.ts, r.owner, inferenceCustomerDoors[3], "opsco", "")
	if status != http.StatusOK {
		t.Fatalf("step 7: account status = %d %s", status, body)
	}
	var st inferenceAccountStatus
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	want := inference.Micro(e2eCredit - e2eCharge3 - e2eCharge5)
	if r.beforeCredit != want {
		t.Fatalf("step 7: the balance before step 6's credit was %d, want 10.00 less both charges, %d", r.beforeCredit, want)
	}
	if st.Balance != inference.FormatMicro(want+e2eLaterCredit) || st.Balance != "12.481000" ||
		st.BalanceState != "known" || st.Currency != "eur" || st.HeartbeatStale || !st.LeaseLive ||
		len(st.Unapplied) != 0 || len(st.Refused) != 0 || st.Deployment.Behind {
		t.Fatalf("step 7: account status %+v, want balance 12.481000 (10.00 - 0.004500 - 0.014500 + 2.50) from a fresh heartbeat", st)
	}
	for _, other := range []string{"othco", "3.000000", "at_hold"} {
		if strings.Contains(body, other) {
			t.Fatalf("step 7: account status carries %q, another account's or the deployment's fact: %s", other, body)
		}
	}
}
