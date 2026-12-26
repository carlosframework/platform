package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/svcrole"
)

const readinessPath = "/api/cli/system/ha-readiness"

var readyNow = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

// haOrdinary is an instance record nothing stops from converting.
func haOrdinary(host string) provision.Record {
	yes := true
	return provision.Record{Schema: 1, Host: host, Slug: "shop", App: "shop", Account: "acctone", Channel: "stable", Hibernate: &yes, Incarnation: 1}
}

// cleanEvidence is a current report from the instance's own region that
// finds nothing wrong.
func cleanEvidence() haEvidence {
	return haEvidence{At: readyNow, Current: true, Layout: &status.RowLayout{Layout: "nested"},
		Files: &status.HAReadinessRow{CheckedAt: readyNow.Add(-time.Hour), Files: 3, Bytes: 9}}
}

func reasonWords(it haReadinessItem) string {
	var out []string
	for _, r := range it.Reasons {
		out = append(out, r.Reason)
	}
	return strings.Join(out, " ")
}

func TestHAReadinessState(t *testing.T) {
	no := false
	link := []status.HAFileLoss{{Reason: "link", Count: 2, Examples: []string{`"a"`}}}
	for _, tc := range []struct {
		name    string
		rec     func(*provision.Record)
		ev      func(*haEvidence)
		none    bool // no evidence at all
		facts   haAppFacts
		state   string
		reasons string
	}{
		{name: "ready", state: "ready"},
		{name: "ready, streaming", ev: func(e *haEvidence) { e.Files.Replication = registry.ReplicationStream }, state: "ready"},
		{name: "no box", none: true, state: "unknown"},
		{name: "a box from before this release", ev: func(e *haEvidence) { e.Files = nil }, state: "unknown"},
		{name: "no layout", ev: func(e *haEvidence) { e.Layout = nil }, state: "unknown"},
		{name: "the check failed", ev: func(e *haEvidence) { *e.Files = status.HAReadinessRow{CheckedAt: readyNow, Error: "failed"} }, state: "unknown"},
		{name: "the check failed, on a daily copy", ev: func(e *haEvidence) {
			*e.Files = status.HAReadinessRow{CheckedAt: readyNow, Error: "timeout", Replication: registry.ReplicationDaily}
		}, state: "blocked", reasons: "replication"},
		{name: "another record has its host", facts: haAppFacts{SharedHost: true}, state: "blocked", reasons: "invalid"},
		{name: "an old check", ev: func(e *haEvidence) { e.Files.CheckedAt = readyNow.Add(-25 * time.Hour) }, state: "unknown"},
		{name: "a check from the future", ev: func(e *haEvidence) { e.Files.CheckedAt = readyNow.Add(time.Hour) }, state: "unknown"},
		{name: "sidecars unread", facts: haAppFacts{SidecarsUnread: true}, state: "unknown"},
		{name: "flat", ev: func(e *haEvidence) { e.Layout.Layout, e.Files = "flat", nil }, state: "waiting", reasons: "flat"},
		{name: "fenced", ev: func(e *haEvidence) { e.Layout.Layout, e.Files = "fenced", nil }, state: "blocked", reasons: "layout"},
		{name: "batched", ev: func(e *haEvidence) { e.Files.Replication = registry.ReplicationBatched }, state: "blocked", reasons: "replication"},
		{name: "links", ev: func(e *haEvidence) { e.Files.Losses = link }, state: "blocked", reasons: "link"},
		{name: "a sidecar", facts: haAppFacts{Sidecar: true}, state: "blocked", reasons: "sidecar"},
		{name: "moving", rec: func(r *provision.Record) { r.Move = &provision.MoveState{} }, state: "waiting", reasons: "moving"},
		{name: "every reason", rec: func(r *provision.Record) { r.Hibernate, r.Move = &no, &provision.MoveState{} },
			ev: func(e *haEvidence) { e.Files.Losses = link }, state: "blocked", reasons: "always-on link moving"},
		{name: "blocked with no evidence", rec: func(r *provision.Record) { r.Hibernate = &no }, none: true, state: "blocked", reasons: "always-on"},
		{name: "blocked, and an old check says nothing", rec: func(r *provision.Record) { r.Hibernate = &no },
			ev: func(e *haEvidence) { e.Files.Losses, e.Files.CheckedAt = link, readyNow.Add(-25*time.Hour) }, state: "blocked", reasons: "always-on"},
		{name: "a check from before the last move", rec: func(r *provision.Record) {
			r.LastMove = &provision.MoveOutcome{At: readyNow.Add(-time.Minute)}
		}, ev: func(e *haEvidence) { e.Files.Losses = link }, state: "unknown"},
		{name: "a check from before the record", rec: func(r *provision.Record) { r.CreatedAt = readyNow.Add(-time.Minute) }, state: "unknown"},
		{name: "not every box was read", facts: haAppFacts{BoxesUnread: true}, state: "unknown"},
		{name: "a box that stopped reporting", ev: func(e *haEvidence) { e.Current, e.Files.Losses = false, link }, state: "unknown"},
		{name: "already on", rec: func(r *provision.Record) { r.HA, r.Hibernate = true, &no }, state: "on"},
		{name: "static", rec: func(r *provision.Record) { r.Kind, r.Hibernate = "static", nil }, state: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, e := haOrdinary("shop.example.com"), cleanEvidence()
			if tc.rec != nil {
				tc.rec(&rec)
			}
			if tc.ev != nil {
				tc.ev(&e)
			}
			ev := []haEvidence{e}
			if tc.none {
				ev = nil
			}
			it := haReadinessOf(rec, tc.facts, ev, readyNow)
			if it.State != tc.state || reasonWords(it) != tc.reasons {
				t.Errorf("state %q, reasons %q; want %q, %q", it.State, reasonWords(it), tc.state, tc.reasons)
			}
			if (it.CheckedAt == nil) != (it.Files == 0) {
				t.Errorf("files are counted without a check: %+v", it)
			}
		})
	}
	t.Run("two boxes", func(t *testing.T) {
		a, b := cleanEvidence(), cleanEvidence()
		b.Files.Losses = link
		if it := haReadinessOf(haOrdinary("shop.example.com"), haAppFacts{}, []haEvidence{a, b}, readyNow); it.State != "blocked" || reasonWords(it) != "link" {
			t.Errorf("one clean, one with links: %+v", it)
		}
		b.Files = nil
		if it := haReadinessOf(haOrdinary("shop.example.com"), haAppFacts{}, []haEvidence{a, b}, readyNow); it.State != "unknown" {
			t.Errorf("one clean, one not checked: %+v, want unknown", it)
		}
		// A silent box says nothing about a copy made since its last report.
		rec, old := haOrdinary("shop.example.com"), cleanEvidence()
		rec.LastMove = &provision.MoveOutcome{At: readyNow.Add(-2 * time.Hour)}
		old.At, old.Current = readyNow.Add(-3*time.Hour), false
		if it := haReadinessOf(rec, haAppFacts{}, []haEvidence{a, old}, readyNow); it.State != "ready" {
			t.Errorf("one clean, one silent since before the move: %+v, want ready", it)
		}
	})
}

