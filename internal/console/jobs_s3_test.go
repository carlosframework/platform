package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/usage"
)

// One run of the plan limits pass through the job registry, on the perf
// fixture's production S3 store: every S3 request the fake answers during
// the run is the job's, in its total and in its finished runs', and none
// is left in the console's unattributed background count. Boxes and the
// dashboard then show the count in the job's row.
func TestJobRunsChargeTheirS3RequestsToTheJob(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	rec := recordS3(lat, nil)
	b0 := fx.srv.PerfBackground()["s3"]
	if err := fx.srv.jobs.Run(context.Background(), "StartPlanLimitsPass", func(ctx context.Context) error {
		fx.srv.planLimitsPass(ctx, time.Now())
		return nil
	}); err != nil {
		t.Fatalf("plan limits pass: %v", err)
	}
	n := int64(len(rec.all()))
	if n == 0 {
		t.Fatal("the plan limits pass made no S3 request on the fixture; pick a pass that reads the bucket")
	}
	st, _ := jobStatusOf(fx.srv, "StartPlanLimitsPass")
	if st.Runs != 1 || st.Calls["s3"] != n || st.RunCalls["s3"] != n {
		t.Errorf("job status = runs %d, s3 %d, finished runs' s3 %d; the fake answered %d in the run", st.Runs, st.Calls["s3"], st.RunCalls["s3"], n)
	}
	if bg := fx.srv.PerfBackground()["s3"] - b0; bg != 0 {
		t.Errorf("the run left %d S3 requests in the background count, want none", bg)
	}

	c := signInPaul(t, fx)
	for _, page := range []string{"/fleet/boxes"} {
		status, _, body := get(t, c, fx.ts.URL+page)
		if status != http.StatusOK {
			t.Fatalf("%s = %d:\n%s", page, status, body)
		}
		// (The dashboard shows a jobs line only, since 2026-12-13.)
		// The pass fails on the operator-scale accounts' sqids; the row is
		// there either way, and its status is not what this test is about.
		row := strings.Index(body, `<span class="rst-nm">Plan limits`)
		if row < 0 {
			t.Fatalf("%s has no Plan limits row:\n%s", page, body)
		}
		cells := fmt.Sprintf(`<span class="rst-m-hide" role="cell" co-num>%d</span><span class="rst-m-hide" role="cell" co-num>%d</span>`, n, n)
		if end := strings.Index(body[row:], "</div>"); end < 0 || !strings.Contains(body[row:row+end], cells) {
			t.Errorf("%s: the Plan limits row does not show %d S3 requests and %d per run (%s):\n%s", page, n, n, cells, body[row:])
		}
	}
}

