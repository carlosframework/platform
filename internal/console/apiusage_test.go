package console

// The usage read (instance usage design §8): one app's per-instance counts
// for a UTC month, behind the instance gate and the hostname history, from
// this console's own store, memoised for a minute per account, app and
// month.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/usage"
)

// usageHookStore records every Get and fails the keys in fail.
type usageHookStore struct {
	release.Store
	mu    sync.Mutex
	gets  []string
	fail  map[string]error
	onGet func(key string)
}

func (s *usageHookStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets = append(s.gets, key)
	err := s.fail[key]
	hook := s.onGet
	s.mu.Unlock()
	if err != nil {
		return nil, "", err
	}
	if hook != nil {
		hook(key)
	}
	return s.Store.Get(ctx, key)
}

func (s *usageHookStore) setFail(key string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail == nil {
		s.fail = map[string]error{}
	}
	if err == nil {
		delete(s.fail, key)
		return
	}
	s.fail[key] = err
}

func (s *usageHookStore) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.gets)
}

// usageEnv is a console with the switch on, the history held verified
// active at usageAt1, @from at 1 January 2027, a fake clock at usageT0,
// and a usage credential for the fixture account's app kass.
type usageEnv struct {
	fx   *consoleFixture
	hook *usageHookStore
	tok  string
	mu   sync.Mutex
	now  time.Time
}

func newUsageEnv(t *testing.T) *usageEnv {
	return newUsageEnvWith(t, nil)
}

// newUsageEnvWith is newUsageEnv with wrap around the store, inside the
// hook.
func newUsageEnvWith(t *testing.T, wrap func(release.Store) release.Store) *usageEnv {
	t.Helper()
	e := &usageEnv{hook: &usageHookStore{}, now: usageT0}
	e.fx = newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true,
		Tweak: func(c *Config) { c.InstanceUsage = true },
		WrapReleases: func(st release.Store) release.Store {
			if wrap != nil {
				st = wrap(st)
			}
			e.hook.Store = st
			return e.hook
		}})
	e.fx.srv.usageNow = e.clock
	holdHosts(e.fx.srv, activeAt(usageAt1), true)
	seedUsageFrom(t, e.fx.rel, "2027-01-01", usageAt1)
	e.tok = serviceToken(t, e.fx.st, OpsAccountID, "meter", "kass", svcrole.Usage)
	return e
}

func (e *usageEnv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *usageEnv) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

// get asks for kass's usage for month ("" for none) with the usage
// credential.
func (e *usageEnv) get(t *testing.T, month string) (int, string, http.Header) {
	t.Helper()
	return e.getAs(t, e.fx.sqid, "kass", month, e.tok)
}

func (e *usageEnv) getAs(t *testing.T, sqid, app, month, tok string) (int, string, http.Header) {
	t.Helper()
	u := e.fx.ts.URL + "/api/cli/apps/" + sqid + "/" + app + "/usage"
	if month != "" {
		u += "?month=" + month
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body), res.Header
}