func readinessOf(t *testing.T, fx *consoleFixture, tok, query string) systemHAReadinessView {
	t.Helper()
	st, body := getRaw(t, fx.ts.URL+readinessPath+query, tok)
	if st != http.StatusOK {
		t.Fatalf("readiness%s = %d %s", query, st, body)
	}
	var v systemHAReadinessView
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// readinessFixture is a console whose home is ie, with one box there and one
// in uk, and the given records.
func readinessFixture(t *testing.T, recs ...provision.Record) *consoleFixture {
	t.Helper()
	return readinessFixtureOn(t, consoleFixtureOptions{WithKey: true}, recs...)
}

func readinessFixtureOn(t *testing.T, o consoleFixtureOptions, recs ...provision.Record) *consoleFixture {
	t.Helper()
	fx := newConsoleFixtureWith(t, o)
	fx.srv.cfg.HomeRegion = "ie"
	fx.srv.labelNames.names = readinessNames()
	if err := WriteAccountManifest(t.Context(), fx.rel, 25489, "cdef", "Widgets", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		rec.Account = "cdef"
		body, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host), body, ""); err != nil {
			t.Fatal(err)
		}
	}
	return fx
}

// readinessBoxReport writes label's report naming host as nested, checked an
// hour ago, with losses.
func readinessBoxReport(t *testing.T, st release.Store, label, host string, at time.Time, losses ...status.HAFileLoss) {
	t.Helper()
	b := status.CollectBox(nil, status.Probes{Release: "v1",
		Layout:      &status.LayoutReport{Mode: "nested", Rows: map[string]status.RowLayout{host: {Layout: "nested"}}},
		HAReadiness: map[string]status.HAReadinessRow{host: {CheckedAt: at.Add(-time.Hour), Files: 3, Bytes: 9, Losses: losses}}}, at)
	b.Label = label
	if err := status.WriteBox(t.Context(), st, b); err != nil {
		t.Fatal(err)
	}
}

