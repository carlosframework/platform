package mediahandler

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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

	"github.com/carlosframework/platform/internal/media"
)

// dropConnection, answered by OnGet or OnPut, closes the connection
// unanswered. dropAfterCommit, answered by OnPut, stores the object and
// then closes the connection unanswered (a PUT cut after the store
// committed it).
// swapAfterCommit, answered by OnPut, stores the object, then replaces
// it with other bytes of the same length (the app's own credentials
// writing under derived/), then closes the connection unanswered.
// stallBody stores the object and answers 200 with its headers, then
// sends none of the body it announced until the client goes away.
// holdPut reads the body and answers nothing until the client goes
// away, closing Held first. wrongETag stores the object and answers 200 with
// an ETag that is not its MD5.
const (
	dropConnection  = -1
	dropAfterCommit = -2
	swapAfterCommit = -3
	stallBody       = -4
	holdPut         = -5
	wrongETag       = -6
)

// testToken is the session token every transfer of s3Server carries, as
// the SDK encodes it in a query.
const testToken = "IQoJb3JpZ2luX2VjTESTtoken%2Bwith%2Fslash%3D%3D"

// testClock is a settable clock shared by the handler and s3Server.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *testClock { return &testClock{t: time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// s3Object is one object the server holds.
type s3Object struct {
	data     []byte
	etag     string // unquoted
	encoding string // Content-Encoding to answer with, if any
}

// s3Transfer is what the server presigned on one path.
type s3Transfer struct {
	method    string
	query     string            // the whole raw query, as issued
	signed    []string          // the signed header names besides host
	values    map[string]string // each signed header's signed value
	signature string
}

// s3Request is one request the server saw.
type s3Request struct {
	Method, Path  string
	Header        http.Header
	ContentLength int64
	Status        int
}

// s3Server is an httptest S3 for one execution. It answers only the
// transfers it presigned: the exact query (as decoded multisets), every
// signed header present with exactly its signed value (else 403, as a
// signature mismatch), and an unexpired grant (403 at or after the expiry
// on its clock). GET honours If-Match (412) and Range (206 from
// "bytes=N-", 416 past the end); PUT honours If-None-Match: * (412 when
// the key exists). Breaches of the presigned contract are recorded for
// Problems and CheckClean. Knobs, set before the requests they affect:
//
//   - Cuts: absolute offsets of the source; each GET whose body would
//     pass the first remaining cut sends up to it and drops the
//     connection, and the cut is used up.
//   - StallAt: an absolute offset; the GET whose body would pass it sends
//     up to it, closes Stalled, and then sends nothing until the client
//     goes away. Used once.
//   - Chunked: GETs send no Content-Length.
//   - CloseDelimited: a 200 sends neither Content-Length nor chunked
//     framing, then nothing until the client goes away.
//   - HoldGet: GET number n sends its headers, then nothing until the
//     client goes away.
//   - A store that answers wrongly: IgnoreIfMatch (serves the current
//     object whatever If-Match says), NoETag, PartialFirst (a 206 to a GET
//     with no Range), IgnoreRange (a 200 to a resume), SkewRange (a 206
//     from this many bytes later), NoTotal (a "*" total), TotalLie (added
//     to a 206's total; below 0, a consistent 206 of an object that much
//     shorter), ShortRange (a 206 of only this many bytes), TrimBody (a
//     206 body this many bytes short of its Content-Range; chunked only),
//     LengthLie (added to the next 206's Content-Length, once).
//   - OnGet(n): runs before GET number n (from 1) is served; a non-zero
//     answer is sent as the status, with no body (a 3xx with a Location
//     on this server), and dropConnection closes the connection before
//     any response.
//   - OnPut(n): the same for PUT number n (from 1), the result's
//     included; dropAfterCommit stores the object first.
type s3Server struct {
	t      *testing.T
	srv    *httptest.Server
	clock  *testClock
	expiry time.Time

	mu        sync.Mutex
	objects   map[string]*s3Object
	transfers map[string]s3Transfer
	requests  []s3Request
	problems  []string
	gets      int
	puts      int

	Cuts           []int64
	StallAt        int64
	Stalled        chan struct{}
	Chunked        bool
	CloseDelimited bool
	HoldGet        int
	IgnoreIfMatch  bool
	NoETag         bool
	PartialFirst   bool
	IgnoreRange    bool
	SkewRange      int64
	NoTotal        bool
	TotalLie       int64
	ShortRange     int64
	TrimBody       int64
	LengthLie      int64
	OnGet          func(n int) int
	OnPut          func(n int) int
	Held           chan struct{}
}