func (e *usageEnv) okResponse(t *testing.T, month string) usageResponse {
	t.Helper()
	status, body, _ := e.get(t, month)
	if status != http.StatusOK {
		t.Fatalf("usage %q = %d %s, want 200", month, status, body)
	}
	var out usageResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// putDay writes one app's day object on one box.
func putDay(t *testing.T, st release.Store, box, date, acct, app string, counts map[string]usage.InstanceCount) {
	t.Helper()
	key, err := usage.InstanceDayKey(box, date, acct, app)
	if err != nil {
		t.Fatal(err)
	}
	d := usage.InstanceDay{V: 1, Box: box, Date: date, Account: acct, App: app, Applied: map[string]string{}, Instances: counts}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	putRawKey(t, st, key, raw)
}

func putRawKey(t *testing.T, st release.Store, key string, raw []byte) {
	t.Helper()
	_, etag, err := st.Get(context.Background(), key)
	if err != nil {
		etag = ""
	}
	if _, err := st.Put(context.Background(), key, raw, etag); err != nil {
		t.Fatal(err)
	}
}

func dayKey(t *testing.T, box, date, acct, app string) string {
	t.Helper()
	key, err := usage.InstanceDayKey(box, date, acct, app)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func bytesOut(n int64) map[string]usage.InstanceCount {
	return map[string]usage.InstanceCount{"a.example.com": {BytesOut: n, Requests: 1}}
}

func usageJob(t *testing.T, srv *Server) JobStatus {
	t.Helper()
	for _, j := range srv.jobs.Snapshot() {
		if j.Name == "InstanceUsageRead" {
			return j
		}
	}
	t.Fatal("InstanceUsageRead is not on the jobs registry")
	return JobStatus{}
}

// TestUsageSumsBoxesAndDates: two boxes, three dates; a deleted
// instance's host is still listed, "" is unattributed, total is both, the
// instances sorted by host.
func TestUsageSumsBoxesAndDates(t *testing.T) {
	e := newUsageEnv(t)
	s := e.fx.sqid
	putDay(t, e.fx.rel, "b1", "2027-01-18", s, "kass", map[string]usage.InstanceCount{
		"zeta.example.com":  {BytesOut: 100, Requests: 2, HopBytesOut: 40, HopRequests: 1},
		"alpha.example.com": {BytesOut: 10, Requests: 1},
		"":                  {BytesOut: 7, Requests: 1},
	})
	putDay(t, e.fx.rel, "b2", "2027-01-19", s, "kass", map[string]usage.InstanceCount{
		"zeta.example.com": {BytesOut: 5, Requests: 1},
		"gone.example.com": {BytesOut: 3, Requests: 3}, // its instance was deleted
	})
	putDay(t, e.fx.rel, "b1", "2027-01-20", s, "kass", map[string]usage.InstanceCount{
		"":                  {BytesOut: 1, Requests: 1},
		"alpha.example.com": {BytesOut: 2, Requests: 1},
	})
	// Another app's object on the same box and date is not this app's.
	putDay(t, e.fx.rel, "b1", "2027-01-20", s, "other", bytesOut(1000))

	out := e.okResponse(t, "2027-01")
	want := usageResponse{
		App: "kass", Month: "2027-01", From: "2027-01-01T00:00:00Z", To: "2027-02-01T00:00:00Z",
		Instances: []usageInstance{
			{Host: "alpha.example.com", BytesOut: 12, Requests: 2},
			{Host: "gone.example.com", BytesOut: 3, Requests: 3},
			{Host: "zeta.example.com", BytesOut: 105, Requests: 3, HopBytesOut: 40, HopRequests: 1},
		},
		Unattributed: usageTotals{BytesOut: 8, Requests: 2},
		Total:        usageTotals{BytesOut: 128, Requests: 10},
		ReadAt:       "2027-01-20T12:00:00Z",
	}
	if fmt.Sprintf("%+v", out) != fmt.Sprintf("%+v", want) {
		t.Fatalf("usage =\n  %+v\nwant\n  %+v", out, want)
	}
	// No month is the current one.
	if out := e.okResponse(t, ""); out.Month != "2027-01" || out.Total != want.Total {
		t.Fatalf("no month = %+v, want the current month's answer", out)
	}
	// An app with nothing counted is an empty list, not null.
	_, body, _ := e.getAs(t, e.fx.sqid, "kass", "2027-01", e.tok)
	if !strings.Contains(body, `"instances":[`) {
		t.Fatalf("body = %s", body)
	}
}

// TestUsageEmptyIsAnEmptyList: no objects at all is 200 with an empty
// instances list and zero totals.
func TestUsageEmptyIsAnEmptyList(t *testing.T) {
	e := newUsageEnv(t)
	status, body, _ := e.get(t, "2027-01")
	if status != http.StatusOK || !strings.Contains(body, `"instances":[]`) || !strings.Contains(body, `"total":{"bytes_out":0,"requests":0}`) {
		t.Fatalf("usage = %d %s, want 200 with no instances", status, body)
	}
}

// TestUsageMonthBounds (Review Focus 3): malformed and future months are
// 400, a month before From is 409 naming From's month, From's month is
// 200, and the current month reads no date after today.
func TestUsageMonthBounds(t *testing.T) {
	e := newUsageEnv(t)
	putDay(t, e.fx.rel, "b1", "2027-01-03", e.fx.sqid, "kass", bytesOut(9))
	for _, m := range []string{"2027-1", "2027-13", "27-01", "2027-01-05", "January", "2027-00", "+2027-01", "2027-01%20"} {
		status, body, _ := e.get(t, m)
		if status != http.StatusBadRequest || jsonField(t, body, "error") != msgUsageMonthMalformed {
			t.Errorf("month %q = %d %s, want 400 %q", m, status, body, msgUsageMonthMalformed)
		}
	}
	status, body, _ := e.get(t, "2027-02")
	if want := "month: 2027-02 has not started yet"; status != http.StatusBadRequest || jsonField(t, body, "error") != want {
		t.Errorf("future month = %d %s, want 400 %q", status, body, want)
	}
	status, body, _ = e.get(t, "2026-12")
	if want := "Counting by instance starts on 1 January 2027. Ask for 2027-01 or later."; status != http.StatusConflict ||
		jsonField(t, body, "error") != want || jsonField(t, body, "first_month") != "2027-01" {
		t.Errorf("before From = %d %s, want 409 %q naming 2027-01", status, body, want)
	}
	before := len(e.hook.got())
	if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 9 {
		t.Fatalf("From's month = %+v, want 9 bytes", out)
	}
	sawToday := false
	for _, k := range e.hook.got()[before:] {
		_, date, _, _, ok := usage.ParseInstanceDayKey(k)
		if !ok {
			continue
		}
		if date > "2027-01-20" {
			t.Errorf("read %s, a date after today", k)
		}
		sawToday = sawToday || date == "2027-01-20"
	}
	if !sawToday {
		t.Error("today's object was not read")
	}
}

// TestUsagePreFromObjectsIgnored: objects dated before From on the same
// boxes are never counted.
func TestUsagePreFromObjectsIgnored(t *testing.T) {
	e := newUsageEnv(t)
	putDay(t, e.fx.rel, "b1", "2026-12-31", e.fx.sqid, "kass", bytesOut(500))
	putDay(t, e.fx.rel, "b1", "2027-01-01", e.fx.sqid, "kass", bytesOut(5))
	if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 5 {
		t.Fatalf("total = %+v, want only January's 5 bytes", out.Total)
	}
	for _, k := range e.hook.got() {
		if strings.Contains(k, "/2026-12-") {
			t.Errorf("read %s, before From", k)
		}
	}
}

// TestUsageMemoKeyedByAccount: the same app name in two accounts gives two
// answers within the memo's minute.
func TestUsageMemoKeyedByAccount(t *testing.T) {
	e := newUsageEnv(t)
	acct := planAccount(t, e.fx, 501)
	if _, err := e.fx.st.CreateAppIn(acct.ID, "kass", "paul@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	tok2 := serviceToken(t, e.fx.st, acct.ID, "meter2", "kass", svcrole.Usage)
	putDay(t, e.fx.rel, "b1", "2027-01-20", e.fx.sqid, "kass", bytesOut(11))
	putDay(t, e.fx.rel, "b1", "2027-01-20", acct.Sqid, "kass", bytesOut(22))
	for _, c := range []struct {
		sqid, tok string
		want      int64
	}{{e.fx.sqid, e.tok, 11}, {acct.Sqid, tok2, 22}, {e.fx.sqid, e.tok, 11}} {
		status, body, _ := e.getAs(t, c.sqid, "kass", "2027-01", c.tok)
		var out usageResponse
		if status != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil || out.Total.BytesOut != c.want {
			t.Fatalf("account %s = %d %s, want %d bytes", c.sqid, status, body, c.want)
		}
	}
	// The other account's credential cannot read the first's.
	if status, body, _ := e.getAs(t, e.fx.sqid, "kass", "2027-01", tok2); status != http.StatusNotFound {
		t.Fatalf("account 2's credential at account 1 = %d %s, want 404", status, body)
	}
}

// TestUsagePendingAndBreakOnMemoHit: after a 200, pending is 503 and a
// break is 409; no memo answer leaks past either.
func TestUsagePendingAndBreakOnMemoHit(t *testing.T) {
	e := newUsageEnv(t)
	putDay(t, e.fx.rel, "b1", "2027-01-20", e.fx.sqid, "kass", bytesOut(11))
	if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 11 {
		t.Fatalf("first answer = %+v", out)
	}
	for _, c := range []struct {
		name     string
		mode     string
		verified bool
		status   int
		msg      string
	}{
		{"unverified", "active", false, http.StatusServiceUnavailable, msgUsagePending},
		{"unread", "", false, http.StatusServiceUnavailable, msgUsagePending},
		{"invalidated", "invalidated", true, http.StatusConflict, msgUsageNotActive},
		{"incomplete", "incomplete", true, http.StatusConflict, msgUsageNotActive},
	} {
		st := activeAt(usageAt1)
		st.Mode = c.mode
		holdHosts(e.fx.srv, st, c.verified)
		status, body, hdr := e.get(t, "2027-01")
		if status != c.status || jsonField(t, body, "error") != c.msg {
			t.Errorf("%s: = %d %s, want %d %q", c.name, status, body, c.status, c.msg)
		}
		if c.status == http.StatusServiceUnavailable && hdr.Get("Retry-After") != "60" {
			t.Errorf("%s: Retry-After = %q, want 60", c.name, hdr.Get("Retry-After"))
		}
	}
	// A restart reading active with another At: the memo's January answer
	// is not given, since January is now before From.
	holdHosts(e.fx.srv, activeAt(usageAt2), true)
	if status, body, _ := e.get(t, "2027-01"); status != http.StatusConflict || jsonField(t, body, "first_month") != "2027-02" {
		t.Errorf("after a break = %d %s, want 409 naming 2027-02", status, body)
	}
}

// TestRequestJobsAreDeclared: InstanceUsageRead is on the jobs registry,
// Not run yet, before any call, with its label; with the switch off it is
// not on the page.
func TestRequestJobsAreDeclared(t *testing.T) {
	e := newUsageEnv(t)
	if j := usageJob(t, e.fx.srv); j.State != JobNotRun || j.Runs != 0 {
		t.Fatalf("before any call: %+v, want Not run yet", j)
	}
	if got := jobLabels["InstanceUsageRead"]; got != "Instance usage reads" {
		t.Fatalf("label = %q", got)
	}
	rows := opJobRows(e.fx.srv.jobs.Snapshot())
	if !slices.ContainsFunc(rows, func(r opJobRow) bool { return r.Label == "Instance usage reads" && r.Status.Label == jobWordNotRun }) {
		t.Fatalf("jobs page rows = %+v, want Instance usage reads, Not run yet", rows)
	}
	off := usageFixture(t, false)
	for _, j := range off.srv.jobs.Snapshot() {
		if j.Name == "InstanceUsageRead" {
			t.Fatalf("switch off: %+v is on the jobs page", j)
		}
	}
}

// TestUsageReadFaults: an object that exists but cannot be read, parsed,
// fails its key check or is over the read cap makes the answer a 503 with
// Retry-After: 60, and the job's run Failed with that error; a clean read
// after sets it back to OK.
func TestUsageReadFaults(t *testing.T) {
	e := newUsageEnv(t)
	s := e.fx.sqid
	key := dayKey(t, "b1", "2027-01-20", s, "kass")
	putDay(t, e.fx.rel, "b1", "2027-01-19", s, "kass", bytesOut(3))
	old := usageDayReadCap
	t.Cleanup(func() { usageDayReadCap = old })
	for _, c := range []struct {
		name  string
		setup func()
		want  string
	}{
		{"read error", func() {
			putDay(t, e.fx.rel, "b1", "2027-01-20", s, "kass", bytesOut(1))
			e.hook.setFail(key, errors.New("store went away"))
		}, "store went away"},
		{"bad JSON", func() { putRawKey(t, e.fx.rel, key, []byte("{not json")) }, "parse"},
		{"key mismatch", func() {
			raw, _ := json.Marshal(usage.InstanceDay{V: 1, Box: "b2", Date: "2027-01-20", Account: s, App: "kass"})
			putRawKey(t, e.fx.rel, key, raw)
		}, usage.ErrInstanceDayMismatch.Error()},
		{"over the cap", func() {
			usageDayReadCap = 64
			putDay(t, e.fx.rel, "b1", "2027-01-20", s, "kass", map[string]usage.InstanceCount{strings.Repeat("h", 80) + ".example.com": {BytesOut: 1}})
		}, errUsageDayTooLarge.Error()},
	} {
		c.setup()
		e.advance(2 * time.Minute) // past the memo
		status, body, hdr := e.get(t, "2027-01")
		if status != http.StatusServiceUnavailable || jsonField(t, body, "error") != msgUsageUnreadable || hdr.Get("Retry-After") != "60" {
			t.Errorf("%s: = %d %s (Retry-After %q), want 503 %q", c.name, status, body, hdr.Get("Retry-After"), msgUsageUnreadable)
		}
		if j := usageJob(t, e.fx.srv); j.State != JobFailed || !strings.Contains(j.Err, c.want) {
			t.Errorf("%s: job = %+v, want Failed with %q", c.name, j, c.want)
		}
		// Repaired: a clean read is OK again.
		e.hook.setFail(key, nil)
		usageDayReadCap = old
		putDay(t, e.fx.rel, "b1", "2027-01-20", s, "kass", bytesOut(1))
		e.advance(2 * time.Minute)
		if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 4 {
			t.Errorf("%s repaired: total = %+v, want 4 bytes", c.name, out.Total)
		}
		if j := usageJob(t, e.fx.srv); j.State != JobOK {
			t.Errorf("%s repaired: job = %+v, want OK", c.name, j)
		}
	}
}

// TestUsageCap: 10,000 instances with traffic is an answer; 10,001 is 409.
func TestUsageCap(t *testing.T) {
	e := newUsageEnv(t)
	hosts := map[string]usage.InstanceCount{}
	for i := range usageInstanceCap {
		hosts[fmt.Sprintf("i%05d.example.com", i)] = usage.InstanceCount{BytesOut: 1, Requests: 1}
	}
	hosts[""] = usage.InstanceCount{BytesOut: 1, Requests: 1} // unattributed is not an instance
	putDay(t, e.fx.rel, "b1", "2027-01-20", e.fx.sqid, "kass", hosts)
	if out := e.okResponse(t, "2027-01"); len(out.Instances) != usageInstanceCap {
		t.Fatalf("10,000 instances: got %d", len(out.Instances))
	}
	putDay(t, e.fx.rel, "b2", "2027-01-20", e.fx.sqid, "kass", map[string]usage.InstanceCount{"one-more.example.com": {BytesOut: 1}})
	e.advance(2 * time.Minute)
	status, body, _ := e.get(t, "2027-01")
	if status != http.StatusConflict || jsonField(t, body, "error") != msgUsageOverCap {
		t.Fatalf("10,001 instances = %d %.200s, want 409 %q", status, body, msgUsageOverCap)
	}
}

// TestUsageOtherAppCredential: a usage credential for kass asking for
// another app of the same account meets the gate's 404.
func TestUsageOtherAppCredential(t *testing.T) {
	e := newUsageEnv(t)
	if _, err := e.fx.st.CreateAppIn(OpsAccountID, "other", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	putDay(t, e.fx.rel, "b1", "2027-01-20", e.fx.sqid, "other", bytesOut(7))
	if status, body, _ := e.getAs(t, e.fx.sqid, "other", "2027-01", e.tok); status != http.StatusNotFound {
		t.Fatalf("kass's credential at other's usage = %d %s, want 404", status, body)
	}
}

// TestUsageLateWriteAfterSettle (Review Focus 4): a settled date is read,
// then rewritten with more bytes. The answer stays until the cache entry
// is usageDayMaxAge old, then is the new total, never the sum of both.
func TestUsageLateWriteAfterSettle(t *testing.T) {
	e := newUsageEnv(t)
	putDay(t, e.fx.rel, "b1", "2027-01-05", e.fx.sqid, "kass", bytesOut(100))
	if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 100 {
		t.Fatalf("first read = %+v", out.Total)
	}
	putDay(t, e.fx.rel, "b1", "2027-01-05", e.fx.sqid, "kass", bytesOut(250))
	e.advance(2 * time.Minute)
	if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 100 {
		t.Fatalf("past the memo, inside the cache = %+v, want 100", out.Total)
	}
	e.advance(usageDayMaxAge - 2*time.Minute - time.Second)
	if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 100 {
		t.Fatalf("a second before the cache entry ages out = %+v, want 100", out.Total)
	}
	e.advance(time.Minute) // the cache entry is past usageDayMaxAge, and the memo's minute
	if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 250 {
		t.Fatalf("after the cache entry aged out = %+v, want 250", out.Total)
	}
}

// TestUsagePrefetchesEveryKey: the dry pass accepts every per-key body, so
// the real reads run concurrently; a real body naming another box is still
// refused.
func TestUsagePrefetchesEveryKey(t *testing.T) {
	e := newUsageEnv(t)
	s := e.fx.sqid
	dates := []string{"2027-01-18", "2027-01-19", "2027-01-20"}
	for _, box := range []string{"b1", "b2"} {
		for _, d := range dates {
			putDay(t, e.fx.rel, box, d, s, "kass", bytesOut(1))
		}
	}
	var (
		mu        sync.Mutex
		inFlight  int
		most      int
		allIn     = make(chan struct{})
		allClosed bool
	)
	e.hook.mu.Lock()
	e.hook.onGet = func(key string) {
		if _, _, _, _, ok := usage.ParseInstanceDayKey(key); !ok {
			return
		}
		mu.Lock()
		inFlight++
		most = max(most, inFlight)
		if inFlight == 6 && !allClosed {
			allClosed = true
			close(allIn)
		}
		mu.Unlock()
		select {
		case <-allIn:
		case <-time.After(2 * time.Second): // sequential reads: give up waiting
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
	}
	e.hook.mu.Unlock()
	sums, stats, err := e.fx.srv.readInstanceUsage(context.Background(), s, "kass", dates, usageT0)
	if err != nil {
		t.Fatal(err)
	}
	if most != 6 {
		t.Errorf("most reads in flight = %d, want all 6 at once", most)
	}
	if stats.Peak == 0 {
		t.Errorf("prefetch stats = %+v, want the bodies fetched ahead", stats)
	}
	if got := sums["a.example.com"].BytesOut; got != 6 {
		t.Errorf("sum = %d, want 6", got)
	}

	e.hook.mu.Lock()
	e.hook.onGet = nil
	e.hook.mu.Unlock()
	raw, _ := json.Marshal(usage.InstanceDay{V: 1, Box: "b1", Date: "2027-01-19", Account: s, App: "kass"})
	putRawKey(t, e.fx.rel, dayKey(t, "b2", "2027-01-19", s, "kass"), raw)
	if _, _, err := e.fx.srv.readInstanceUsage(context.Background(), s, "kass", dates, usageT0); !errors.Is(err, usage.ErrInstanceDayMismatch) {
		t.Fatalf("a body naming another box: err = %v, want ErrInstanceDayMismatch", err)
	}
}

// TestUsageDayDateKnowsInstances: an instance day key in the root family
// is a usage day object (cached when settled, read under the cap); a fleet
// prefix, @from and a malformed key are not.
func TestUsageDayDateKnowsInstances(t *testing.T) {
	key := dayKey(t, "b1", "2027-01-05", "acct", "shop")
	if date, ok := usageDayDate(key); !ok || date != "2027-01-05" {
		t.Errorf("usageDayDate(%s) = %q %v", key, date, ok)
	}
	if usageDayLimit(key) != usageDayReadCap {
		t.Errorf("usageDayLimit(%s) = %d, want the read cap", key, usageDayLimit(key))
	}
	// An app named like a date is still that app's object.
	if k := dayKey(t, "b1", "2027-01-05", "acct", "2027-01-06"); func() bool { d, ok := usageDayDate(k); return !ok || d != "2027-01-05" }() {
		t.Errorf("usageDayDate(%s) is wrong", k)
	}
	for _, k := range []string{
		"fleets/f1/" + key,
		usage.InstanceFromKey,
		usage.InstancesPrefix + "b1/2027-01-05/acct.json",
		usage.InstancesPrefix + "b1/2027-13-05/acct/shop.json",
		usage.InstancesPrefix + "b1/2027-01-05/acct/shop/x.json",
		usage.InstancesPrefix + "../2027-01-05/acct/shop.json",
	} {
		if d, ok := usageDayDate(k); ok {
			t.Errorf("usageDayDate(%s) = %q, want not a day object", k, d)
		}
	}
}

// TestUsageSumOverflowRefused (review R1 P2): a sum past int64, for one
// host across objects or for the total across hosts, is a read fault: 503,
// the run Failed, nothing memoised.
func TestUsageSumOverflowRefused(t *testing.T) {
	const big = int64(1) << 62
	e := newUsageEnv(t)
	s := e.fx.sqid
	check := func(why string) {
		t.Helper()
		status, body, hdr := e.get(t, "2027-01")
		if status != http.StatusServiceUnavailable || jsonField(t, body, "error") != msgUsageUnreadable || hdr.Get("Retry-After") != "60" {
			t.Fatalf("%s: = %d %s, want 503 %q", why, status, body, msgUsageUnreadable)
		}
		if j := usageJob(t, e.fx.srv); j.State != JobFailed || !strings.Contains(j.Err, errUsageOverflow.Error()) {
			t.Fatalf("%s: job = %+v, want Failed with the overflow", why, j)
		}
		// Nothing memoised: sane objects, the same minute, the new answer.
		putDay(t, e.fx.rel, "b1", "2027-01-19", s, "kass", bytesOut(1))
		putDay(t, e.fx.rel, "b1", "2027-01-20", s, "kass", bytesOut(2))
		if out := e.okResponse(t, "2027-01"); out.Total.BytesOut != 3 {
			t.Fatalf("%s repaired: total = %+v, want 3", why, out.Total)
		}
		e.advance(2 * time.Minute)
	}
	// One host across two dates.
	putDay(t, e.fx.rel, "b1", "2027-01-19", s, "kass", bytesOut(big))
	putDay(t, e.fx.rel, "b1", "2027-01-20", s, "kass", bytesOut(big))
	check("one host across dates")
	// The total across two hosts, each alone within range.
	putDay(t, e.fx.rel, "b1", "2027-01-20", s, "kass", map[string]usage.InstanceCount{
		"a.example.com": {BytesOut: big}, "": {BytesOut: big}})
	check("the total across hosts")
}

// TestUsageSumOverflowEveryCounter: each of the four per-host counters,
// summed across objects, and both totals, refuse an overflow.
func TestUsageSumOverflowEveryCounter(t *testing.T) {
	const big = int64(1) << 62
	for _, c := range []usage.InstanceCount{{BytesOut: big}, {Requests: big}, {HopBytesOut: big}, {HopRequests: big}} {
		cur := c
		if err := addInstanceCount(&cur, c); !errors.Is(err, errUsageOverflow) {
			t.Errorf("%+v twice: err = %v, want errUsageOverflow", c, err)
		}
		cur = c
		if err := addInstanceCount(&cur, usage.InstanceCount{BytesOut: 1, Requests: 1, HopBytesOut: 1, HopRequests: 1}); err != nil {
			t.Errorf("%+v plus one: err = %v", c, err)
		}
	}
	e := newUsageEnv(t)
	s := e.fx.sqid
	dates := []string{"2027-01-19", "2027-01-20"}
	for _, d := range dates {
		putDay(t, e.fx.rel, "b1", d, s, "kass", map[string]usage.InstanceCount{"a.example.com": {HopRequests: big}})
	}
	if _, _, err := e.fx.srv.readInstanceUsage(context.Background(), s, "kass", dates, usageT0); !errors.Is(err, errUsageOverflow) {
		t.Fatalf("one host's hop requests across dates: err = %v, want errUsageOverflow", err)
	}
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, sums := range []map[string]usage.InstanceCount{
		{"a.example.com": {BytesOut: big}, "b.example.com": {BytesOut: big}},
		{"a.example.com": {Requests: big}, "": {Requests: big}},
	} {
		if _, _, err := buildUsageResponse("kass", "2027-01", start, sums, usageT0); !errors.Is(err, errUsageOverflow) {
			t.Errorf("totals of %+v: err = %v, want errUsageOverflow", sums, err)
		}
	}
}