func TestAPISystemHAReadinessGate(t *testing.T) {
	fx := readinessFixture(t)
	if st, body := getRaw(t, fx.ts.URL+readinessPath, ""); st != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s, want 401", st, body)
	}
	for _, role := range []svcrole.Role{svcrole.Admin, svcrole.Moderator} {
		svc := serviceToken(t, fx.st, OpsAccountID, "ready-"+string(role), "", role)
		if st, body := getRaw(t, fx.ts.URL+readinessPath, svc); st != http.StatusForbidden {
			t.Errorf("%s credential = %d %s, want 403", role, st, body)
		}
	}
	stranger := cliToken(t, fx, "bill@keymail.dev", "code-ready-stranger")
	_, ghost := getRaw(t, fx.ts.URL+"/api/cli/system/no-such-door", stranger)
	if st, body := getRaw(t, fx.ts.URL+readinessPath, stranger); st != http.StatusNotFound || body != ghost {
		t.Fatalf("neither owner nor operator = %d %q, want 404 %q", st, body, ghost)
	}
	fx.srv.cfg.SystemOperators = []string{"bill@keymail.dev"}
	for who, tok := range map[string]string{"system operator": stranger, "ops owner": cliToken(t, fx, "paul@keymail.dev", "code-ready-owner")} {
		res := cliGet(t, fx.ts.URL+readinessPath, tok)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s = %d (Cache-Control %q), want 200 no-store", who, res.StatusCode, res.Header.Get("Cache-Control"))
		}
	}
}

