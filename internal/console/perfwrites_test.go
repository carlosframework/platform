package console

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The console's slow CLI writes (console-slow-writes): the write doors
// flagship's speed table put slowest, and the instance list's cold path,
// measured over newPerfFixture shaped further toward flagship: lifetimes
// on, the many-instance app grown to perfWritesInstances, and a release
// history of perfWritesReleases versions, each a Go program, which is what
// the ship door's wrong-program rule reads.

const (
	perfWritesInstances = 100
	perfWritesReleases  = 20
	perfWritesProgram   = "example.com/shopfront"
)

// perfWritesFx is the fixture the write measurements run on.
type perfWritesFx struct {
	fx    *consoleFixture
	lat   *perfLatency
	token string
	prog  []byte // a linux/arm64 Go binary whose main package is perfWritesProgram
	// bodyEnd is when the console read the last request's body to its end.
	bodyEnd *atomic.Pointer[time.Time]
}

// newPerfWritesFx is newPerfFixture with lifetimes on, every CLI budget
// lifted, perfFlagshipApp grown to perfWritesInstances instances and
// perfWritesReleases releases, and Paul's CLI token.
func newPerfWritesFx(t *testing.T) perfWritesFx {
	t.Helper()
	perfCaptureLogs(t)
	clock := useLifetimesClock(t)
	fx, lat := newPerfFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-perf-writes")
	turnLifetimesOn(t, fx.srv, clock)
	liftShipBudget(fx)
	// Flagship serves apps under its platform apps domain.
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	fx.srv.cli.write = newRateLimiter(1<<20, time.Minute)
	fx.srv.cli.create = newRateLimiter(1<<20, time.Minute)
	fx.srv.cli.instances = newRateLimiter(1<<20, time.Minute)

	ctx := context.Background()
	now := time.Now()
	// The account is on a plan, as flagship's are, with room for what the
	// doors create: the cap checks run and pass.
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %v", fx.sqid, err)
	}
	governOps(fx) // the fixture account is ops, which plans exempt
	applyPlan(t, fx, acct, "free", nil, &plans.Limits{RunningThings: 10000, SidecarsPerApp: 10}, now)
	codes := []string{"ie", "uk", "us"}
	for i := perfFlagshipInstances; i < perfWritesInstances; i++ {
		rec := provision.Record{Schema: 1, Host: fmt.Sprintf("s%02d.shopfront.example.com", i), Slug: fmt.Sprintf("s%02d", i),
			App: perfFlagshipApp, Account: fx.sqid, Channel: "stable", Region: codes[i%len(codes)],
			CreatedAt: now.Add(-2 * time.Hour), CreatedBy: "paul@keymail.dev"}
		if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
			t.Fatal(err)
		}
	}
	prog := tinyProgramForConsole(t, perfWritesProgram)
	for i := 0; i < perfWritesReleases; i++ {
		v := fmt.Sprintf("r%02d", i)
		m := release.Manifest{Schema: 1, App: perfFlagshipApp, Version: v, Kind: "binary", Program: perfWritesProgram,
			BuiltAt:   now.Add(time.Duration(i-perfWritesReleases) * time.Hour).UTC().Format(time.RFC3339),
			Artifacts: map[string]release.Artifact{"linux-arm64": {File: "linux-arm64"}}}
		if err := release.Ship(ctx, fx.rel, release.OpsAccount, m, map[string][]byte{"linux-arm64": prog}); err != nil {
			t.Fatal(err)
		}
	}
	// Aged as perfSeed ages its objects, and the gone boxes' reports put
	// back past the listing horizon.
	perfAgeObjects(t, fx, 30*time.Second)
	perfSeedGoneBoxes(t, fx, 1100)
	bodyEnd := new(atomic.Pointer[time.Time])
	fx.srv.cliBodyWrap = func(r *http.Request) io.ReadCloser {
		return &bodyEndStamp{ReadCloser: r.Body, want: r.ContentLength, at: bodyEnd}
	}
	t.Cleanup(func() { fx.srv.cliBodyWrap = nil })
	return perfWritesFx{fx: fx, lat: lat, token: token, prog: prog, bodyEnd: bodyEnd}
}

