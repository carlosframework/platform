// Package s3fake is an in-process S3 server for tests: the REST subset
// release.S3Store sends, path-style, over the objects a release.DirStore
// holds. It counts every request it answers and can delay each one, so a
// test that runs the production S3Store against it pays and counts what
// production pays: every listing page, the change index's read and write
// after a mutation, conditional requests. TestS3StoreFakeContract in
// internal/release holds it to the contract the MinIO job holds a real
// server to.
//
// It is a test helper: no production code imports it.
package s3fake

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// maxKeys is S3's page bound, and its default.
const maxKeys = 1000

// Server is an http.Handler speaking S3 over a DirStore. Any bucket name
// in the path is the same store, and authentication headers are accepted
// unchecked. ETags are the DirStore's content hashes, quoted as S3 sends
// them; a conditional header matches with or without the quotes.
//
// The store must not have its change index enabled: S3 itself never bumps
// it, the client does (release.S3Store), and a store that also bumped
// would count each mutation twice.
type Server struct {
	store *release.DirStore
	// root, set by ListFrom before the fake serves, is the directory store
	// keeps its objects in; listings then walk only the prefix's own
	// directory under it (listMod).
	root string

	// mu serialises the fake's own writes, so a check-then-write (an
	// unconditional PUT, an If-Match on a missing key) is atomic against
	// other requests. Writes made straight to the DirStore are outside it.
	mu sync.Mutex

	delay    atomic.Int64 // nanoseconds
	requests atomic.Int64

	hookMu sync.RWMutex
	hook   func(r *http.Request) (status int, hold <-chan struct{})

	// holding, when set (package tests only, under hookMu), is called as
	// a request starts waiting on its hold, after its operation ran.
	holding func(r *http.Request)
}

// New serves store. See Server for what store must be.
func New(store *release.DirStore) *Server { return &Server{store: store} }

// ListFrom lets the fake list straight from dir, the directory store was
// made over (release.NewDirStore(dir)), instead of through the store's
// listings, which walk the whole bucket for every prefix: a fixture with
// a thousand objects under one prefix would otherwise pay a whole-bucket
// walk on every GET and listing. What is listed is the same (see
// listMod). Call it before the fake serves.
func (s *Server) ListFrom(dir string) { s.root = dir }

// SetDelay makes every request wait d before it is answered; 0 is none.
func (s *Server) SetDelay(d time.Duration) { s.delay.Store(int64(d)) }

// Requests is every HTTP request the server has answered, failed and held
// ones included.
func (s *Server) Requests() int64 { return s.requests.Load() }

