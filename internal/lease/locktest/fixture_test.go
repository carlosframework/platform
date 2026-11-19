package locktest

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func do(t *testing.T, f *LockFixture, method, path string, hdr map[string]string, body string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, f.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// The conditional writes S3 answers, the log, a fault on the n-th request
// of a verb, the write hook and ListObjectsV2's max-keys.
func TestLockFixtureSpeaksConditionalS3(t *testing.T) {
	f := NewLockFixture(t)
	lock := "/locks/instances/h/lock.json"
	if st, _, _ := do(t, f, "GET", lock, nil, ""); st != 404 {
		t.Fatalf("absent GET %d", st)
	}
	st, _, h := do(t, f, "PUT", lock, map[string]string{"If-None-Match": "*"}, `{"owner":"a"}`)
	if st != 200 || h.Get("ETag") == "" {
		t.Fatalf("create %d %q", st, h.Get("ETag"))
	}
	etag := h.Get("ETag")
	if st, _, _ := do(t, f, "PUT", lock, map[string]string{"If-None-Match": "*"}, `{"owner":"b"}`); st != 412 {
		t.Fatalf("second create %d", st)
	}
	if st, _, _ := do(t, f, "PUT", lock, map[string]string{"If-Match": `"nope"`}, `{"owner":"b"}`); st != 412 {
		t.Fatalf("stale If-Match %d", st)
	}
	if st, _, _ := do(t, f, "PUT", "/locks/other", map[string]string{"If-Match": etag}, `x`); st != 404 {
		t.Fatalf("If-Match on an absent key %d", st)
	}
	if st, body, h := do(t, f, "GET", lock, nil, ""); st != 200 || body != `{"owner":"a"}` || h.Get("ETag") != etag {
		t.Fatalf("GET %d %q %q", st, body, h.Get("ETag"))
	}
	var hooked []string
	f.BeforeWrite(func(m, k string) { hooked = append(hooked, m+" "+k) })
	if st, _, _ := do(t, f, "PUT", lock, map[string]string{"If-Match": strings.Trim(etag, `"`)}, `{"owner":"c"}`); st != 200 || f.LockOwner("instances/h") != "c" {
		t.Fatalf("If-Match %d owner %q", st, f.LockOwner("instances/h"))
	}
	f.PutObject("instances/h/files/0/manifest.json", []byte(`{}`))
	f.FailNth("PUT", 2, 503)
	if st, _, _ := do(t, f, "PUT", "/locks/a", nil, `1`); st != 200 {
		t.Fatalf("first PUT after FailNth(2) %d", st)
	}
	if st, _, _ := do(t, f, "PUT", "/locks/b", nil, `1`); st != 503 {
		t.Fatalf("second PUT after FailNth(2) %d", st)
	}
	if st, body, _ := do(t, f, "GET", "/locks?list-type=2&prefix=instances/h/&max-keys=1", nil, ""); st != 200 ||
		!strings.Contains(body, "<Key>instances/h/files/0/manifest.json</Key>") || strings.Contains(body, "lock.json") || !strings.Contains(body, "<IsTruncated>true</IsTruncated>") {
		t.Fatalf("LIST %d %s", st, body)
	}
	f.FailNext("DELETE", 500)
	if st, _, _ := do(t, f, "DELETE", lock, nil, ""); st != 500 || f.LockBody("instances/h") == nil {
		t.Fatalf("failed DELETE %d", st)
	}
	if st, _, _ := do(t, f, "DELETE", lock, map[string]string{"If-Match": etag}, ""); st != 412 {
		t.Fatalf("stale DELETE %d", st)
	}
	if st, _, _ := do(t, f, "DELETE", lock, nil, ""); st != 204 || f.LockBody("instances/h") != nil {
		t.Fatalf("DELETE %d", st)
	}
	want := []string{"GET instances/h/lock.json", "PUT instances/h/lock.json", "PUT instances/h/lock.json", "PUT instances/h/lock.json",
		"PUT other", "GET instances/h/lock.json", "PUT instances/h/lock.json", "PUT a", "PUT b", "LIST instances/h/",
		"DELETE instances/h/lock.json", "DELETE instances/h/lock.json", "DELETE instances/h/lock.json"}
	if got := f.Requests(); !slices.Equal(got, want) {
		t.Fatalf("log\n%q\nwant\n%q", got, want)
	}
	if want := []string{"PUT instances/h/lock.json", "PUT a", "DELETE instances/h/lock.json", "DELETE instances/h/lock.json"}; !slices.Equal(hooked, want) {
		t.Fatalf("hooked %q, want %q", hooked, want)
	}
}

// A matching fault fails only the request it matches, however many others
// come first; the after-write hook runs once the write is visible and
// holds back its answer.
func TestLockFixtureMatchingFaultAndLateAck(t *testing.T) {
	f := NewLockFixture(t)
	f.FailNextMatching("PUT", 403, func(key string, body []byte) bool { return strings.Contains(string(body), "marker") })
	if st, _, _ := do(t, f, "PUT", "/locks/a", nil, `renewal`); st != 200 {
		t.Fatalf("unmatched PUT %d", st)
	}
	if st, _, _ := do(t, f, "PUT", "/locks/a", nil, `marker`); st != 403 || string(f.objects["a"].body) != "renewal" {
		t.Fatalf("matched PUT %d", st)
	}
	if st, _, _ := do(t, f, "PUT", "/locks/a", nil, `marker`); st != 200 {
		t.Fatalf("the fault fired twice: %d", st)
	}
	var visible bool
	f.AfterWrite(func(m, k string) { visible = string(f.LockBody("p")) == "late" })
	if st, _, _ := do(t, f, "PUT", "/locks/p/lock.json", nil, `late`); st != 200 || !visible {
		t.Fatalf("after-write hook: %d, write visible %v", st, visible)
	}
}

// Every object lists as its one current version, and a copy names the
// source's current version: a storage-generations take's listing and
// copies run against the fixture.
func TestLockFixtureListsVersionsAndCopies(t *testing.T) {
	f := NewLockFixture(t)
	f.PutObject("p/0000/a.ltx", []byte("one"))
	f.PutObject("p/0000/b.ltx", []byte("two"))
	f.PutObject("q/x", []byte("other"))
	st, body, _ := do(t, f, "GET", "/locks?versions&prefix=p/", nil, "")
	if st != 200 || !strings.Contains(body, "<ListVersionsResult") || strings.Count(body, "<Version>") != 2 || strings.Contains(body, "q/x") || !strings.Contains(body, "<IsLatest>true</IsLatest>") {
		t.Fatalf("list versions %d %s", st, body)
	}
	if st, body, _ := do(t, f, "GET", "/locks?versions&prefix=p/&max-keys=1", nil, ""); st != 200 || strings.Count(body, "<Version>") != 1 || !strings.Contains(body, "<IsTruncated>true</IsTruncated>") || !strings.Contains(body, "<NextKeyMarker>p/0000/a.ltx</NextKeyMarker>") {
		t.Fatalf("a page %d %s", st, body)
	}
	if st, body, _ := do(t, f, "GET", "/locks?versions&prefix=p/&key-marker=p/0000/a.ltx", nil, ""); st != 200 || !strings.Contains(body, "p/0000/b.ltx") || strings.Contains(body, "p/0000/a.ltx</Key>") {
		t.Fatalf("the next page %d %s", st, body)
	}
	v := f.objects["p/0000/a.ltx"].version
	if st, _, _ := do(t, f, "PUT", "/locks/g/0000/a.ltx", map[string]string{"x-amz-copy-source": "locks/p/0000/a.ltx?versionId=v0"}, ""); st != 404 {
		t.Fatalf("a copy of a version that is not current: %d", st)
	}
	if st, _, _ := do(t, f, "PUT", "/locks/g/0000/a.ltx", map[string]string{"x-amz-copy-source": "locks/p/0000/a.ltx?versionId=" + v, "If-None-Match": "*"}, ""); st != 200 || string(f.objects["g/0000/a.ltx"].body) != "one" {
		t.Fatalf("copy %d", st)
	}
	if st, _, _ := do(t, f, "PUT", "/locks/g/0000/a.ltx", map[string]string{"x-amz-copy-source": "locks/p/0000/b.ltx?versionId=" + f.objects["p/0000/b.ltx"].version, "If-None-Match": "*"}, ""); st != 412 || string(f.objects["g/0000/a.ltx"].body) != "one" {
		t.Fatalf("a create-only copy over a present key: %d", st)
	}
	reqs := strings.Join(f.Requests(), ",")
	if !strings.Contains(reqs, "LISTV p/") || !strings.Contains(reqs, "COPY g/0000/a.ltx") {
		t.Fatalf("request log %s", reqs)
	}
}