func TestAPISystemHAReadinessView(t *testing.T) {
	inUK, wrongBox, withSidecar, retired := haOrdinary("uk.example.com"), haOrdinary("elsewhere.example.com"), haOrdinary("worker.example.com"), haOrdinary("gone.example.com")
	inUK.Region, withSidecar.App, retired.Retired = "uk", "jobs", true
	fx := readinessFixture(t, haOrdinary("shop.example.com"), inUK, wrongBox, withSidecar, retired)
	now := time.Now()
	readinessBoxReport(t, fx.rel, "box-ie", "shop.example.com", now)
	b := status.CollectBox(nil, status.Probes{Release: "v1",
		Layout: &status.LayoutReport{Mode: "nested", Rows: map[string]status.RowLayout{"uk.example.com": {Layout: "nested"}, "elsewhere.example.com": {Layout: "nested"}}},
		HAReadiness: map[string]status.HAReadinessRow{
			"uk.example.com":        {CheckedAt: now, Losses: []status.HAFileLoss{{Reason: "link", Count: 2, Examples: []string{`"a"`}}}},
			"elsewhere.example.com": {CheckedAt: now}}}, now)
	b.Label = "box-uk"
	if err := status.WriteBox(t.Context(), fx.rel, b); err != nil {
		t.Fatal(err)
	}
	side, err := json.Marshal(provision.SidecarRecord{Schema: 1, Name: "mail", Host: provision.SidecarHost("mail", "jobs", "cdef"), App: "jobs", Account: "cdef", Channel: "stable"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(t.Context(), provision.SidecarsPrefix("cdef", "jobs")+"mail.json", side, ""); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ready-view")

	v := readinessOf(t, fx, owner, "")
	states := map[string]string{}
	for _, it := range v.Instances {
		states[it.Untrusted.Host] = it.Region + " " + it.State + " " + reasonWords(it)
	}
	want := map[string]string{
		"shop.example.com":      "ie ready ",
		"uk.example.com":        "uk blocked link",
		"elsewhere.example.com": "ie unknown ", // the only box naming it is in uk
		"worker.example.com":    "ie blocked sidecar",
	}
	if fmt.Sprint(states) != fmt.Sprint(want) {
		t.Errorf("instances = %v\nwant        %v", states, want)
	}
	if !v.Complete || v.Unreadable != 0 {
		t.Errorf("complete %v, unreadable %d; want a complete answer", v.Complete, v.Unreadable)
	}
	if len(v.Regions) != 2 || v.Regions[0].Region != "ie" || v.Regions[0].Ready != 1 || v.Regions[0].Unknown != 1 || v.Regions[0].Blocked != 1 || v.Regions[1].Blocked != 1 {
		t.Errorf("regions = %+v", v.Regions)
	}

	for _, q := range []string{"?region=uk", "?region=UK", "?region=London+%28UK%29"} {
		v := readinessOf(t, fx, owner, q)
		if len(v.Instances) != 1 || v.Instances[0].Untrusted.Host != "uk.example.com" || len(v.Regions) != 1 {
			t.Errorf("%s = %+v, want the one uk instance", q, v)
		}
	}
	if st, body := getRaw(t, fx.ts.URL+readinessPath+"?region=nowhere", owner); st != http.StatusBadRequest || !strings.Contains(body, `"error"`) {
		t.Errorf("unknown region = %d %s, want a 400 that says so", st, body)
	}
}

// TestAPISystemHAReadinessStaleBox: a box that stopped reporting proves
// nothing, and neither does a customer fleet's box naming someone's host.
func TestAPISystemHAReadinessStaleBox(t *testing.T) {
	fx := readinessFixture(t, haOrdinary("shop.example.com"))
	readinessBoxReport(t, fx.rel, "box-ie", "shop.example.com", time.Now().Add(-20*time.Minute))
	readinessFleet(t, fx)
	readinessBoxReport(t, release.NewPrefixStore(fx.rel, "fleets/pi/"), "box-ie", "shop.example.com", time.Now())
	v := readinessOf(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-ready-stale"), "")
	if len(v.Instances) != 1 || v.Instances[0].State != "unknown" {
		t.Errorf("instances = %+v, want the one, unknown", v.Instances)
	}
}

// TestAPISystemHAReadinessSecondBox: a clean box is not enough while another
// of the platform's may hold the instance too and can't say.
func TestAPISystemHAReadinessSecondBox(t *testing.T) {
	for _, tc := range []struct {
		name     string
		add      func(t *testing.T, fx *consoleFixture)
		state    string
		complete bool
	}{
		{"none", func(*testing.T, *consoleFixture) {}, "ready", true},
		{"unreadable", func(t *testing.T, fx *consoleFixture) { readinessPutRaw(t, fx.rel, "status/boxes/other.json", "{") }, "unknown", false},
		{"silent", func(t *testing.T, fx *consoleFixture) {
			readinessBoxReport(t, fx.rel, "box-ie-2", "shop.example.com", time.Now().Add(-20*time.Minute))
		}, "unknown", true},
		{"serving it, with no layout", func(t *testing.T, fx *consoleFixture) {
			b := status.CollectBox([]registry.Route{{Host: "shop.example.com", Kind: "instance", Account: "cdef", App: "shop", ServingVersion: "v1"}}, status.Probes{Release: "v1"}, time.Now())
			b.Label = "box-ie-2"
			if err := status.WriteBox(t.Context(), fx.rel, b); err != nil {
				t.Fatal(err)
			}
		}, "unknown", true},
		{"in no known region", func(t *testing.T, fx *consoleFixture) {
			readinessBoxReport(t, fx.rel, "box-new", "shop.example.com", time.Now())
		}, "unknown", true},
		{"a customer's, unreadable", func(t *testing.T, fx *consoleFixture) {
			readinessFleet(t, fx)
			readinessPutRaw(t, fx.rel, "fleets/pi/status/boxes/other.json", "{")
		}, "ready", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := readinessFixture(t, haOrdinary("shop.example.com"))
			readinessBoxReport(t, fx.rel, "box-ie", "shop.example.com", time.Now())
			tc.add(t, fx)
			v := readinessOf(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-ready-second"), "")
			if len(v.Instances) != 1 || v.Instances[0].State != tc.state || v.Complete != tc.complete {
				t.Errorf("complete %v, instances %+v; want %v and %s", v.Complete, v.Instances, tc.complete, tc.state)
			}
		})
	}
}

// TestAPISystemHAReadinessSharedHost: two records with one host can't both
// own the check of it.
func TestAPISystemHAReadinessSharedHost(t *testing.T) {
	other := haOrdinary("shop.example.com")
	other.App, other.Slug = "blog", "blog"
	fx := readinessFixture(t, haOrdinary("shop.example.com"), other)
	readinessBoxReport(t, fx.rel, "box-ie", "shop.example.com", time.Now())
	v := readinessOf(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-ready-shared"), "")
	if len(v.Instances) != 2 {
		t.Fatalf("instances = %+v, want both", v.Instances)
	}
	for _, it := range v.Instances {
		if it.State != "blocked" || reasonWords(it) != "invalid" || it.CheckedAt != nil {
			t.Errorf("%s = %+v, want blocked, invalid, with no check", it.Untrusted.App, it)
		}
	}
}

func readinessPutRaw(t *testing.T, st release.Store, key, body string) {
	t.Helper()
	if _, err := st.Put(t.Context(), key, []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

func readinessFleet(t *testing.T, fx *consoleFixture) {
	t.Helper()
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: fx.sqid, Bucket: "pi-bucket"}); err != nil {
		t.Fatal(err)
	}
}

// TestAPISystemHAReadinessFailedRead: a record that would not come back is
// counted, as one that won't parse is.
func TestAPISystemHAReadinessFailedRead(t *testing.T) {
	var failing string
	fx := readinessFixtureOn(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store { return failedReads{s, &failing} }},
		haOrdinary("shop.example.com"), haOrdinary("lost.example.com"))
	failing = provision.RecordKey("cdef", "shop", "lost.example.com")
	v := readinessOf(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-ready-failed"), "")
	if v.Complete || v.Unreadable != 1 || len(v.Instances) != 1 {
		t.Errorf("complete %v, unreadable %d, %d instances; want an incomplete answer, one unreadable", v.Complete, v.Unreadable, len(v.Instances))
	}
}

type failedReads struct {
	release.Store
	key *string
}

func (s failedReads) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == *s.key {
		return nil, "", errors.New("the store is slow today")
	}
	return s.Store.Get(ctx, key)
}

func TestAPISystemHAReadinessNoBucket(t *testing.T) {
	fx := readinessFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ready-bucketless")
	fx.srv.cfg.Releases = nil
	if st, body := getRaw(t, fx.ts.URL+readinessPath, owner); st != http.StatusServiceUnavailable || !strings.Contains(body, `"error"`) {
		t.Errorf("no bucket = %d %s, want a 503 that says so", st, body)
	}
}

func TestAPISystemHAReadinessEmptyAndUnreadable(t *testing.T) {
	fx := readinessFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ready-empty")
	if _, body := getRaw(t, fx.ts.URL+readinessPath, owner); strings.Contains(body, "null") {
		t.Errorf("an empty answer holds null: %s", body)
	}
	fx = readinessFixture(t, haOrdinary("shop.example.com"))
	if _, err := fx.rel.Put(t.Context(), provision.RecordKey("cdef", "shop", "broken.example.com"), []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	v := readinessOf(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-ready-unread"), "")
	if v.Complete || v.Unreadable != 1 || len(v.Instances) != 1 {
		t.Errorf("complete %v, unreadable %d, %d instances; want an incomplete answer that keeps the other", v.Complete, v.Unreadable, len(v.Instances))
	}
}

// readOnlyStore fails every write once armed.
type readOnlyStore struct {
	release.Store
	armed *bool
	wrote *[]string
}

func (s readOnlyStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if *s.armed {
		*s.wrote = append(*s.wrote, "put "+key)
		return "", errors.New("read only")
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s readOnlyStore) Delete(ctx context.Context, key string) error {
	if *s.armed {
		*s.wrote = append(*s.wrote, "delete "+key)
		return errors.New("read only")
	}
	return s.Store.Delete(ctx, key)
}

func TestAPISystemHAReadinessWritesNothing(t *testing.T) {
	armed, wrote := false, []string{}
	fx := readinessFixtureOn(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store { return readOnlyStore{s, &armed, &wrote} }},
		haOrdinary("shop.example.com"))
	readinessBoxReport(t, fx.rel, "box-ie", "shop.example.com", time.Now())
	owner := cliToken(t, fx, "paul@keymail.dev", "code-ready-writes")
	armed = true
	v := readinessOf(t, fx, owner, "")
	if len(wrote) != 0 || len(v.Instances) != 1 || v.Instances[0].State != "ready" {
		t.Errorf("wrote %v, instances %+v", wrote, v.Instances)
	}
}

// TestAPISystemHAReadinessMarksUntrusted: what an app chose (its name, its
// host, its files' names) is only ever under an "untrusted" key.
func TestAPISystemHAReadinessMarksUntrusted(t *testing.T) {
	rec := haOrdinary("zz-marker.example.com")
	rec.App, rec.Slug = "zz-marker", "zz-marker"
	fx := readinessFixture(t, rec)
	readinessBoxReport(t, fx.rel, "box-ie", rec.Host, time.Now(), status.HAFileLoss{Reason: "link", Count: 1, Examples: []string{`"zz-marker"`}})
	_, body := getRaw(t, fx.ts.URL+readinessPath, cliToken(t, fx, "paul@keymail.dev", "code-ready-marks"))
	var doc any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	found := 0
	var walk func(v any, path []string)
	walk = func(v any, path []string) {
		switch v := v.(type) {
		case map[string]any:
			for k, c := range v {
				walk(c, append(slices.Clone(path), k))
			}
		case []any:
			for _, c := range v {
				walk(c, path)
			}
		case string:
			if strings.Contains(v, "zz-marker") {
				found++
				if !slices.Contains(path, "untrusted") {
					t.Errorf("%s holds %q outside untrusted", strings.Join(path, "."), v)
				}
			}
		}
	}
	walk(doc, nil)
	if found != 3 {
		t.Errorf("found the marker %d times, want the app, the host and the file", found)
	}
}

// readinessNames labels box-ie and box-ie-2 as the home and box-uk as London.
func readinessNames() regionlabel.Names {
	return regionlabel.NamesFrom(edgesfile.Snapshot{Complete: true, Files: []edgesfile.PlacementView{
		{V: 1, Box: "box-ie", Placement: "ie", Region: "eu-west-1"},
		{V: 1, Box: "box-ie-2", Placement: "ie", Region: "eu-west-1"},
		{V: 1, Box: "box-uk", Placement: "uk", Region: "eu-west-2"},
	}}, "ie")
}