// The fixture's background jobs, each run once: every claim worker the
// perf fixture configures is started on its own, stopped once its first
// run has finished, and the S3 requests that run made are printed, most
// first, by kind (listings, reads, writes and deletes) and by key family
// (perfKeyFamily). The printout is the measured half of the
// background S3 report (the estimate per hour is each run's requests times
// the job's runs an hour). The check is the accounting: every S3 request
// the fake answered while a worker ran is either that job's or in the
// console's unattributed count, never lost and never counted twice. It
// takes about ten seconds, so it runs only for the report:
// CARLOS_JOBS_S3_REPORT=1.
func TestBackgroundJobsS3OnTheFixture(t *testing.T) {
	if os.Getenv("CARLOS_JOBS_S3_REPORT") == "" {
		t.Skip("set CARLOS_JOBS_S3_REPORT=1 to run every job once on the perf fixture and print its S3 requests")
	}
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	rec := recordS3(lat, nil)

	type line struct {
		label, kinds, where string
		runs, s3            int64
	}
	var lines []line
	for _, name := range slices.Sorted(mapKeys(fx.srv.claimWorkers)) {
		rec.reset()
		b0 := fx.srv.PerfBackground()["s3"]
		before, _ := jobStatusOf(fx.srv, name)
		ctx, cancel := context.WithCancel(context.Background())
		exited := make(chan struct{})
		go func() { defer close(exited); fx.srv.RunClaimWorker(ctx, name) }()
		// Done when the first run finished or the worker returned without
		// one (nothing to do on this deployment). A first run that waits on
		// a timer longer than five seconds is reported as not run.
		deadline := time.Now().Add(5 * time.Second)
	wait:
		for time.Now().Before(deadline) {
			select {
			case <-exited:
				break wait
			case <-time.After(10 * time.Millisecond):
			}
			if st, ok := jobStatusOf(fx.srv, name); ok && st.Runs > before.Runs {
				break
			}
		}
		cancel()
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s did not return 30s after its context was cancelled", name)
		}
		if !perfIdle(perfSeedsOf(fx).inflight, 2*time.Second) {
			t.Fatal("a request was still running")
		}
		st, ok := jobStatusOf(fx.srv, name)
		reqs := rec.all()
		bg := fx.srv.PerfBackground()["s3"] - b0
		s3 := st.Calls["s3"] - before.Calls["s3"]
		if s3+bg != int64(len(reqs)) {
			t.Errorf("%s: job %d + unattributed %d S3 requests, the fake answered %d", name, s3, bg, len(reqs))
		}
		label := jobLabels[name] + " (" + name + ")"
		if !ok {
			label += ": not configured on the fixture"
		}
		kinds := map[string]int{}
		where := map[string]int{}
		for _, q := range reqs {
			k, path := q.Method, q.Key
			if q.Key == "" {
				k, path = "LIST", q.Prefix
			}
			kinds[k]++
			where[perfKeyFamily(path)]++
		}
		var ks, ws []string
		for _, k := range slices.Sorted(mapKeys(kinds)) {
			ks = append(ks, k+" "+strconv.Itoa(kinds[k]))
		}
		for _, w := range slices.Sorted(mapKeys(where)) {
			ws = append(ws, w+" "+strconv.Itoa(where[w]))
		}
		lines = append(lines, line{label, strings.Join(ks, ", "), strings.Join(ws, ", "), st.Runs - before.Runs, s3})
	}
	slices.SortFunc(lines, func(a, b line) int {
		if a.s3 != b.s3 {
			return int(b.s3 - a.s3)
		}
		return strings.Compare(a.label, b.label)
	})
	var b strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&b, "%s\t%d runs\t%d S3\t%s\t%s\n", l.label, l.runs, l.s3, l.kinds, l.where)
	}
	t.Logf("background S3 requests by job, on the perf fixture, one run each:\n%s", b.String())

	// A second run of the jobs whose first run of a day (or of a process)
	// does more than the rest: the hourly cost is the second run's.
	srv := fx.srv
	second := []struct {
		name string
		run  func(context.Context)
	}{
		{"StartEconomicsPass", func(ctx context.Context) {
			_ = srv.jobs.Run(ctx, "StartEconomicsPass", func(ctx context.Context) error { return srv.economicsPass(ctx, time.Now()) })
		}},
		{"StartPlanGracePass", func(ctx context.Context) {
			_ = srv.jobs.Run(ctx, "StartPlanGracePass", func(ctx context.Context) error { srv.planGracePass(ctx, time.Now()); return nil })
		}},
		{"StartRunSweep", func(ctx context.Context) {
			srv.lifetimesIteration(ctx, "run sweep", true, false, func(ctx context.Context) {
				_ = srv.jobs.Run(ctx, "StartRunSweep", func(ctx context.Context) error { srv.runSweepPass(ctx, time.Now(), false); return nil })
			})
		}},
		{"StartLifetimesCutoverWatch", func(ctx context.Context) {
			_ = srv.jobs.Run(ctx, "StartLifetimesCutoverWatch", func(ctx context.Context) error { srv.lifetimesWatchOnce(ctx); return nil })
		}},
	}
	b.Reset()
	for _, j := range second {
		rec.reset()
		j.run(context.Background())
		if !perfIdle(perfSeedsOf(fx).inflight, 2*time.Second) {
			t.Fatal("a request was still running")
		}
		kinds := map[string]int{}
		where := map[string]int{}
		for _, q := range rec.all() {
			k, path := q.Method, q.Key
			if q.Key == "" {
				k, path = "LIST", q.Prefix
			}
			kinds[k]++
			where[perfKeyFamily(path)]++
		}
		var ks, ws []string
		for _, k := range slices.Sorted(mapKeys(kinds)) {
			ks = append(ks, k+" "+strconv.Itoa(kinds[k]))
		}
		for _, w := range slices.Sorted(mapKeys(where)) {
			ws = append(ws, w+" "+strconv.Itoa(where[w]))
		}
		fmt.Fprintf(&b, "%s (%s)\t%d S3\t%s\t%s\n", jobLabels[j.name], j.name, len(rec.all()), strings.Join(ks, ", "), strings.Join(ws, ", "))
	}
	t.Logf("a second run, caches warm and today's daily work done:\n%s", b.String())
}

// perfKeyFamily is a key or listing prefix with its account and app ids
// starred, cut to the segment that names what is read: apps/*/*/instances,
// accounts/*/plan.json, usage/accounts/*, metrics/boxes/*.
func perfKeyFamily(key string) string {
	seg := strings.Split(key, "/")
	keep := 2
	switch seg[0] {
	case "apps":
		keep = 4
		for i := 1; i < len(seg) && i < 3; i++ {
			seg[i] = "*"
		}
	case "accounts":
		keep = 3
		if len(seg) > 1 {
			seg[1] = "*"
		}
	case "usage", "metrics", "status", "alerts", "fleets":
		keep = 3
		if len(seg) > 2 {
			seg[2] = "*"
		}
	}
	if len(seg) > keep {
		seg = seg[:keep]
	}
	return strings.Join(seg, "/")
}

// fakeTenantS3 is a tenant's provisioned bucket behind an S3-compatible
// endpoint: every ListObjectsV2 is answered from pages, two objects of 100
// bytes a page, truncated until the last, and every HTTP request it gets is
// counted.
type fakeTenantS3 struct {
	pages    int
	requests atomic.Int64
}

