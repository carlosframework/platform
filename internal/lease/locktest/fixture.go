// Package locktest is an in-process S3 endpoint for lease tests: one
// bucket of plain (unversioned) objects, served path-style over HTTP on
// 127.0.0.1, with ETags, conditional PUT and DELETE (If-Match,
// If-None-Match: *), ListObjectsV2, a request log, fault injection and a
// hook before each write. Each object also carries the id of its one
// version, so a storage-generations take runs against it through the
// production clients: ListObjectVersions lists every object as its only,
// current version, and CopyObject copies the current version it names.
//
// It imports nothing from the platform, so package lease's own tests, as
// well as anyone else's, can use it without an import cycle (leasetest
// imports lease, so lease's in-package tests cannot import leasetest).
package locktest

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// FixtureBucket is the one bucket a LockFixture serves.
const FixtureBucket = "locks"

type object struct {
	body     []byte
	etag     string // quoted, as S3 sends it
	modified time.Time
	version  string // a new id at every write; no older version is kept
}

// LockFixture is the endpoint and its state. Its methods are safe to call
// from any goroutine, hooks included.
type LockFixture struct {
	Bucket string // the bucket to pass to lease.Acquire
	URL    string // the endpoint, also in CARLOS_S3_ENDPOINT

	mu          sync.Mutex
	objects     map[string]object
	log         []string
	seen        map[string]int         // verb -> requests served so far
	failAt      map[string]map[int]int // verb -> request number -> status
	failWhen    []matchFault
	loseAnswer  func(key string, body []byte) bool
	beforeRead  func(key string)
	beforeWrite func(method, key string)
	afterWrite  func(method, key string)
	// replicaFaults is every FailReplicaPuts fault in force, by id, to
	// its prefix.
	replicaFaults map[int]string
	nextFault     int
	versions      int // the last version id handed out
}

// matchFault fails the next request of verb whose key and body match.
type matchFault struct {
	verb   string
	status int
	match  func(key string, body []byte) bool
}

// NewLockFixture starts the endpoint for the test's life and points the
// AWS SDK and the lease package at it: static test credentials, no shared
// config or IMDS, and CARLOS_S3_ENDPOINT. It uses t.Setenv, so the test
// cannot run in parallel.
func NewLockFixture(t testing.TB) *LockFixture {
	t.Helper()
	f := &LockFixture{Bucket: FixtureBucket, objects: map[string]object{}, seen: map[string]int{}, failAt: map[string]map[int]int{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve)) // 127.0.0.1 only
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "test-key", "AWS_SECRET_ACCESS_KEY": "test-secret", "AWS_SESSION_TOKEN": "", "AWS_PROFILE": "",
		"AWS_EC2_METADATA_DISABLED": "true", "AWS_CONFIG_FILE": "/nonexistent", "AWS_SHARED_CREDENTIALS_FILE": "/nonexistent",
		"CARLOS_S3_ENDPOINT": srv.URL,
	} {
		t.Setenv(k, v)
	}
	return f
}

// lockKey is where lease keeps a prefix's lock.
func lockKey(prefix string) string {
	if prefix == "" {
		return "lock.json"
	}
	return prefix + "/lock.json"
}

// PutLock stores body as prefix's lock.json, unconditionally and without
// a log entry: the test's own setup, not a request.
func (f *LockFixture) PutLock(prefix string, body []byte) { f.PutObject(lockKey(prefix), body) }

// PutObject stores body at key, as PutLock does.
func (f *LockFixture) PutObject(key string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.storeLocked(key, body)
}

// PutObjectAt is PutObject of an object that was last modified at at.
func (f *LockFixture) PutObjectAt(key string, body []byte, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := f.storeLocked(key, body)
	o.modified = at.UTC()
	f.objects[key] = o
}

// LockBody is prefix's lock.json as stored now, nil when there is none.
func (f *LockFixture) LockBody(prefix string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.objects[lockKey(prefix)]
	if !ok {
		return nil
	}
	return append([]byte(nil), o.body...)
}

// Object is key's body as stored now, without a request; false when there
// is none.
func (f *LockFixture) Object(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.objects[key]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), o.body...), true
}

// LockOwner is the "owner" field of prefix's lock.json, "" when there is
// no lock or it is not JSON.
func (f *LockFixture) LockOwner(prefix string) string {
	var l struct {
		Owner string `json:"owner"`
	}
	_ = json.Unmarshal(f.LockBody(prefix), &l)
	return l.Owner
}