// newS3 starts a server whose grant expires an hour after clock's now.
func newS3(t *testing.T, clock *testClock) *s3Server {
	return newS3On(t, clock, httptest.NewServer)
}

// newS3On is newS3 started by start: httptest.NewTLSServer for HTTPS.
func newS3On(t *testing.T, clock *testClock, start func(http.Handler) *httptest.Server) *s3Server {
	s := &s3Server{t: t, clock: clock, expiry: clock.Now().Add(time.Hour), objects: map[string]*s3Object{}, transfers: map[string]s3Transfer{}, Stalled: make(chan struct{}), Held: make(chan struct{})}
	s.srv = start(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

const (
	srcPath    = "/src/uploads/clip%20one.mov"
	outPrefix  = "/out/derived/clip/"
	resultPath = "/results/media-results/0123456789abcdef0123456789abcdef.json"
	testETag   = "9b2cf535f27731c974343645a3985328"
	testExec   = "0123456789abcdef0123456789abcdef"
)

// payload puts data at the source and presigns the execution's five
// transfers; the byte cap is limit.
func (s *s3Server) payload(t *testing.T, preset string, data []byte, limit int64) media.Payload {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[srcPath] = &s3Object{data: data, etag: testETag}
	tr := media.Transfers{OutPrefix: s.srv.URL + outPrefix}
	presign := func(method, path, xid string, values map[string]string) (base, rest string) {
		var signed []string
		for k := range values {
			signed = append(signed, k)
		}
		sig := make([]byte, 32)
		if _, err := rand.Read(sig); err != nil {
			t.Fatal(err)
		}
		sigHex := hex.EncodeToString(sig)
		date := s.clock.Now().UTC().Format("20060102T150405Z")
		names := append([]string{"host"}, signed...)
		sort.Strings(names)
		q := "X-Amz-Algorithm=AWS4-HMAC-SHA256" +
			"&X-Amz-Credential=ASIATESTTESTTESTTEST%2F" + date[:8] + "%2Fus-east-1%2Fs3%2Faws4_request" +
			"&X-Amz-Date=" + date +
			"&X-Amz-Expires=3600" +
			"&X-Amz-Security-Token=" + testToken +
			"&X-Amz-SignedHeaders=" + strings.Join(names, "%3B") +
			"&x-id=" + xid +
			"&X-Amz-Signature=" + sigHex
		b, shared, rest, err := media.SplitPresigned(s.srv.URL + path + "?" + q)
		if err != nil {
			t.Fatal(err)
		}
		if tr.Shared == "" {
			tr.Shared = shared
		}
		s.transfers[path] = s3Transfer{method: method, query: q, signed: signed, values: values, signature: sigHex}
		return b, rest
	}
	base, rest := presign("GET", srcPath, "GetObject", map[string]string{"if-match": `"` + testETag + `"`})
	tr.Source = media.Transfer{URL: base, Method: "GET", Query: rest, Header: map[string]string{"If-Match": `"` + testETag + `"`}}
	for _, name := range media.OutputNames(preset) {
		_, rest := presign("PUT", outPrefix+name, "PutObject", map[string]string{"content-type": media.ContentType(name), "if-none-match": "*"})
		tr.Outputs = append(tr.Outputs, media.Transfer{Name: name, Method: "PUT", Query: rest, Header: map[string]string{"Content-Type": media.ContentType(name), "If-None-Match": "*"}})
	}
	base, rest = presign("PUT", resultPath, "PutObject", map[string]string{"content-type": "application/json", "if-none-match": "*"})
	tr.Result = media.Transfer{URL: base, Method: "PUT", Query: rest, Header: map[string]string{"Content-Type": "application/json", "If-None-Match": "*"}}
	return media.Payload{
		V: media.PayloadVersion, Execution: testExec, Preset: preset,
		Limits:    media.JobLimits{SourceBytes: limit, GrantedMS: 600000, GrantedBy: "class", MaxMS: 3600000, OutputBytes: 1 << 30},
		Expiry:    s.expiry.Unix(),
		Transfers: tr,
	}
}

// progress presigns the progress object's PUT, on the grant payload made,
// and answers its own query (media.ProgressEnv's value). Its shared
// parameters are the payload's: the clock has not moved between them.
func (s *s3Server) progress(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	path := strings.TrimSuffix(resultPath, ".json") + ".progress.json"
	tr := s.transfers[resultPath]
	sig := strings.Repeat("5", 64)
	tr.query = strings.Replace(strings.Replace(tr.query, tr.signature, sig, 1), "%3Bif-none-match", "", 1)
	tr.signature, tr.signed = sig, []string{"content-type"}
	tr.values = map[string]string{"content-type": "application/json"}
	s.transfers[path] = tr
	_, _, rest, err := media.SplitPresigned(s.srv.URL + path + "?" + tr.query)
	if err != nil {
		t.Fatal(err)
	}
	return rest
}

// secrets are the strings no log line or error may contain.
func (s *s3Server) secrets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{testToken, "X-Amz", "x-amz", "X-Amz-Signature", s.srv.URL, "uploads/clip"}
	if tok, err := url.QueryUnescape(testToken); err == nil {
		out = append(out, tok)
	}
	for _, tr := range s.transfers {
		out = append(out, tr.signature)
	}
	return out
}

// Requests is every request so far.
func (s *s3Server) Requests() []s3Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]s3Request(nil), s.requests...)
}