func (f *fakeTenantS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests.Add(1)
	page := 0
	if tok := r.URL.Query().Get("continuation-token"); tok != "" {
		page, _ = strconv.Atoi(strings.TrimPrefix(tok, "p"))
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>tenant</Name><KeyCount>2</KeyCount><MaxKeys>2</MaxKeys>`)
	if page+1 < f.pages {
		fmt.Fprintf(&b, `<IsTruncated>true</IsTruncated><NextContinuationToken>p%d</NextContinuationToken>`, page+1)
	} else {
		b.WriteString(`<IsTruncated>false</IsTruncated>`)
	}
	for i := 0; i < 2; i++ {
		fmt.Fprintf(&b, `<Contents><Key>obj-%d-%d</Key><Size>100</Size><ETag>"e"</ETag><StorageClass>STANDARD</StorageClass></Contents>`, page, i)
	}
	b.WriteString(`</ListBucketResult>`)
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, b.String())
}

// The economics pass sizes a tenant's provisioned bucket with its own S3
// client, and the scan pass lists one the same way. Both clients are the
// console's and are timed: every HTTP request they send inside a job run
// counts on that job, with the deployment store's, and none is lost or left
// unattributed. Here the storage pass runs inside the economics job over a
// bucket of three listing pages, and the job's S3 total must equal the
// requests the tenant endpoint and the deployment fake actually received.
func TestTenantBucketListingsCountOnTheJob(t *testing.T) {
	perfCaptureLogs(t)
	lat := &perfLatency{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, S3: lat, AppClient: lat.AppClient()})
	tenant := &fakeTenantS3{pages: 3}
	ts := httptest.NewServer(tenant)
	t.Cleanup(ts.Close)
	now := time.Now()
	prov := &objstore.Provisioned{Bucket: "carlos-bab-kass", Region: "us-east-1", Endpoint: ts.URL, IAMUser: "u", KeyID: "K", At: now}
	if _, err := objstore.PutIn(context.Background(), fx.rel, fx.sqid, "kass", "", &objstore.Record{
		Declared:    &objstore.Declared{EnvPrefix: "CARLOS_STORE", At: now, By: "paul@keymail.dev"},
		Grant:       &objstore.GrantBlock{Backend: "aws", Bucket: prov.Bucket, Source: objstore.GrantSourceOperator, At: now, By: "op"},
		Provisioned: prov,
	}, ""); err != nil {
		t.Fatal(err)
	}

	s0, _ := lat.Calls()
	b0 := fx.srv.PerfBackground()["s3"]
	date := usage.DayOf(now)
	if err := fx.srv.jobs.Run(context.Background(), "StartEconomicsPass", func(ctx context.Context) error {
		return fx.srv.storagePass(ctx, date)
	}); err != nil {
		t.Fatalf("storage pass: %v", err)
	}
	s1, _ := lat.Calls()
	st, _ := jobStatusOf(fx.srv, "StartEconomicsPass")
	if got := tenant.requests.Load(); got != 3 {
		t.Fatalf("the tenant endpoint got %d requests, want its 3 listing pages", got)
	}
	if want := tenant.requests.Load() + (s1 - s0); st.Calls["s3"] != want || st.RunCalls["s3"] != want {
		t.Errorf("economics job counted %d S3 requests (finished runs %d); the tenant endpoint got %d and the deployment fake %d, want %d",
			st.Calls["s3"], st.RunCalls["s3"], tenant.requests.Load(), s1-s0, want)
	}
	if bg := fx.srv.PerfBackground()["s3"] - b0; bg != 0 {
		t.Errorf("the run left %d S3 requests unattributed, want none", bg)
	}
	raw, _, err := fx.rel.Get(context.Background(), usage.StorageDayKey(date))
	if err != nil {
		t.Fatal(err)
	}
	var day usage.StorageDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	if got := day.Apps[fx.sqid+"/kass"].StoreBytes; got != 600 {
		t.Errorf("kass store bytes = %d, want 600 (three pages of two 100-byte objects)", got)
	}

	// The scan pass's lister: one page, one request, on the scan job.
	tenant.requests.Store(0)
	if err := fx.srv.jobs.Run(context.Background(), "StartScanPass", func(ctx context.Context) error {
		l, err := fx.srv.storeLister(ctx, &objstore.Record{Provisioned: prov}, fx.sqid, "kass")
		if err != nil {
			return err
		}
		_, _, err = l.ListPage(ctx, prov.Bucket, "", 2)
		return err
	}); err != nil {
		t.Fatalf("scan listing: %v", err)
	}
	if st, _ := jobStatusOf(fx.srv, "StartScanPass"); st.Calls["s3"] != 1 || tenant.requests.Load() != 1 {
		t.Errorf("scan job counted %d S3 requests, the tenant endpoint got %d; want 1 and 1", st.Calls["s3"], tenant.requests.Load())
	}
}