// OnRequest installs f, called for each request after its delay and
// before its operation. A non-zero status fails the request with that
// status and an S3 error body, and the operation does not run. A non-nil
// hold lets the operation run (the object read, or the write made) and
// keeps the response until hold is closed or the client goes away. nil f
// removes the hook.
//
// Note that the AWS SDK retries 5xx and throttling answers: a store with
// default retries sends a request the hook fails more than once.
func (s *Server) OnRequest(f func(r *http.Request) (status int, hold <-chan struct{})) {
	s.hookMu.Lock()
	s.hook = f
	s.hookMu.Unlock()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	if d := time.Duration(s.delay.Load()); d > 0 {
		t := time.NewTimer(d)
		select {
		case <-t.C:
		case <-r.Context().Done():
			t.Stop()
			return
		}
	}
	s.hookMu.RLock()
	hook, holding := s.hook, s.holding
	s.hookMu.RUnlock()
	var hold <-chan struct{}
	if hook != nil {
		var status int
		status, hold = hook(r)
		if status != 0 {
			writeError(w, r, status, codeFor(status), "failed by the test hook")
			return
		}
	}
	if hold == nil {
		s.serve(w, r)
		return
	}
	buf := &bufferedResponse{header: http.Header{}}
	s.serve(buf, r)
	if holding != nil {
		holding(r)
	}
	select {
	case <-hold:
	case <-r.Context().Done():
		return
	}
	buf.copyTo(w)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucket == "" {
		writeError(w, r, http.StatusNotImplemented, "NotImplemented", "the fake serves no service-level calls")
		return
	}
	q := r.URL.Query()
	// A sub-resource (?tagging, ?uploads, ?acl ...) is an API this fake
	// does not speak: say so rather than answer it as a plain object call.
	for name := range q {
		switch name {
		case "list-type", "prefix", "delimiter", "max-keys", "start-after", "continuation-token", "fetch-owner", "x-id":
		default:
			writeError(w, r, http.StatusNotImplemented, "NotImplemented", "the fake does not support ?"+name)
			return
		}
	}
	if key == "" {
		if r.Method == http.MethodGet && q.Get("list-type") == "2" {
			s.list(w, r, bucket)
			return
		}
		writeError(w, r, http.StatusNotImplemented, "NotImplemented", "the fake answers only ListObjectsV2 on a bucket")
		return
	}
	if r.Header.Get("Range") != "" || r.Header.Get("x-amz-copy-source") != "" {
		writeError(w, r, http.StatusNotImplemented, "NotImplemented", "the fake does not support ranges or copies")
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.get(w, r, key)
	case http.MethodPut:
		s.put(w, r, key)
	case http.MethodDelete:
		s.delete(w, r, key)
	default:
		writeError(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", r.Method+" is not supported")
	}
}

func quote(etag string) string { return `"` + etag + `"` }

// unquote takes an ETag as a client sent it, quoted (as AWS returns it) or
// bare (the unquoted-If-Match quirk), to the DirStore's form.
func unquote(etag string) string {
	etag = strings.TrimSpace(etag)
	if len(etag) >= 2 && etag[0] == '"' && etag[len(etag)-1] == '"' {
		return etag[1 : len(etag)-1]
	}
	return etag
}

// matches reports whether an If-Match or If-None-Match value names etag:
// "*" or a comma-separated list of ETags.
func matches(header, etag string) bool {
	for _, v := range strings.Split(header, ",") {
		v = strings.TrimSpace(v)
		if v == "*" || unquote(v) == etag {
			return true
		}
	}
	return false
}

// badKey reports a DirStore refusal of the key itself (an empty segment,
// ".."), which S3 would have stored; the fake cannot, so it says so.
func badKey(w http.ResponseWriter, r *http.Request, err error) bool {
	if err != nil && strings.Contains(err.Error(), "invalid key") {
		writeError(w, r, http.StatusBadRequest, "InvalidArgument", err.Error())
		return true
	}
	return false
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, key string) {
	ctx := r.Context()
	body, etag, err := s.store.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) || err != nil && s.isPrefix(ctx, key) {
		writeError(w, r, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
		return
	}
	if badKey(w, r, err) {
		return
	}
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	h := w.Header()
	h.Set("ETag", quote(etag))
	if mod, ok := s.modTime(ctx, key); ok {
		h.Set("Last-Modified", mod.UTC().Format(http.TimeFormat))
	}
	if im := r.Header.Get("If-Match"); im != "" && !matches(im, etag) {
		writeError(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold")
		return
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && matches(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}

// isPrefix reports whether objects sit under key+"/": the DirStore holds
// such a key as a directory and refuses to read it, where S3 has no object
// there at all.
func (s *Server) isPrefix(ctx context.Context, key string) bool {
	keys, err := s.store.ListPage(ctx, key+"/", "", 1)
	return err == nil && len(keys) > 0
}

// modTime is key's stamp, from the DirStore's listing of it.
func (s *Server) modTime(ctx context.Context, key string) (time.Time, bool) {
	kms, err := s.listMod(ctx, key)
	if err != nil {
		return time.Time{}, false
	}
	for _, km := range kms {
		if km.Key == key {
			return km.Mod, true
		}
	}
	return time.Time{}, false
}

func (s *Server) put(w http.ResponseWriter, r *http.Request, key string) {
	if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") ||
		strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		writeError(w, r, http.StatusNotImplemented, "NotImplemented", "the fake does not decode aws-chunked bodies")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "IncompleteBody", err.Error())
		return
	}
	ifMatch, ifNoneMatch := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
	if ifNoneMatch != "" && strings.TrimSpace(ifNoneMatch) != "*" || ifMatch != "" && ifNoneMatch != "" {
		writeError(w, r, http.StatusNotImplemented, "NotImplemented", "a PUT takes If-Match or If-None-Match: * alone")
		return
	}
	ctx := r.Context()
	s.mu.Lock()
	defer s.mu.Unlock()
	var etag string
	switch {
	case ifNoneMatch != "":
		etag, err = s.store.Put(ctx, key, body, "")
	case ifMatch != "":
		cur, ok, gerr := s.current(ctx, key)
		if badKey(w, r, gerr) {
			return
		}
		if gerr != nil {
			writeError(w, r, http.StatusInternalServerError, "InternalError", gerr.Error())
			return
		}
		if !ok {
			// AWS answers a replace-only write on a missing key with 404.
			writeError(w, r, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
			return
		}
		if !matches(ifMatch, cur) {
			err = release.ErrCASConflict
			break
		}
		etag, err = s.store.Put(ctx, key, body, cur)
	default:
		// Unconditional: overwrite whatever is there.
		cur, ok, gerr := s.current(ctx, key)
		if badKey(w, r, gerr) {
			return
		}
		if gerr != nil {
			writeError(w, r, http.StatusInternalServerError, "InternalError", gerr.Error())
			return
		}
		if !ok {
			cur = ""
		}
		etag, err = s.store.Put(ctx, key, body, cur)
	}
	if errors.Is(err, release.ErrCASConflict) {
		writeError(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold")
		return
	}
	if badKey(w, r, err) {
		return
	}
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	w.Header().Set("ETag", quote(etag))
	w.WriteHeader(http.StatusOK)
}

// current is key's ETag, ok=false when it is absent.
func (s *Server) current(ctx context.Context, key string) (string, bool, error) {
	_, etag, err := s.store.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return etag, true, nil
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request, key string) {
	ctx := r.Context()
	s.mu.Lock()
	defer s.mu.Unlock()
	if ifMatch := r.Header.Get("If-Match"); ifMatch != "" {
		cur, ok, err := s.current(ctx, key)
		if badKey(w, r, err) {
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "InternalError", err.Error())
			return
		}
		if !ok {
			writeError(w, r, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
			return
		}
		if !matches(ifMatch, cur) {
			writeError(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold")
			return
		}
		err = s.store.DeleteIfMatch(ctx, key, cur)
		if errors.Is(err, release.ErrCASConflict) {
			writeError(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "InternalError", err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	err := s.store.Delete(ctx, key)
	if badKey(w, r, err) {
		return
	}
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- ListObjectsV2 ----------------------------------------------------------

type listContents struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
	StorageClass string `xml:"StorageClass"`
}

type listPrefix struct {
	Prefix string `xml:"Prefix"`
}

type listResult struct {
	XMLName               xml.Name       `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	Name                  string         `xml:"Name"`
	Prefix                string         `xml:"Prefix"`
	Delimiter             string         `xml:"Delimiter,omitempty"`
	StartAfter            string         `xml:"StartAfter,omitempty"`
	ContinuationToken     string         `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string         `xml:"NextContinuationToken,omitempty"`
	MaxKeys               int            `xml:"MaxKeys"`
	KeyCount              int            `xml:"KeyCount"`
	IsTruncated           bool           `xml:"IsTruncated"`
	Contents              []listContents `xml:"Contents"`
	CommonPrefixes        []listPrefix   `xml:"CommonPrefixes"`
}

// entry is one listing slot: an object, or a common prefix standing for
// every key below it. Both spend one of a page's max-keys.
type entry struct {
	name     string
	isPrefix bool
	contents listContents
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, bucket string) {
	ctx := r.Context()
	q := r.URL.Query()
	prefix, delim, startAfter, token := q.Get("prefix"), q.Get("delimiter"), q.Get("start-after"), q.Get("continuation-token")
	limit := maxKeys
	if v := q.Get("max-keys"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, r, http.StatusBadRequest, "InvalidArgument", "max-keys must be a non-negative integer")
			return
		}
		limit = min(n, maxKeys)
	}
	after := ""
	if token != "" {
		b, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")
			return
		}
		after = string(b)
	}

	// One walk gives the keys and their stamps; the ETag (a content hash)
	// and the size are read only for the objects on the page this request
	// returns, from one Get each, so a page of a big prefix does not hash
	// every object under it. An object deleted between the walk and its
	// read is left off the page.
	mods, err := s.listMod(ctx, prefix)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}

	var entries []entry
	for _, ke := range mods { // key-sorted
		if startAfter != "" && ke.Key <= startAfter {
			continue
		}
		if delim != "" {
			if i := strings.Index(ke.Key[len(prefix):], delim); i >= 0 {
				cp := ke.Key[:len(prefix)+i+len(delim)]
				// S3 applies start-after to common prefixes too: a key
				// past it can still roll up into one that sorts before.
				if startAfter != "" && cp <= startAfter {
					continue
				}
				if n := len(entries); n > 0 && entries[n-1].isPrefix && entries[n-1].name == cp {
					continue
				}
				entries = append(entries, entry{name: cp, isPrefix: true})
				continue
			}
		}
		entries = append(entries, entry{name: ke.Key, contents: listContents{
			Key:          ke.Key,
			LastModified: ke.Mod.UTC().Format("2006-01-02T15:04:05.000Z"),
			StorageClass: "STANDARD",
		}})
	}
	// A common prefix sorts before the keys it stands for and is listed
	// once, so "every entry after the last one returned" resumes right.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	if after != "" {
		i := sort.Search(len(entries), func(i int) bool { return entries[i].name > after })
		entries = entries[i:]
	}

	res := listResult{
		Name: bucket, Prefix: prefix, Delimiter: delim, StartAfter: startAfter,
		ContinuationToken: token, MaxKeys: limit,
	}
	page := entries
	if limit == 0 {
		page = nil // max-keys=0 lists nothing and promises nothing more
	} else if len(page) > limit {
		page = page[:limit]
		res.IsTruncated = true
		res.NextContinuationToken = base64.RawURLEncoding.EncodeToString([]byte(page[len(page)-1].name))
	}
	n := 0
	for _, e := range page {
		if e.isPrefix {
			res.CommonPrefixes = append(res.CommonPrefixes, listPrefix{Prefix: e.name})
			n++
			continue
		}
		body, etag, err := s.store.Get(ctx, e.name)
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted since the walk: not listed
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "InternalError", err.Error())
			return
		}
		e.contents.ETag, e.contents.Size = quote(etag), int64(len(body))
		res.Contents = append(res.Contents, e.contents)
		n++
	}
	res.KeyCount = n
	writeXML(w, http.StatusOK, res)
}

// listMod is store.ListMod(prefix), walking only the deepest directory
// every matching key must live under when the fake knows the store's
// directory (ListFrom). The store's walk starts at its root, follows no
// symlink and skips .carlos-write- staging directories, so it reaches that
// directory only through real directories with ordinary names: the narrow
// walk is used only when the root and every component on the way are
// such directories, and the same rules apply inside it. Anything else
// asks the store.
func (s *Server) listMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	start, ok := s.walkStart(prefix)
	if !ok {
		return s.store.ListMod(ctx, prefix)
	}
	var out []release.KeyMod
	err := filepath.WalkDir(start, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if de.IsDir() && strings.HasPrefix(de.Name(), ".carlos-write-") {
			return filepath.SkipDir
		}
		if de.IsDir() || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		rel, err := filepath.Rel(s.root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := de.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // deleted mid-walk: not listed
			}
			return err
		}
		out = append(out, release.KeyMod{Key: key, Mod: info.ModTime()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, err
}

// walkStart is the directory listMod walks for prefix, and whether the
// narrow walk applies (see listMod).
func (s *Server) walkStart(prefix string) (string, bool) {
	i := strings.LastIndex(prefix, "/")
	if s.root == "" || i <= 0 {
		return "", false
	}
	realDir := func(p string) bool {
		info, err := os.Lstat(p)
		return err == nil && info.IsDir()
	}
	if strings.HasPrefix(filepath.Base(s.root), ".carlos-write-") || !realDir(s.root) {
		return "", false
	}
	dir := s.root
	for _, seg := range strings.Split(prefix[:i], "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".carlos-write-") || strings.ContainsAny(seg, `\:`) {
			return "", false
		}
		dir = filepath.Join(dir, seg)
		if !realDir(dir) {
			return "", false
		}
	}
	return dir, true
}

// ---- responses --------------------------------------------------------------

type errorBody struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	Key       string   `xml:"Key,omitempty"`
	RequestID string   `xml:"RequestId"`
}

var requestIDs atomic.Int64

// writeError answers an S3 error; a HEAD answer carries no body, as S3's
// does not.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	writeXML(w, status, errorBody{Code: code, Message: msg, Key: key,
		RequestID: fmt.Sprintf("S3FAKE%010d", requestIDs.Add(1))})
}

func writeXML(w http.ResponseWriter, status int, v any) {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	if err := xml.NewEncoder(&b).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Content-Length", strconv.Itoa(b.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

func codeFor(status int) string {
	switch status {
	case http.StatusInternalServerError:
		return "InternalError"
	case http.StatusServiceUnavailable:
		return "SlowDown"
	case http.StatusForbidden:
		return "AccessDenied"
	case http.StatusNotFound:
		return "NoSuchKey"
	case http.StatusPreconditionFailed:
		return "PreconditionFailed"
	case http.StatusConflict:
		return "ConditionalRequestConflict"
	}
	return "FakeError"
}

// bufferedResponse holds a response while its request waits on a hold.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	return b.body.Write(p)
}

func (b *bufferedResponse) copyTo(w http.ResponseWriter) {
	for k, v := range b.header {
		w.Header()[k] = v
	}
	if b.status == 0 {
		b.status = http.StatusOK
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body.Bytes())
}