// perfWriteResult is one measured request.
type perfWriteResult struct {
	status int
	body   string
	// total is from the request's start to its last response byte;
	// afterBody from when the console read the request body's last byte
	// (perfWritesFx.bodyEnd) to the first response byte: the console's own
	// work once the body is in, for a ship's upload and a JSON door's small
	// body alike. A bodiless request's is from when the client sent it.
	total, afterBody time.Duration
	reqs             []s3Req
	start            time.Time
}

// perfWriteDo makes one request with the CLI's bearer and records every S3
// request the fake answers for it.
func (w perfWritesFx) do(t *testing.T, method, path, contentType string, body []byte) perfWriteResult {
	t.Helper()
	rec := recordS3(w.lat, nil)
	var wrote, first time.Time
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		WroteRequest:         func(httptrace.WroteRequestInfo) { wrote = time.Now() },
		GotFirstResponseByte: func() { first = time.Now() },
	})
	req, err := http.NewRequestWithContext(ctx, method, w.fx.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	total := time.Since(start)
	if !perfIdle(perfSeedsOf(w.fx).inflight, 2*time.Second) {
		t.Fatalf("%s %s: a handler was still running 2s after its response", method, path)
	}
	// A request with a body is timed from the console's read of its end,
	// and must have one; a bodiless one (the GET) from the client's send.
	if end := w.bodyEnd.Swap(nil); end != nil {
		wrote = *end
	} else if len(body) > 0 {
		t.Fatalf("%s %s: the console never read the request body to its end (%d bytes); nothing to time from", method, path, len(body))
	}
	return perfWriteResult{status: resp.StatusCode, body: string(raw), total: total, afterBody: first.Sub(wrote),
		reqs: rec.all(), start: start}
}

// bodyEndStamp notes when the console has read a request body to its end:
// the read that answers io.EOF, or that brings what was read to the
// request's Content-Length, whichever comes first. A JSON decoder may stop
// at the closing brace without asking for io.EOF, so the length is what
// marks a small body's end.
type bodyEndStamp struct {
	io.ReadCloser
	want, n int64
	at      *atomic.Pointer[time.Time]
}

func (b *bodyEndStamp) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	if err == io.EOF || (b.want > 0 && b.n >= b.want) {
		now := time.Now()
		b.at.CompareAndSwap(nil, &now)
	}
	return n, err
}

func (w perfWritesFx) json(t *testing.T, method, path string, v any) perfWriteResult {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return w.do(t, method, path, "application/json", raw)
}