// Problems are the breaches of the presigned contract so far.
func (s *s3Server) Problems() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.problems...)
}

// CheckClean fails t if any request broke the presigned contract.
func (s *s3Server) CheckClean(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.problems {
		t.Errorf("s3 server: %s", p)
	}
}

func (s *s3Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	n := 0
	hook := s.OnGet
	switch r.Method {
	case "GET":
		s.gets++
		n = s.gets
	case "PUT":
		s.puts++
		n = s.puts
		hook = s.OnPut
	}
	s.mu.Unlock()
	forced := 0
	if hook != nil && n > 0 {
		forced = hook(n)
	}
	s.mu.Lock()
	rec := s3Request{Method: r.Method, Path: r.URL.EscapedPath(), Header: r.Header.Clone(), ContentLength: r.ContentLength}
	status, deferred := s.decide(r, forced)
	rec.Status = status
	s.requests = append(s.requests, rec)
	s.mu.Unlock()
	if deferred != nil {
		deferred(w)
		return
	}
	if status == dropConnection {
		panic(http.ErrAbortHandler)
	}
	if status >= 300 && status < 400 {
		w.Header().Set("Location", s.srv.URL+"/elsewhere")
	}
	w.WriteHeader(status)
}

// decide checks a request under s.mu and answers its status, or a
// function that writes the whole response (outside the lock).
func (s *s3Server) decide(r *http.Request, forced int) (int, func(http.ResponseWriter)) {
	path := r.URL.EscapedPath()
	tr, ok := s.transfers[path]
	if !ok || tr.method != r.Method {
		s.problems = append(s.problems, r.Method+" of a path never presigned")
		return http.StatusForbidden, nil
	}
	if !sameQuery(r.URL.RawQuery, tr.query) {
		s.problems = append(s.problems, r.Method+" with a query other than the presigned one")
		return http.StatusForbidden, nil
	}
	for _, name := range tr.signed {
		if got := r.Header.Values(name); len(got) != 1 || got[0] != tr.values[name] {
			s.problems = append(s.problems, r.Method+" without its signed "+name+" value")
			return http.StatusForbidden, nil
		}
	}
	if !s.clock.Now().Before(s.expiry) {
		return http.StatusForbidden, nil
	}
	if r.Method == "PUT" && forced <= dropAfterCommit {
		return s.putForced(r, forced)
	}
	if forced != 0 {
		return forced, nil
	}
	if r.Method == "PUT" {
		return s.put(r)
	}
	return s.get(r)
}

