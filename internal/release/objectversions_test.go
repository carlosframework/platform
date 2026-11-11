package release

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeVersionS3 is a local HTTP S3 that answers ListObjectVersions (GET
// ?versions) from an ordered entry list and DeleteObjects (POST ?delete)
// through a hook. Like S3 it reports Versions and DeleteMarkers in separate
// lists, pages by (key marker, version marker) and groups by delimiter.
type fakeVersionS3 struct {
	mu      sync.Mutex
	entries []fakeVer // sorted by key; within a key, newest first
	lists   []string  // raw query of every list request
	deletes [][]ObjectVersion
	puts    int
	failAll string // list/delete request answered 403 with this code
	answer  func(n int, ids []ObjectVersion) (int, string)
}

type fakeVer struct {
	key, id string
	marker  bool
	age     int // larger = older
}

func (f *fakeVersionS3) add(key string, ids ...string) {
	for i, id := range ids {
		f.entries = append(f.entries, fakeVer{key: key, id: id, age: i})
	}
}

func (f *fakeVersionS3) addMarker(key, id string, age int) {
	f.entries = append(f.entries, fakeVer{key: key, id: id, marker: true, age: age})
}

func (f *fakeVersionS3) sortEntries() {
	sort.SliceStable(f.entries, func(i, j int) bool {
		if f.entries[i].key != f.entries[j].key {
			return f.entries[i].key < f.entries[j].key
		}
		return f.entries[i].age < f.entries[j].age
	})
}

func xmlEsc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (f *fakeVersionS3) serve(t *testing.T) *httptest.Server {
	t.Helper()
	f.sortEntries()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		q := r.URL.Query()
		_, isDelete := q["delete"]
		_, isVersions := q["versions"]
		f.mu.Lock()
		deny := f.failAll
		f.mu.Unlock()
		switch {
		case isVersions && r.Method == http.MethodGet:
			f.mu.Lock()
			f.lists = append(f.lists, r.URL.RawQuery)
			f.mu.Unlock()
			if deny != "" {
				w.WriteHeader(403)
				fmt.Fprintf(w, `<Error><Code>%s</Code><Message>m</Message></Error>`, deny)
				return
			}
			f.list(w, q.Get("prefix"), q.Get("delimiter"), q.Get("key-marker"), q.Get("version-id-marker"), q.Get("max-keys"))
		case isDelete && r.Method == http.MethodPost:
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				Objects []struct {
					Key       string `xml:"Key"`
					VersionID string `xml:"VersionId"`
				} `xml:"Object"`
			}
			if err := xml.Unmarshal(raw, &req); err != nil {
				t.Errorf("bad DeleteObjects body: %v", err)
			}
			ids := make([]ObjectVersion, 0, len(req.Objects))
			for _, o := range req.Objects {
				ids = append(ids, ObjectVersion{Key: o.Key, VersionID: o.VersionID})
			}
			f.mu.Lock()
			n := len(f.deletes)
			f.deletes = append(f.deletes, ids)
			f.mu.Unlock()
			if deny != "" {
				w.WriteHeader(403)
				fmt.Fprintf(w, `<Error><Code>%s</Code><Message>m</Message></Error>`, deny)
				return
			}
			status, body := 200, `<?xml version="1.0" encoding="UTF-8"?><DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></DeleteResult>`
			if f.answer != nil {
				status, body = f.answer(n, ids)
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		case r.Method == http.MethodGet:
			w.WriteHeader(404)
			fmt.Fprint(w, `<Error><Code>NoSuchKey</Code><Message>no</Message></Error>`)
		case r.Method == http.MethodPut:
			f.mu.Lock()
			f.puts++
			f.mu.Unlock()
			w.Header().Set("ETag", `"e"`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeVersionS3) list(w http.ResponseWriter, prefix, delim, keyMarker, verMarker, maxKeys string) {
	max, _ := strconv.Atoi(maxKeys)
	if max <= 0 || max > 1000 {
		max = 1000
	}
	// Start after the marker: after every entry of a key lower than the
	// marker key, and after the marker version within the marker key.
	start := 0
	if keyMarker != "" {
		for start < len(f.entries) && f.entries[start].key < keyMarker {
			start++
		}
		if verMarker != "" {
			for start < len(f.entries) && f.entries[start].key == keyMarker {
				start++
				if f.entries[start-1].id == verMarker {
					break
				}
			}
		} else {
			for start < len(f.entries) && f.entries[start].key == keyMarker {
				start++
			}
		}
	}
	var vs, ms []fakeVer
	prefixes := map[string]bool{}
	count := 0
	truncated := false
	var lastKey, lastID string
	for i := start; i < len(f.entries); i++ {
		e := f.entries[i]
		if !strings.HasPrefix(e.key, prefix) {
			continue
		}
		if delim != "" {
			rest := e.key[len(prefix):]
			if j := strings.Index(rest, delim); j >= 0 {
				p := prefix + rest[:j+1]
				if !prefixes[p] {
					if count == max {
						truncated = true
						break
					}
					prefixes[p] = true
					count++
					lastKey, lastID = e.key, e.id
				}
				continue
			}
		}
		if count == max {
			truncated = true
			break
		}
		count++
		lastKey, lastID = e.key, e.id
		if e.marker {
			ms = append(ms, e)
		} else {
			vs = append(vs, e)
		}
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	fmt.Fprintf(&b, "<IsTruncated>%v</IsTruncated>", truncated)
	if truncated {
		fmt.Fprintf(&b, "<NextKeyMarker>%s</NextKeyMarker><NextVersionIdMarker>%s</NextVersionIdMarker>", xmlEsc(lastKey), xmlEsc(lastID))
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, e := range vs {
		fmt.Fprintf(&b, "<Version><Key>%s</Key><VersionId>%s</VersionId><IsLatest>false</IsLatest><LastModified>%s</LastModified></Version>",
			xmlEsc(e.key), xmlEsc(e.id), base.Add(-time.Duration(e.age)*time.Hour).Format(time.RFC3339))
	}
	for _, e := range ms {
		fmt.Fprintf(&b, "<DeleteMarker><Key>%s</Key><VersionId>%s</VersionId><IsLatest>false</IsLatest><LastModified>%s</LastModified></DeleteMarker>",
			xmlEsc(e.key), xmlEsc(e.id), base.Add(-time.Duration(e.age)*time.Hour).Format(time.RFC3339))
	}
	var ps []string
	for p := range prefixes {
		ps = append(ps, p)
	}
	sort.Strings(ps)
	for _, p := range ps {
		fmt.Fprintf(&b, "<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>", xmlEsc(p))
	}
	b.WriteString("</ListVersionsResult>")
	fmt.Fprint(w, b.String())
}

func newVersionS3(t *testing.T, f *fakeVersionS3) *S3Store {
	t.Helper()
	rgwEnv(t, f.serve(t).URL)
	s, err := NewS3Store(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestListVersionsPageMergesMarkersAndVersionsInKeyOrder(t *testing.T) {
	f := &fakeVersionS3{}
	f.add("p/b.json", "b1", "b2")
	f.addMarker("p/a.json", "am", 0) // newest of a: a marker on top
	f.add("p/a.json", "a1")
	f.entries[len(f.entries)-1].age = 1
	f.addMarker("p/c.json", "cm", 0)
	f.add("other/x.json", "x1")
	s := newVersionS3(t, f)
	got, nk, nv, err := s.ListVersionsPage(context.Background(), "p/", "", "", 0)
	if err != nil || nk != "" || nv != "" {
		t.Fatalf("err=%v markers=%q,%q", err, nk, nv)
	}
	want := []ObjectVersion{
		{"p/a.json", "am", true}, {"p/a.json", "a1", false},
		{"p/b.json", "b1", false}, {"p/b.json", "b2", false},
		{"p/c.json", "cm", true},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestListVersionsPagesThroughMidKeyBoundaryKeepingBothMarkers(t *testing.T) {
	f := &fakeVersionS3{}
	f.add("p/a.json", "a1", "a2", "a3")
	f.addMarker("p/b.json", "bm", 0)
	f.add("p/b.json", "b1")
	f.entries[len(f.entries)-1].age = 1
	s := newVersionS3(t, f)

	var all []ObjectVersion
	kmk, vmk := "", ""
	pages := 0
	for {
		page, nk, nv, err := s.ListVersionsPage(context.Background(), "p/", kmk, vmk, 2)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		all = append(all, page...)
		if nk == "" {
			if nv != "" {
				t.Fatalf("version marker %q without key marker", nv)
			}
			break
		}
		if pages == 1 && (nk != "p/a.json" || nv != "a2") {
			t.Fatalf("first page markers = %q,%q; want the mid-key pair p/a.json,a2", nk, nv)
		}
		kmk, vmk = nk, nv
	}
	if pages != 3 || len(all) != 5 {
		t.Fatalf("pages=%d entries=%v", pages, all)
	}
	seen := map[ObjectVersion]bool{}
	for _, v := range all {
		if seen[v] {
			t.Fatalf("duplicate %v across pages", v)
		}
		seen[v] = true
	}
	if !sort.SliceIsSorted(all, func(i, j int) bool { return all[i].Key < all[j].Key }) {
		t.Fatalf("not sorted by key: %v", all)
	}
	// The markers reached S3 unchanged on the second request.
	if !strings.Contains(f.lists[1], "key-marker=p%2Fa.json") || !strings.Contains(f.lists[1], "version-id-marker=a2") {
		t.Fatalf("second list query %q lacks both markers", f.lists[1])
	}
}

func TestListVersionsPageBoundsLimit(t *testing.T) {
	f := &fakeVersionS3{}
	f.add("p/a.json", "a1")
	s := newVersionS3(t, f)
	for _, lim := range []int{0, -5, 5000} {
		if _, _, _, err := s.ListVersionsPage(context.Background(), "p/", "", "", lim); err != nil {
			t.Fatal(err)
		}
	}
	for i, q := range f.lists {
		if !strings.Contains(q, "max-keys=1000") {
			t.Fatalf("request %d query %q: want max-keys=1000", i, q)
		}
	}
	if _, _, _, err := s.ListVersionsPage(context.Background(), "p/", "", "", 7); err != nil {
		t.Fatal(err)
	}
	if q := f.lists[len(f.lists)-1]; !strings.Contains(q, "max-keys=7") {
		t.Fatalf("query %q: want max-keys=7", q)
	}
}

func TestListVersionDirsFindsDeleteMarkerOnlyTreesAndCounts(t *testing.T) {
	f := &fakeVersionS3{}
	f.addMarker("apps/acct/shop/analytics/box1/days/2025-01-01.json", "m1", 0) // marker only
	f.add("apps/acct/shop/analytics/box2/days/2025-01-01.json", "v1", "v2")
	f.add("apps/acct/shop/analytics/box2/days/2025-01-02.json", "v3")
	f.add("apps/acct/shop/analytics/readme.json", "r1")
	s := newVersionS3(t, f)
	dirs, n, err := s.ListVersionDirsWithCount(context.Background(), "apps/acct/shop/analytics")
	if err != nil {
		t.Fatal(err)
	}
	want := "[apps/acct/shop/analytics/box1/ apps/acct/shop/analytics/box2/]"
	if fmt.Sprint(dirs) != want || n != 1 {
		t.Fatalf("dirs=%v requests=%d, want %s and 1", dirs, n, want)
	}
}

func TestListVersionDirsPagesAndDeduplicates(t *testing.T) {
	f := &fakeVersionS3{}
	// 1005 distinct directories overflow one 1000-entry page; two files in
	// the first directory check that a directory is reported once.
	for i := 0; i < 1005; i++ {
		f.add(fmt.Sprintf("q/d%04d/f.json", i), "v1", "v2")
	}
	f.add("q/d0000/g.json", "g1")
	s := newVersionS3(t, f)
	dirs, n, err := s.ListVersionDirsWithCount(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 1005 || dirs[0] != "q/d0000/" || dirs[1004] != "q/d1004/" || n != 2 || n != len(f.lists) {
		t.Fatalf("dirs=%d requests=%d server saw %d", len(dirs), n, len(f.lists))
	}
	if !sort.StringsAreSorted(dirs) {
		t.Fatal("dirs not sorted")
	}
}

func vers(n int) []ObjectVersion {
	out := make([]ObjectVersion, n)
	for i := range out {
		out[i] = ObjectVersion{Key: fmt.Sprintf("apps/a/x/analytics/box/days/d%04d.json", i/2), VersionID: fmt.Sprintf("v%d", i)}
	}
	return out
}

func TestDeleteVersionsSplitsAt1000AndDeduplicates(t *testing.T) {
	f := &fakeVersionS3{}
	s := newVersionS3(t, f)
	in := vers(1001)
	in = append(in, in[0], in[5]) // exact duplicates count once
	in = append(in, ObjectVersion{Key: in[0].Key, VersionID: "null", IsDeleteMarker: true})
	if err := s.DeleteVersions(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if len(f.deletes) != 2 || len(f.deletes[0]) != 1000 || len(f.deletes[1]) != 2 {
		t.Fatalf("chunk sizes: %d chunks", len(f.deletes))
	}
	for _, c := range f.deletes {
		for _, v := range c {
			if v.VersionID == "" {
				t.Fatalf("key-only delete sent: %v", v)
			}
		}
	}
	if err := s.DeleteVersions(context.Background(), nil); err != nil || len(f.deletes) != 2 {
		t.Fatalf("empty call sent a request or failed: %v", err)
	}
}

func TestDeleteVersionsRejectsInvalidIdentitiesWithoutSending(t *testing.T) {
	f := &fakeVersionS3{}
	s := newVersionS3(t, f)
	good := ObjectVersion{Key: "apps/a/x/analytics/b/days/2020-01-01.json", VersionID: "null"} // "null" is valid
	keyOnly := ObjectVersion{Key: "apps/a/x/analytics/b/days/2020-01-02.json"}
	noKey := ObjectVersion{VersionID: "v1", IsDeleteMarker: true}
	err := s.DeleteVersions(context.Background(), []ObjectVersion{keyOnly, good, noKey})
	failed := FailedVersions(err)
	if len(failed) != 2 || failed[keyOnly] == nil || failed[noKey] == nil || failed[good] != nil {
		t.Fatalf("failed = %v", failed)
	}
	if len(f.deletes) != 1 || len(f.deletes[0]) != 1 || f.deletes[0][0] != good {
		t.Fatalf("sent %v, want only the good one", f.deletes)
	}
	// Only invalid: nothing is sent at all.
	f2 := &fakeVersionS3{}
	s2 := newVersionS3(t, f2)
	if err := s2.DeleteVersions(context.Background(), []ObjectVersion{keyOnly}); err == nil || len(f2.deletes) != 0 {
		t.Fatalf("err=%v sent=%v", err, f2.deletes)
	}
}

func TestDeleteVersionsPerVersionErrorsKeepExactIdentity(t *testing.T) {
	f := &fakeVersionS3{answer: func(_ int, ids []ObjectVersion) (int, string) {
		return 200, `<?xml version="1.0" encoding="UTF-8"?><DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
<Error><Key>` + ids[1].Key + `</Key><VersionId>` + ids[1].VersionID + `</VersionId><Code>InternalError</Code><Message>boom</Message></Error>
<Error><Key>` + ids[3].Key + `</Key><VersionId>` + ids[3].VersionID + `</VersionId><Code>AccessDenied</Code><Message>nope</Message></Error></DeleteResult>`
	}}
	s := newVersionS3(t, f)
	in := vers(5)
	in[1].IsDeleteMarker = true
	err := s.DeleteVersions(context.Background(), in)
	failed := FailedVersions(err)
	if len(failed) != 2 || failed[in[1]] == nil || failed[in[3]] == nil {
		t.Fatalf("failed = %v (identities must match the input exactly, marker flag included)", failed)
	}
	if !errors.Is(err, ErrVersionAccessDenied) {
		t.Fatalf("per-object AccessDenied not detected: %v", err)
	}
	if !strings.Contains(err.Error(), "2 version(s)") {
		t.Fatalf("error text: %v", err)
	}
}

func TestVersionAccessDeniedSentinelRequestLevel(t *testing.T) {
	f := &fakeVersionS3{failAll: "AccessDenied"}
	s := newVersionS3(t, f)
	if _, _, _, err := s.ListVersionsPage(context.Background(), "p/", "", "", 10); !errors.Is(err, ErrVersionAccessDenied) {
		t.Fatalf("list: %v", err)
	}
	if _, _, err := s.ListVersionDirsWithCount(context.Background(), "p/"); !errors.Is(err, ErrVersionAccessDenied) {
		t.Fatalf("dirs: %v", err)
	}
	err := s.DeleteVersions(context.Background(), vers(3))
	if !errors.Is(err, ErrVersionAccessDenied) || len(FailedVersions(err)) != 3 {
		t.Fatalf("delete: %v", err)
	}
	// Other failures are not permission failures.
	f2 := &fakeVersionS3{failAll: "SlowDown"}
	s2 := newVersionS3(t, f2)
	if _, _, _, err := s2.ListVersionsPage(context.Background(), "p/", "", "", 10); err == nil || errors.Is(err, ErrVersionAccessDenied) {
		t.Fatalf("SlowDown: %v", err)
	}
	if err := s2.DeleteVersions(context.Background(), vers(1)); err == nil || errors.Is(err, ErrVersionAccessDenied) {
		t.Fatalf("SlowDown delete: %v", err)
	}
}

func TestDeleteVersionsCancelledMarksEveryVersionUnattempted(t *testing.T) {
	f := &fakeVersionS3{}
	s := newVersionS3(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := s.DeleteVersions(ctx, vers(1500))
	if len(FailedVersions(err)) != 1500 || !errors.Is(err, context.Canceled) {
		t.Fatalf("failed %d, err %v", len(FailedVersions(err)), err)
	}
	if len(f.deletes) != 0 {
		t.Fatalf("%d requests sent on a cancelled context", len(f.deletes))
	}
}

func TestDeleteVersionsRequestFailureStillTriesNextChunk(t *testing.T) {
	f := &fakeVersionS3{answer: func(_ int, ids []ObjectVersion) (int, string) {
		if len(ids) == 1000 { // the first chunk, however often the SDK retries it
			return 500, `<Error><Code>InternalError</Code><Message>x</Message></Error>`
		}
		return 200, `<?xml version="1.0" encoding="UTF-8"?><DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></DeleteResult>`
	}}
	s := newVersionS3(t, f)
	err := s.DeleteVersions(context.Background(), vers(1200))
	if got := len(FailedVersions(err)); got != 1000 {
		t.Fatalf("failed %d, want the first chunk's 1000", got)
	}
}

func TestDeleteVersionsBumpsChangeScopeForSuccesses(t *testing.T) {
	f := &fakeVersionS3{}
	s := newVersionS3(t, f)
	s.EnableChangeIndex()
	scoped := []ObjectVersion{
		{Key: "apps/a/x/app.json", VersionID: "v1"},
		{Key: "apps/a/x/app.json", VersionID: "v2", IsDeleteMarker: true},
	}
	if err := s.DeleteVersions(context.Background(), scoped); err != nil {
		t.Fatal(err)
	}
	if f.puts != 1 {
		t.Fatalf("change index puts = %d, want one bump for the one scope", f.puts)
	}
	// Analytics keys have no change scope: no bump.
	f.puts = 0
	if err := s.DeleteVersions(context.Background(), vers(3)); err != nil || f.puts != 0 {
		t.Fatalf("analytics versions bumped %d: %v", f.puts, err)
	}
}