// Requests is every request served, in order: "GET key", "HEAD key",
// "PUT key", "DELETE key", "LIST prefix", "LISTV prefix" (a
// ListObjectVersions) or "COPY key" (a CopyObject, its destination). A request a fault failed is
// listed too. The SDK retries 5xx answers by itself, so a retried request
// appears once per attempt.
func (f *LockFixture) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

// FailNext fails the next request of verb ("GET", "HEAD", "PUT", "DELETE",
// "LIST", "LISTV" or "COPY") with status, before it touches any object.
func (f *LockFixture) FailNext(verb string, status int) { f.FailNth(verb, 1, status) }

// FailNth fails the n-th request of verb from now (n from 1) with status.
func (f *LockFixture) FailNth(verb string, n int, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAt[verb] == nil {
		f.failAt[verb] = map[int]int{}
	}
	f.failAt[verb][f.seen[verb]+n] = status
}

// BeforeWrite runs hook before each PUT or DELETE is applied, after it is
// logged and before its condition is checked, with no lock held: a hook
// may change the store (PutLock) to stage a race.
func (f *LockFixture) BeforeWrite(hook func(method, key string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beforeWrite = hook
}

// BeforeRead runs hook before each GET of an object is answered, after it is
// logged, with no lock held: a hook may change the store (PutLock) to make
// a write land between two reads.
func (f *LockFixture) BeforeRead(hook func(key string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beforeRead = hook
}

// FailNextMatching fails the next request of verb whose key and body
// match with status, before it touches any object. Unlike FailNext it
// does not count requests, so a request it does not match (a lease
// renewal, say) cannot use it up.
func (f *LockFixture) FailNextMatching(verb string, status int, match func(key string, body []byte) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failWhen = append(f.failWhen, matchFault{verb: verb, status: status, match: match})
}

// LoseNextAnswer applies the next PUT whose key and body match, and then
// drops its connection without an answer: the write is stored and the
// client cannot know it. The SDK sends such a request again by itself, and
// that one meets the lock the first one wrote.
func (f *LockFixture) LoseNextAnswer(match func(key string, body []byte) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loseAnswer = match
}

// AfterWrite runs hook after each PUT or DELETE has been decided (applied,
// or refused by its condition) and before its answer is sent, with no
// lock held: a hook that sleeps makes a write land on time and its
// acknowledgement arrive late. A request a fault failed does not run it.
func (f *LockFixture) AfterWrite(hook func(method, key string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterWrite = hook
}

// FailReplicaPuts fails every PUT under prefix with 403 AccessDenied,
// which the SDK does not retry, until heal is called: replication's
// writes fail, as they do when the bucket refuses them. The prefix's own
// lock.json is spared, so the lease is still taken, renewed and released.
// Faults stack; each heal lifts only its own.
func (f *LockFixture) FailReplicaPuts(prefix string) (heal func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replicaFaults == nil {
		f.replicaFaults = map[int]string{}
	}
	f.nextFault++
	id := f.nextFault
	f.replicaFaults[id] = prefix
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.replicaFaults, id)
	}
}

// replicaFaultLocked reports whether a FailReplicaPuts fault covers a PUT
// of key. The caller holds f.mu.
func (f *LockFixture) replicaFaultLocked(key string) bool {
	for _, prefix := range f.replicaFaults {
		under := prefix == "" || strings.HasPrefix(key, prefix+"/")
		if under && key != lockKey(prefix) {
			return true
		}
	}
	return false
}

func (f *LockFixture) storeLocked(key string, body []byte) object {
	sum := md5.Sum(body)
	f.versions++
	o := object{body: append([]byte(nil), body...), etag: `"` + hex.EncodeToString(sum[:]) + `"`, modified: time.Now().UTC(),
		version: "v" + strconv.Itoa(f.versions)}
	f.objects[key] = o
	return o
}

func s3error(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	io.WriteString(w, "<Error><Code>"+code+"</Code><Message>"+code+"</Message></Error>")
}

func codeFor(status int) string {
	switch status {
	case http.StatusPreconditionFailed:
		return "PreconditionFailed"
	case http.StatusNotFound:
		return "NoSuchKey"
	case http.StatusForbidden:
		return "AccessDenied"
	case http.StatusConflict:
		return "ConditionalRequestConflict"
	case http.StatusServiceUnavailable:
		return "SlowDown"
	default:
		return "InternalError"
	}
}

func etagMatches(o object, header string) bool {
	return strings.Trim(o.etag, `"`) == strings.Trim(header, `"`)
}

func (f *LockFixture) serve(w http.ResponseWriter, r *http.Request) {
	bucket, rawKey, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	key, err := url.PathUnescape(rawKey)
	if err != nil {
		s3error(w, http.StatusBadRequest, "InvalidURI")
		return
	}
	q := r.URL.Query()
	verb, subject := r.Method, key
	if r.Method == http.MethodGet && key == "" {
		verb, subject = "LIST", q.Get("prefix")
		if q.Has("versions") {
			verb = "LISTV"
		}
	}
	if r.Method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "" {
		verb = "COPY"
	}
	var body []byte
	if r.Method == http.MethodPut {
		if body, err = io.ReadAll(r.Body); err != nil {
			s3error(w, http.StatusBadRequest, "IncompleteBody")
			return
		}
	}

	f.mu.Lock()
	f.log = append(f.log, verb+" "+subject)
	f.seen[verb]++
	status, failing := f.failAt[verb][f.seen[verb]]
	delete(f.failAt[verb], f.seen[verb])
	if !failing {
		for i, m := range f.failWhen {
			if m.verb == verb && m.match(key, body) {
				status, failing = m.status, true
				f.failWhen = append(f.failWhen[:i:i], f.failWhen[i+1:]...)
				break
			}
		}
	}
	if !failing && verb == http.MethodPut && f.replicaFaultLocked(key) {
		status, failing = http.StatusForbidden, true
	}
	hook, after, onRead := f.beforeWrite, f.afterWrite, f.beforeRead
	f.mu.Unlock()
	if failing {
		s3error(w, status, codeFor(status))
		return
	}
	if bucket != f.Bucket {
		s3error(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	write := r.Method == http.MethodPut || r.Method == http.MethodDelete
	if onRead != nil && verb == http.MethodGet {
		onRead(key)
	}
	if hook != nil && write {
		hook(r.Method, key)
	}
	if after != nil && write {
		// Deferred before the unlock, so it runs after it: the write is
		// applied and visible, and the answer waits for the hook.
		defer after(r.Method, key)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	cur, exists := f.objects[key]
	switch {
	case verb == "LIST":
		f.listLocked(w, q)
	case verb == "LISTV":
		f.listVersionsLocked(w, q)
	case verb == "COPY" && key != "":
		f.copyLocked(w, r, key, exists)
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && key != "":
		if !exists {
			s3error(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		if v := q.Get("versionId"); v != "" && v != cur.version {
			s3error(w, http.StatusNotFound, "NoSuchVersion")
			return
		}
		w.Header().Set("x-amz-version-id", cur.version)
		w.Header().Set("ETag", cur.etag)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Last-Modified", cur.modified.Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.Itoa(len(cur.body)))
		if r.Method == http.MethodGet {
			w.Write(cur.body)
		}
	case r.Method == http.MethodPut && key != "":
		// S3's conditional writes: If-None-Match: * refuses a present
		// key with 412; If-Match answers 404 for an absent key and 412
		// for another ETag.
		if r.Header.Get("If-None-Match") == "*" && exists {
			s3error(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		if m := r.Header.Get("If-Match"); m != "" {
			if !exists {
				s3error(w, http.StatusNotFound, "NoSuchKey")
				return
			}
			if !etagMatches(cur, m) {
				s3error(w, http.StatusPreconditionFailed, "PreconditionFailed")
				return
			}
		}
		o := f.storeLocked(key, body)
		if f.loseAnswer != nil && f.loseAnswer(key, body) {
			f.loseAnswer = nil
			panic(http.ErrAbortHandler) // the server closes the connection; nothing is logged
		}
		w.Header().Set("ETag", o.etag)
		w.Header().Set("x-amz-version-id", o.version)
	case r.Method == http.MethodDelete && key != "":
		if m := r.Header.Get("If-Match"); m != "" {
			if !exists {
				s3error(w, http.StatusNotFound, "NoSuchKey")
				return
			}
			if !etagMatches(cur, m) {
				s3error(w, http.StatusPreconditionFailed, "PreconditionFailed")
				return
			}
		}
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		s3error(w, http.StatusNotImplemented, "NotImplemented")
	}
}

type listContents struct {
	Key          string
	LastModified string
	ETag         string
	Size         int
}

type listResult struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	Name                  string
	Prefix                string
	MaxKeys               int
	KeyCount              int
	IsTruncated           bool
	NextContinuationToken string `xml:",omitempty"`
	Contents              []listContents
	CommonPrefixes        []struct{ Prefix string }
}

// listLocked is ListObjectsV2: keys under prefix in order, at most
// max-keys (default 1000), resuming after continuation-token or
// start-after.
func (f *LockFixture) listLocked(w http.ResponseWriter, q url.Values) {
	prefix := q.Get("prefix")
	max := 1000
	if s := q.Get("max-keys"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			s3error(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		max = n
	}
	after := q.Get("start-after")
	if c := q.Get("continuation-token"); c != "" {
		after = c
	}
	entries := map[string]bool{}
	for k := range f.objects {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		dir := false
		if delimiter := q.Get("delimiter"); delimiter != "" {
			if i := strings.Index(strings.TrimPrefix(k, prefix), delimiter); i >= 0 {
				k = k[:len(prefix)+i+len(delimiter)]
				dir = true
			}
		}
		if k > after {
			entries[k] = dir
		}
	}
	var keys []string
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	res := listResult{Name: f.Bucket, Prefix: prefix, MaxKeys: max}
	if len(keys) > max {
		keys, res.IsTruncated = keys[:max], true
		if max > 0 {
			res.NextContinuationToken = keys[max-1]
		}
	}
	for _, k := range keys {
		if entries[k] {
			res.CommonPrefixes = append(res.CommonPrefixes, struct{ Prefix string }{k})
			continue
		}
		o := f.objects[k]
		res.Contents = append(res.Contents, listContents{Key: k, LastModified: o.modified.Format(time.RFC3339), ETag: o.etag, Size: len(o.body)})
	}
	res.KeyCount = len(res.Contents) + len(res.CommonPrefixes)
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, xml.Header)
	xml.NewEncoder(w).Encode(res)
}

// copyLocked is CopyObject onto key (present or not): the source is
// "<bucket>/<key>[?versionId=<id>]", which must name the source's current
// version (no other is kept); If-None-Match: * refuses a present
// destination. The caller holds f.mu.
func (f *LockFixture) copyLocked(w http.ResponseWriter, r *http.Request, key string, exists bool) {
	src := strings.TrimPrefix(r.Header.Get("x-amz-copy-source"), "/")
	srcPath, rawQ, _ := strings.Cut(src, "?")
	sq, err := url.ParseQuery(rawQ)
	if err != nil {
		s3error(w, http.StatusBadRequest, "InvalidArgument")
		return
	}
	unesc, err := url.PathUnescape(srcPath)
	if err != nil {
		s3error(w, http.StatusBadRequest, "InvalidArgument")
		return
	}
	sb, sk, _ := strings.Cut(unesc, "/")
	from, ok := f.objects[sk]
	if sb != f.Bucket || !ok {
		s3error(w, http.StatusNotFound, "NoSuchKey")
		return
	}
	if v := sq.Get("versionId"); v != "" && v != from.version {
		s3error(w, http.StatusNotFound, "NoSuchVersion")
		return
	}
	if r.Header.Get("If-None-Match") == "*" && exists {
		s3error(w, http.StatusPreconditionFailed, "PreconditionFailed")
		return
	}
	o := f.storeLocked(key, from.body)
	w.Header().Set("x-amz-version-id", o.version)
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, "<CopyObjectResult><ETag>"+html.EscapeString(o.etag)+"</ETag><LastModified>"+o.modified.Format(time.RFC3339)+"</LastModified></CopyObjectResult>")
}

type listVersion struct {
	XMLName      xml.Name `xml:"Version"`
	Key          string
	VersionId    string
	IsLatest     bool
	LastModified string
	ETag         string
	Size         int
}

type listVersionsResult struct {
	XMLName             xml.Name `xml:"ListVersionsResult"`
	Name                string
	Prefix              string
	KeyMarker           string
	NextKeyMarker       string `xml:",omitempty"`
	NextVersionIdMarker string `xml:",omitempty"`
	MaxKeys             int
	IsTruncated         bool
	Versions            []listVersion
}

// listVersionsLocked is ListObjectVersions: every object under prefix as
// its one, current version, in key order, at most max-keys (default 1000)
// a page, resuming after key-marker. The caller holds f.mu.
func (f *LockFixture) listVersionsLocked(w http.ResponseWriter, q url.Values) {
	prefix := q.Get("prefix")
	max := 1000
	if s := q.Get("max-keys"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			s3error(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		max = n
	}
	after := q.Get("key-marker")
	var keys []string
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) && k > after {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	res := listVersionsResult{Name: f.Bucket, Prefix: prefix, KeyMarker: after, MaxKeys: max}
	if len(keys) > max {
		keys, res.IsTruncated = keys[:max], true
		res.NextKeyMarker = keys[max-1]
		res.NextVersionIdMarker = f.objects[keys[max-1]].version
	}
	for _, k := range keys {
		o := f.objects[k]
		res.Versions = append(res.Versions, listVersion{Key: k, VersionId: o.version, IsLatest: true,
			LastModified: o.modified.Format(time.RFC3339), ETag: o.etag, Size: len(o.body)})
	}
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, xml.Header)
	xml.NewEncoder(w).Encode(res)
}