func (s *s3Server) get(r *http.Request) (int, func(http.ResponseWriter)) {
	obj, ok := s.objects[r.URL.EscapedPath()]
	if !ok {
		return http.StatusNotFound, nil
	}
	if !s.IgnoreIfMatch && r.Header.Get("If-Match") != `"`+obj.etag+`"` {
		return http.StatusPreconditionFailed, nil
	}
	size := int64(len(obj.data))
	start, status := int64(0), http.StatusOK
	if rg := r.Header.Get("Range"); rg != "" && !s.IgnoreRange {
		v, ok := strings.CutPrefix(rg, "bytes=")
		v, ok2 := strings.CutSuffix(v, "-")
		n, err := strconv.ParseInt(v, 10, 64)
		if !ok || !ok2 || err != nil || n < 0 {
			s.problems = append(s.problems, "a Range other than bytes=N-")
			return http.StatusBadRequest, nil
		}
		if n >= size {
			return http.StatusRequestedRangeNotSatisfiable, nil
		}
		start, status = min(n+s.SkewRange, size-1), http.StatusPartialContent
	} else if rg == "" && s.PartialFirst {
		status = http.StatusPartialContent
	}
	last := size // the range's exclusive end
	length := size - start
	if status == http.StatusPartialContent {
		if s.TotalLie < 0 {
			size += s.TotalLie
			last = size
		}
		if s.ShortRange > 0 {
			last = min(start+s.ShortRange, size)
		}
		length = last - start
	}
	declared := length
	send := last // the exclusive end of the bytes sent
	if status == http.StatusPartialContent {
		declared += s.LengthLie
		s.LengthLie = 0
		if s.TrimBody > 0 {
			send -= s.TrimBody
		}
	}
	cut, stall := false, false
	if len(s.Cuts) > 0 && s.Cuts[0] > start && s.Cuts[0] < send {
		send, cut = s.Cuts[0], true
		s.Cuts = s.Cuts[1:]
	}
	if s.StallAt > start && s.StallAt < send {
		send, stall, cut = s.StallAt, true, false
		s.StallAt = 0
	}
	body := obj.data[start:send]
	total := strconv.FormatInt(size+max(s.TotalLie, 0), 10)
	if s.NoTotal {
		total = "*"
	}
	contentRange := "bytes " + strconv.FormatInt(start, 10) + "-" + strconv.FormatInt(last-1, 10) + "/" + total
	hold := s.HoldGet == s.gets
	closeDelimited := s.CloseDelimited && status == http.StatusOK
	chunked, enc, etag, noETag, stalled := s.Chunked, obj.encoding, obj.etag, s.NoETag, s.Stalled
	return status, func(w http.ResponseWriter) {
		if closeDelimited {
			holdUnframed(w, etag, r)
			return
		}
		h := w.Header()
		if !noETag {
			h.Set("ETag", `"`+etag+`"`)
		}
		if enc != "" {
			h.Set("Content-Encoding", enc)
		}
		if !chunked {
			h.Set("Content-Length", strconv.FormatInt(declared, 10))
		}
		if status == http.StatusPartialContent {
			h.Set("Content-Range", contentRange)
		}
		w.WriteHeader(status)
		if hold {
			w.(http.Flusher).Flush()
			waitGone(r)
			panic(http.ErrAbortHandler)
		}
		w.Write(body)
		switch {
		case stall:
			w.(http.Flusher).Flush()
			close(stalled)
			waitGone(r)
			panic(http.ErrAbortHandler)
		case cut:
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}
}

// waitGone returns when the client has gone, or after 30 s.
func waitGone(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(30 * time.Second):
	}
}