// ship is `carlos ship` of version with the fixture's program as its one
// linux-arm64 artifact.
func (w perfWritesFx) ship(t *testing.T, version string) perfWriteResult {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range []shipPart{metaPart(t, version, "binary"), {name: "linux-arm64", body: w.prog}} {
		fw, err := mw.CreateFormFile(p.name, p.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(p.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return w.do(t, http.MethodPost, "/api/cli/apps/"+w.fx.sqid+"/"+perfFlagshipApp+"/releases", mw.FormDataContentType(), buf.Bytes())
}

// trace is one result's S3 requests in the order the fake answered them,
// each with its offset from the request's start, for reading which run one
// after another.
func (r perfWriteResult) trace() string {
	var b strings.Builder
	for _, q := range r.reqs {
		fmt.Fprintf(&b, "  +%4dms %s\n", q.At.Sub(r.start).Milliseconds(), s3ReqName(q))
	}
	return b.String()
}

// perfWriteRoute is one measured door: what it is, and one request of it
// (n numbers the request, so each can name a fresh version, host or app).
type perfWriteRoute struct {
	Name string
	Do   func(t *testing.T, w perfWritesFx, n int) perfWriteResult
	Want int
}

func perfWriteRoutes() []perfWriteRoute {
	return []perfWriteRoute{
		{"ship", func(t *testing.T, w perfWritesFx, n int) perfWriteResult {
			return w.ship(t, fmt.Sprintf("v%d", 100+n))
		}, http.StatusCreated},
		{"instance create", func(t *testing.T, w perfWritesFx, n int) perfWriteResult {
			return w.json(t, http.MethodPost, "/api/cli/apps/"+w.fx.sqid+"/"+perfFlagshipApp+"/instances",
				map[string]string{"host": fmt.Sprintf("n%02d.shopfront.example.com", n), "region": "uk"})
		}, http.StatusCreated},
		{"app create", func(t *testing.T, w perfWritesFx, n int) perfWriteResult {
			return w.json(t, http.MethodPost, "/api/cli/apps/"+w.fx.sqid+"/new", map[string]string{"name": fmt.Sprintf("made-%d", n)})
		}, http.StatusOK},
		{"promote", func(t *testing.T, w perfWritesFx, n int) perfWriteResult {
			v := "r19"
			if n%2 == 1 {
				v = "r18"
			}
			return w.json(t, http.MethodPost, "/api/cli/apps/"+w.fx.sqid+"/"+perfFlagshipApp+"/promote",
				map[string]string{"version": v, "channel": "canary/perf"})
		}, http.StatusOK},
		{"config put", func(t *testing.T, w perfWritesFx, n int) perfWriteResult {
			return w.json(t, http.MethodPut, "/api/cli/apps/"+w.fx.sqid+"/"+perfFlagshipApp+"/config",
				map[string]any{"set": map[string]any{"GREETING": map[string]string{"kind": "env", "value": fmt.Sprintf("hello %d", n)}}})
		}, http.StatusOK},
		{"instances-manifest put", func(t *testing.T, w perfWritesFx, n int) perfWriteResult {
			ch := "stable"
			if n%2 == 1 {
				ch = "beta"
			}
			return w.json(t, http.MethodPut, "/api/cli/apps/"+w.fx.sqid+"/blog/instances-manifest", map[string]any{"channel": ch})
		}, http.StatusOK},
		{"instance list", func(t *testing.T, w perfWritesFx, n int) perfWriteResult {
			if n == 0 {
				perfFullyCold(w.fx)
			}
			return w.do(t, http.MethodGet, "/api/cli/apps/"+w.fx.sqid+"/"+perfFlagshipApp+"/instances", "", nil)
		}, http.StatusOK},
	}
}

// TestPerfWriteRoutesTrace prints each route's S3 requests and timings,
// one cold request and three after it, with the walk's 25 ms per S3
// request. It asserts nothing beyond the answers' statuses: it is the
// measurement the speed table's rows were fixed from. PERF_WRITES_TRACE=1
// prints every request's trace.
func TestPerfWriteRoutesTrace(t *testing.T) {
	if os.Getenv("PERF_WRITES_TRACE") == "" {
		t.Skip("set PERF_WRITES_TRACE=1 to print the write doors' traces")
	}
	w := newPerfWritesFx(t)
	for _, rt := range perfWriteRoutes() {
		for n := 0; n < 4; n++ {
			w.lat.Enable(true)
			r := rt.Do(t, w, n)
			w.lat.Enable(false)
			if r.status != rt.Want {
				t.Fatalf("%s #%d = %d, want %d:\n%s", rt.Name, n, r.status, rt.Want, r.body)
			}
			summary, _ := s3Summary(r.reqs)
			t.Logf("%s #%d: %d S3, total %dms, after body %dms\n%s\nsummary:\n%s", rt.Name, n, len(r.reqs),
				r.total.Milliseconds(), r.afterBody.Milliseconds(), r.trace(), summary)
		}
	}
}

// perfWriteLimit is one write door's lock: the most S3 requests any of its
// measured requests may make, and its target time after the body, with
// the walk's 25 ms per S3 request. Budget is perfWriteBudget unless Over
// says why the door is still above it. The test allows scheduling headroom.
type perfWriteLimit struct {
	Calls  int
	Budget time.Duration
	Over   string
}

// perfWriteLimits are the write doors' locks on newPerfWritesFx, measured
// on 2026-10-28 (console-slow-writes). Before that branch, and after it:
//
//   - ship: 32 S3 requests both; 975 ms of console work after the upload
//     before, about 450 ms after. The wrong-program rule's 20 manifests
//     are read ten at a time rather than one after another.
//   - instance create: 70 S3 requests and 2,050 ms before; 51 and about
//     590 ms after. The edges files and box reports are read once, at
//     once, while the door's other checks run; the host holder reads every
//     other app's record at once; the plan cap lists each app's records
//     rather than the account's whole prefix.
//   - app create: 40 to 44 S3 requests and 1,200 ms before; 44 to 50
//     (one records listing per app now, at once, in place of the
//     account's whole prefix) and about 410 ms after.
//   - promote: 18 S3 requests both; 540 ms before, about 510 ms after
//     (the version's manifest and the pipeline are read at once).
//   - config put (10, about 320 ms) and instances-manifest put (6, about
//     195 ms): unchanged, every request a write or the read its CAS needs.
//
// Regional domains (#447, 2026-10-29) raised instance create from 51 to 52:
// the regional recheck (Task 3, spec §6.3) reads the new hostname's claim
// once more under the record lock and the hostname exclusion, so a regional
// domain written since the door's first check refuses the create. About
// 580 ms, inside the door's budget.
// P7 (stateless replicas, 2026-11-02) allows one default-config GET under
// the app lock at publication/create doors. The measured deltas are exactly
// one for instance create, promote and instances-manifest put; other
// request caps and every timing budget remain unchanged.
// P8: binary/non-hibernating ships again read no copies config.
// Platform mail submission Task 6 (2026-11-14) adds one GET to instance
// create, promote and instances-manifest put: the serve doors' submission
// gate (decision 10) reads the app sender object once, so a switched app
// cannot be made to serve a build that does not declare --mail submit.
// One object, one GET (the gate reads it as the agent does, never the
// legacy email.json fallback); every timing budget is unchanged.
// Instance create 54 -> 55: +1 (#892 S2): create reads the app's published policy so a fleet size in the bucket alone is never missed (Astra final re-review P1); one GET per create, not per box or request.
// Instance create 55 -> 56: +1 (edge image resize plan 1 Task 6, spec §5): the create reads the app's image key state under the app lock after publishing its record, so no record misses a key change; one GET per create, and nothing more for an app with no key.
// Ship 32 -> 33: +1 (the same task): a ship retries an image key fan-out that did not finish, so it reads the key state once; with none it does no more.
func perfWriteLimits() map[string]perfWriteLimit {
	return map[string]perfWriteLimit{
		"ship":                   {Calls: 33, Budget: perfWriteBudget},
		"instance create":        {Calls: 56, Budget: 700 * time.Millisecond, Over: "24 requests one after another: the manifest, the host holder (record then slot), the channel head (pointer then manifest), the plan cap's listings, then under the record lock the regional recheck's claim read (#447), the app's tombstone, this key's record and slot, every other app's, three writes in the lifetime protocol's order, the change index and the serial"},
		"app create":             {Calls: 50, Budget: perfWriteBudget},
		"promote":                {Calls: 20, Budget: 600 * time.Millisecond, Over: "the signed promote's own reads and writes, one after another, inside release.PromoteOnLadder: on flagship 470 ms before this branch, one read fewer after it"},
		"config put":             {Calls: 10, Budget: perfWriteBudget},
		"instances-manifest put": {Calls: 8, Budget: perfWriteBudget},
	}
}

// TestPerfWriteRoutesMeetTheBudget: each write door makes at most its
// recorded S3 requests on every request. In CI its median over three
// requests must fit a ceiling 50% above the target after the body is read.
// Shared workers can exceed the target without a code change (ship reached
// 544 ms against 500 ms). Keep the timing guard: ship's old serial reads
// made the same 32 S3 calls but took about 975 ms, above the 750 ms ceiling.
// A first request runs before the three, since a door's first use in a
// process can read a remembered object once.
func TestPerfWriteRoutesMeetTheBudget(t *testing.T) {
	w := newPerfWritesFx(t)
	limits := perfWriteLimits()
	enforce := perfEnforce()
	var table []string
	for _, rt := range perfWriteRoutes() {
		lim, ok := limits[rt.Name]
		if !ok {
			continue // the instance list is the walk's
		}
		var times []time.Duration
		most := 0
		for n := 0; n < 4; n++ {
			w.lat.Enable(true)
			r := rt.Do(t, w, n)
			w.lat.Enable(false)
			if r.status != rt.Want {
				t.Fatalf("%s #%d = %d, want %d:\n%s", rt.Name, n, r.status, rt.Want, r.body)
			}
			if len(r.reqs) > lim.Calls {
				summary, _ := s3Summary(r.reqs)
				t.Errorf("%s #%d: %d S3 requests, the lock is %d:\n%s", rt.Name, n, len(r.reqs), lim.Calls, summary)
			}
			most = max(most, len(r.reqs))
			if n > 0 {
				times = append(times, r.afterBody)
			}
		}
		slices.Sort(times)
		median := times[len(times)/2]
		ceiling := lim.Budget + lim.Budget/2
		table = append(table, fmt.Sprintf("%s\t%d S3 at most\tmedian %s ms after the body\ttarget %v\tceiling %v", rt.Name, most, ms(median), lim.Budget, ceiling))
		if median > ceiling {
			if enforce {
				t.Errorf("%s: median %s ms after the body, over its ceiling of %v (target %v)", rt.Name, ms(median), ceiling, lim.Budget)
			} else {
				t.Logf("(not enforced locally) %s: median %s ms after the body, over its ceiling of %v (target %v)", rt.Name, ms(median), ceiling, lim.Budget)
			}
		}
	}
	t.Logf("door\tS3\ttime\ttarget\tceiling\n%s", strings.Join(table, "\n"))
	t.Run("claim instance create", perfClaimInstanceCreate)
	t.Run("private instance create", func(t *testing.T) { perfPrivateInstanceCreate(t, w) })
}

// The original write fixture uses lifetimes with HostClaim off. Exercise
// the claim protocol through its real S3 store too, including completion.
func perfClaimInstanceCreate(t *testing.T) {
	lat := &perfLatency{S3Delay: 25 * time.Millisecond}
	cx := newClaimCaseWith(t, func(cfg *Config) {
		raw := cfg.Releases.(*claimRawStore)
		cfg.Releases = fixtureS3Store(t, raw.inner, lat, nil)
	})
	if !cx.srv.cfg.HostClaim || cx.srv.cfg.HostClaimOps == nil {
		t.Fatal("claim create budget is measuring the legacy path")
	}
	enableInstances(t, cx.consoleFixture, "titogo", titoManifest())
	var bodyEnd atomic.Pointer[time.Time]
	cx.srv.cliBodyWrap = func(r *http.Request) io.ReadCloser {
		return &bodyEndStamp{ReadCloser: r.Body, want: r.ContentLength, at: &bodyEnd}
	}
	t.Cleanup(func() { cx.srv.cliBodyWrap = nil })
	var times []time.Duration
	most := 0
	for n := 0; n < 4; n++ {
		recorder := recordS3(lat, nil)
		lat.Enable(true)
		host := fmt.Sprintf("perf%d.go.tito.io", n)
		code, _, body := rawReq(t, http.MethodPost, cx.ts.URL+"/api/cli/apps/bab/titogo/instances", cx.bearer,
			fmt.Sprintf(`{"host":%q,"region":"ie","channel":"edge"}`, host))
		end := time.Now()
		lat.Enable(false)
		if code != http.StatusCreated && code != http.StatusAccepted {
			t.Fatalf("claim create #%d: %d %s", n, code, body)
		}
		readAt := bodyEnd.Swap(nil)
		if readAt == nil {
			t.Fatal("claim create did not consume its body")
		}
		if n > 0 {
			times = append(times, end.Sub(*readAt))
		}
		requests := recorder.all()
		most = max(most, len(requests))
		// +1 (#892 S2): create reads the app's published policy so a fleet size in the bucket alone is never missed (Astra final re-review P1); one GET per create, not per box or request.
		if len(requests) > 109 {
			t.Errorf("claim create #%d: %d S3 requests, budget 109", n, len(requests))
		}
		configReads := 0
		for _, q := range requests {
			if q.Method == http.MethodGet && q.Key == appconfig.Key(cx.sqid, "titogo") {
				configReads++
			}
		}
		if configReads != 1 {
			t.Errorf("claim create #%d: %d default-config GETs, want 1", n, configReads)
		}
		if _, err := provision.GetRecord(context.Background(), cx.rel, cx.sqid, "titogo", host); err != nil {
			t.Fatalf("claim create #%d did not publish its record: %v", n, err)
		}
	}
	slices.Sort(times)
	// P9 baseline: 107 requests and 3.50s at 25ms/S3, including claim
	// registration, ownership/record effects and completion. This is a
	// separate protocol budget; the claims-off limits above stay unchanged.
	// 108 after platform mail submission Task 6 (2026-11-14): the create
	// door's submission gate (submissionChannelRefusal, decision 10) reads
	// the app sender object once, one GET, so a switched app cannot be
	// put on a channel heading an undeclared build.
	median := times[len(times)/2]
	budget := 4 * time.Second
	if median > budget {
		if perfEnforce() {
			t.Errorf("claim create: median %s ms after the body, budget %v", ms(median), budget)
		} else {
			t.Logf("(not enforced locally) claim create: median %s ms after the body, budget %v", ms(median), budget)
		}
	}
	t.Logf("claim instance create: %d S3 at most, median %s ms after the body, budget %v", most, ms(median), budget)
}