// holdUnframed answers 200 with no Content-Length and no chunked framing
// (a body the connection's close would end), then sends nothing until
// the client goes away.
func holdUnframed(w http.ResponseWriter, etag string, r *http.Request) {
	conn, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	rw.WriteString("HTTP/1.1 200 OK\r\nETag: \"" + etag + "\"\r\nConnection: close\r\n\r\n")
	rw.Flush()
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	io.Copy(io.Discard, conn)
}

func (s *s3Server) put(r *http.Request) (int, func(http.ResponseWriter)) {
	path := r.URL.EscapedPath()
	if _, exists := s.objects[path]; exists && r.Header.Get("If-None-Match") == "*" {
		return http.StatusPreconditionFailed, nil
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return http.StatusBadRequest, nil
	}
	obj := &s3Object{data: data, etag: md5hex(data)}
	s.objects[path] = obj
	return http.StatusOK, func(w http.ResponseWriter) {
		w.Header().Set("ETag", `"`+obj.etag+`"`)
		w.WriteHeader(http.StatusOK)
	}
}

// Object answers what the server holds at path.
func (s *s3Server) Object(path string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[path]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), o.data...), true
}

// SetSource replaces the source's bytes, ETag and Content-Encoding.
func (s *s3Server) SetSource(data []byte, etag, encoding string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[srcPath] = &s3Object{data: data, etag: etag, encoding: encoding}
}

// sameQuery compares two raw queries as multisets of decoded pairs.
func sameQuery(a, b string) bool {
	qa, err1 := url.ParseQuery(a)
	qb, err2 := url.ParseQuery(b)
	if err1 != nil || err2 != nil || len(qa) != len(qb) {
		return false
	}
	for k, va := range qa {
		vb := qb[k]
		if len(va) != len(vb) {
			return false
		}
		va, vb = append([]string(nil), va...), append([]string(nil), vb...)
		sort.Strings(va)
		sort.Strings(vb)
		for i := range va {
			if va[i] != vb[i] {
				return false
			}
		}
	}
	return true
}

// marshal is p as the payload's JSON.
func marshal(t *testing.T, p media.Payload) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Hold stores data at path, as an object already there.
func (s *s3Server) Hold(path string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[path] = &s3Object{data: append([]byte(nil), data...), etag: md5hex(data)}
}

// ETagOf is the ETag of the object at path ("" if none).
func (s *s3Server) ETagOf(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, ok := s.objects[path]; ok {
		return o.etag
	}
	return ""
}

// md5hex is data's MD5 in lower-case hex: S3's ETag for a single-part
// PUT.
func md5hex(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

// putForced is a PUT answered as OnPut's special values say (see their
// constants), under s.mu.
func (s *s3Server) putForced(r *http.Request, forced int) (int, func(http.ResponseWriter)) {
	if forced == holdPut {
		held := s.Held
		return http.StatusOK, func(http.ResponseWriter) {
			// Read the body first: Go's server notices a client gone
			// only once the body is read.
			_, _ = io.Copy(io.Discard, r.Body)
			close(held)
			waitGone(r)
			panic(http.ErrAbortHandler)
		}
	}
	status, _ := s.put(r)
	if status != http.StatusOK {
		return status, nil
	}
	obj := s.objects[r.URL.EscapedPath()]
	switch forced {
	case swapAfterCommit:
		other := make([]byte, len(obj.data))
		for i, c := range obj.data {
			other[i] = c ^ 0xff
		}
		s.objects[r.URL.EscapedPath()] = &s3Object{data: other, etag: md5hex(other)}
	case stallBody:
		etag := obj.etag
		return http.StatusOK, func(w http.ResponseWriter) {
			w.Header().Set("ETag", `"`+etag+`"`)
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			waitGone(r)
			panic(http.ErrAbortHandler)
		}
	case wrongETag:
		return http.StatusOK, func(w http.ResponseWriter) {
			w.Header().Set("ETag", `"`+strings.Repeat("0", 32)+`"`)
			w.WriteHeader(http.StatusOK)
		}
	}
	return dropConnection, nil
}
