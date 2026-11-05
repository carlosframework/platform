package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testFixture(t *testing.T) (*fixture, *bytes.Buffer) {
	t.Helper()
	t.Setenv("G2_FIXTURE_HOSTS", "")
	db, err := openDB(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	logs := new(bytes.Buffer)
	return &fixture{db: db, box: "test-box", logger: log.New(logs, "", 0)}, logs
}

func request(f *fixture, method, target, rid string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.Host = "fixture.invalid"
	r.Header.Set("X-Request-Id", rid)
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

func TestFixtureWriteReadDuplicate(t *testing.T) {
	f, _ := testFixture(t)
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/", "g2fixture box=test-box hits=0 max=0 rid=request-1\n"},
		{"POST", "/write?n=7", "g2fixture box=test-box hits=1 max=7 rid=request-1\n"},
		{"POST", "/write?n=7", "g2fixture box=test-box hits=1 max=7 rid=request-1\n"},
		{"POST", "/write?n=2", "g2fixture box=test-box hits=2 max=7 rid=request-1\n"},
		{"GET", "/", "g2fixture box=test-box hits=2 max=7 rid=request-1\n"},
	} {
		w := request(f, tc.method, tc.path, "request-1")
		if w.Code != 200 || w.Body.String() != tc.body {
			t.Fatalf("%s %s: status=%d body=%q", tc.method, tc.path, w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("fixture evidence must not be cached")
		}
	}
	var box, at, mode string
	var timeout, synchronous int
	if err := f.db.QueryRow("SELECT box, at FROM w WHERE n=7").Scan(&box, &at); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil || box != f.box {
		t.Fatalf("stored box=%q at=%q: %v", box, at, err)
	}
	if err := f.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode=%q: %v", mode, err)
	}
	if err := f.db.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != 5000 {
		t.Fatalf("busy timeout=%d: %v", timeout, err)
	}
	if err := f.db.QueryRow("PRAGMA synchronous").Scan(&synchronous); err != nil || synchronous != 2 {
		t.Fatalf("synchronous=%d: %v", synchronous, err)
	}
}

func TestFixtureHostPin(t *testing.T) {
	f, logs := testFixture(t)
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(204)
	}))
	t.Cleanup(server.Close)
	f.roots = x509.NewCertPool()
	f.roots.AddCert(server.Certificate())
	t.Setenv("G2_HAIRPIN_ADDR", server.Listener.Addr().String())
	t.Setenv("G2_FIXTURE_HOSTS", "fixture.invalid, example.com")
	for _, tc := range []struct{ method, path string }{
		{"GET", "/"}, {"POST", "/write?n=1"}, {"GET", "/ranges"}, {"GET", "/fetch"}, {"GET", "/missing"},
	} {
		for _, host := range []string{"other.invalid", "fixture.invalid:443", "carlos"} {
			logs.Reset()
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Host = host
			w := httptest.NewRecorder()
			f.ServeHTTP(w, r)
			wantLog := fmt.Sprintf("g2fixture status=421 host=%s path=%s rid=-\n", host, r.URL.Path)
			if w.Code != 421 || w.Body.String() != "misdirected request.\n" || logs.String() != wantLog {
				t.Errorf("%s %s host=%s: status=%d body=%q log=%q", tc.method, tc.path, host, w.Code, w.Body.String(), logs.String())
			}
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("refused fetch reached target %d times", hits.Load())
	}
	if w := request(f, "GET", "/", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "hits=0 max=0") {
		t.Fatalf("allowed read or refused write failed: status=%d body=%q", w.Code, w.Body.String())
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, httptest.NewRequest("GET", "https://example.com/fetch", nil))
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "fetch status=204 ms=") || hits.Load() != 1 {
		t.Fatalf("allowed fetch: status=%d body=%q hits=%d", w.Code, w.Body.String(), hits.Load())
	}
	// An explicitly configured list with no names must refuse all hosts.
	t.Setenv("G2_FIXTURE_HOSTS", " , ")
	if w := request(f, "GET", "/", ""); w.Code != 421 {
		t.Fatalf("empty configured list accepted host: %d", w.Code)
	}
	t.Setenv("G2_FIXTURE_HOSTS", "")
	if w := request(f, "GET", "/", ""); w.Code != 200 {
		t.Fatalf("unset pin refused request: %d", w.Code)
	}
}

func TestFixtureRequestID(t *testing.T) {
	f, logs := testFixture(t)
	for _, tc := range []struct{ raw, want string }{
		{"Az09._:-", "Az09._:-"},
		{"x status=200\r\ng2fixture\t hits=999", "xstatus200g2fixturehits999"},
		{" \t\r\n=é💥", "-"},
		{"", "-"},
		{strings.Repeat("a ", 70), strings.Repeat("a", 64)},
	} {
		logs.Reset()
		w := request(f, "GET", "/", tc.raw)
		wantBody := "g2fixture box=test-box hits=0 max=0 rid=" + tc.want + "\n"
		wantLog := "g2fixture status=200 host=fixture.invalid path=/ rid=" + tc.want + "\n"
		if w.Code != 200 || w.Body.String() != wantBody || logs.String() != wantLog {
			t.Errorf("rid=%q: status=%d body=%q log=%q", tc.raw, w.Code, w.Body.String(), logs.String())
		}
	}
}

func TestFixturePathLog(t *testing.T) {
	f, logs := testFixture(t)
	for _, tc := range []struct{ target, path string }{
		{"/x%20g2fixture%20status=200%20host=example.com%20path=/%0Ag2fixture%20status=200%20host=example.com%20path=/", "/x_g2fixture_status_200_host_example.com_path_/_g2fixture_status_200_host_example.com_path_/"},
		{"/Az09._~/%25-", "/Az09._~/%-"},
		{"/x%00%09%0D%1B%7F%C3%A9", "/x______"},
		{"/" + strings.Repeat("a", 128), "/" + strings.Repeat("a", 127)},
	} {
		t.Run(tc.target, func(t *testing.T) {
			logs.Reset()
			w := request(f, "GET", tc.target, "")
			want := "g2fixture status=404 host=fixture.invalid path=" + tc.path + " rid=-\n"
			if w.Code != 404 || logs.String() != want {
				t.Fatalf("status=%d log=%q want=%q", w.Code, logs.String(), want)
			}
		})
	}
}

func TestFixtureInvalidNumber(t *testing.T) {
	f, _ := testFixture(t)
	for _, n := range []string{"", "0", "-1", "1.2", "x", "%2B1", "1%20", "9223372036854775808", "1&n=2"} {
		t.Run(n, func(t *testing.T) {
			w := request(f, "POST", "/write?n="+n, "")
			if w.Code != 400 || strings.Contains(w.Body.String(), "hits=") {
				t.Fatalf("invalid number acknowledged: status=%d body=%q", w.Code, w.Body.String())
			}
		})
	}
	if got := request(f, "GET", "/", "").Body.String(); got != "g2fixture box=test-box hits=0 max=0 rid=-\n" {
		t.Fatal(got)
	}
}

func TestFixtureRanges(t *testing.T) {
	f, _ := testFixture(t)
	if got := request(f, "GET", "/ranges", "").Body.String(); got != "\n" {
		t.Fatalf("empty ranges=%q", got)
	}
	for _, n := range []int64{300, 125, 126, 1, 2, 3, 8, 9223372036854775806, 9223372036854775807} {
		if w := request(f, "POST", fmt.Sprintf("/write?n=%d", n), ""); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	w := request(f, "GET", "/ranges", "")
	if w.Code != 200 || w.Body.String() != "1-3,8,125-126,300,9223372036854775806-9223372036854775807\n" {
		t.Fatalf("status=%d ranges=%q", w.Code, w.Body.String())
	}
}

func TestFixtureWriteFailureNoAcknowledgement(t *testing.T) {
	for _, failure := range []string{"closed database", "insert", "commit"} {
		t.Run(failure, func(t *testing.T) {
			f, logs := testFixture(t)
			switch failure {
			case "closed database":
				f.db.Close()
			case "insert":
				if _, err := f.db.Exec("DROP TABLE w"); err != nil {
					t.Fatal(err)
				}
			case "commit":
				// The insert succeeds; only COMMIT checks the deferred foreign key.
				for _, q := range []string{
					"PRAGMA foreign_keys=ON",
					"CREATE TABLE parent (n INTEGER PRIMARY KEY)",
					"CREATE TABLE child (n INTEGER REFERENCES parent(n) DEFERRABLE INITIALLY DEFERRED)",
					"CREATE TRIGGER reject_commit AFTER INSERT ON w BEGIN INSERT INTO child VALUES (NEW.n); END",
				} {
					if _, err := f.db.Exec(q); err != nil {
						t.Fatal(err)
					}
				}
			}
			w := request(f, "POST", "/write?n=1", "failed-write")
			if w.Code != 500 || strings.Contains(w.Body.String(), "hits=") {
				t.Fatalf("failed write acknowledged: status=%d body=%q", w.Code, w.Body.String())
			}
			if got := logs.String(); got != "g2fixture status=500 host=fixture.invalid path=/write rid=failed-write\n" {
				t.Fatal(got)
			}
		})
	}
}

func TestFixtureReadFailure(t *testing.T) {
	f, _ := testFixture(t)
	f.db.Close()
	for _, path := range []string{"/", "/ranges"} {
		if w := request(f, "GET", path, ""); w.Code != 500 || strings.Contains(w.Body.String(), "hits=") {
			t.Fatalf("%s: status=%d body=%q", path, w.Code, w.Body.String())
		}
	}
}

func TestFixtureFetch(t *testing.T) {
	f, _ := testFixture(t)
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.TLS.ServerName != "example.com" || r.Host != "example.com" || r.URL.Path != "/" || r.Method != "GET" {
			t.Errorf("hairpin request: SNI=%q host=%q path=%q method=%q", r.TLS.ServerName, r.Host, r.URL.Path, r.Method)
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(server.Close)
	f.roots = x509.NewCertPool()
	f.roots.AddCert(server.Certificate())
	t.Setenv("G2_HAIRPIN_ADDR", server.Listener.Addr().String())
	// A proxy must never become a second dial destination.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	r := httptest.NewRequest("GET", "https://example.com/fetch", nil)
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "fetch status=204 ms=") || hits.Load() != 1 {
		t.Fatalf("status=%d body=%q hits=%d", w.Code, w.Body.String(), hits.Load())
	}
	client := fetchClient(server.Listener.Addr().String(), r.Host, f.roots)
	if client.Timeout != 5*time.Second {
		t.Fatalf("timeout=%s", client.Timeout)
	}
}

func TestFixtureFetchRedirectRefused(t *testing.T) {
	f, _ := testFixture(t)
	var hits, escaped atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { escaped.Add(1) }))
	t.Cleanup(other.Close)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	t.Cleanup(server.Close)
	f.roots = x509.NewCertPool()
	f.roots.AddCert(server.Certificate())
	t.Setenv("G2_HAIRPIN_ADDR", server.Listener.Addr().String())
	w := httptest.NewRecorder()
	f.ServeHTTP(w, httptest.NewRequest("GET", "https://example.com/fetch", nil))
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "fetch status=302 ms=") || hits.Load() != 1 || escaped.Load() != 0 {
		t.Fatalf("redirect followed: status=%d body=%q hits=%d escaped=%d", w.Code, w.Body.String(), hits.Load(), escaped.Load())
	}
}

func TestFixtureFetchFixedDestination(t *testing.T) {
	f, _ := testFixture(t)
	var allowed, escaped atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed.Add(1)
		w.WriteHeader(204)
	}))
	t.Cleanup(target.Close)
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { escaped.Add(1) }))
	t.Cleanup(other.Close)
	f.roots = x509.NewCertPool()
	f.roots.AddCert(target.Certificate())
	t.Setenv("G2_HAIRPIN_ADDR", target.Listener.Addr().String())
	w := httptest.NewRecorder()
	f.ServeHTTP(w, httptest.NewRequest("GET", other.URL+"/fetch", nil))
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "fetch status=204 ms=") || allowed.Load() != 1 || escaped.Load() != 0 {
		t.Fatalf("wrong dial destination: status=%d body=%q allowed=%d escaped=%d", w.Code, w.Body.String(), allowed.Load(), escaped.Load())
	}
}

func TestFixtureFetchTimeout(t *testing.T) {
	f, _ := testFixture(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(8 * time.Second):
		}
	}))
	t.Cleanup(server.Close)
	f.roots = x509.NewCertPool()
	f.roots.AddCert(server.Certificate())
	t.Setenv("G2_HAIRPIN_ADDR", server.Listener.Addr().String())
	w := httptest.NewRecorder()
	start := time.Now()
	f.ServeHTTP(w, httptest.NewRequest("GET", "https://example.com/fetch", nil))
	if elapsed := time.Since(start); w.Code != 502 || w.Body.String() != "fetch error=timeout\n" || elapsed > 7*time.Second {
		t.Fatalf("status=%d body=%q elapsed=%s", w.Code, w.Body.String(), elapsed)
	}
}

func TestFixtureFetchErrors(t *testing.T) {
	f, _ := testFixture(t)
	t.Setenv("G2_HAIRPIN_ADDR", "")
	w := request(f, "GET", "/fetch", "")
	if w.Code != 503 || w.Body.String() != "hairpin address not configured.\n" {
		t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
	}
	t.Setenv("G2_HAIRPIN_ADDR", "invalid-address")
	w = request(f, "GET", "/fetch", "")
	if w.Code != 502 || w.Body.String() != "fetch error=connect\n" {
		t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("untrusted TLS reached handler") }))
	t.Cleanup(server.Close)
	t.Setenv("G2_HAIRPIN_ADDR", server.Listener.Addr().String())
	w = request(f, "GET", "/fetch", "")
	if w.Code != 502 || w.Body.String() != "fetch error=tls\n" {
		t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
	}
	if got := fetchError(context.DeadlineExceeded); got != "timeout" {
		t.Fatalf("deadline classified as %q", got)
	}
	if got := fetchError(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}); got != "tls" {
		t.Fatalf("TLS classified as %q", got)
	}
	for _, err := range []error{tls.AlertError(112), tls.RecordHeaderError{}} {
		for _, wrapped := range []error{err, fmt.Errorf("fetch: %w", err)} {
			if got := fetchError(wrapped); got != "tls" {
				t.Errorf("%T classified as %q", wrapped, got)
			}
		}
	}
}

func TestFixtureMethodsAndLogContract(t *testing.T) {
	if ResponseFormat != "g2fixture box=%s hits=%d max=%d rid=%s\n" || FetchFormat != "fetch status=%d ms=%d\n" || FetchErrorFormat != "fetch error=%s\n" || HairpinNotConfigured != "hairpin address not configured.\n" || LogFormat != "g2fixture status=%d host=%s path=%s rid=%s" {
		t.Fatal("frozen contract changed")
	}
	if RangesFormat != "%s\n" || InvalidNumberBody != "n must be a positive integer.\n" || DatabaseErrorBody != "database error.\n" || NotFoundBody != "not found.\n" || MethodNotAllowedBody != "method not allowed.\n" {
		t.Fatal("body contract changed")
	}
	f, logs := testFixture(t)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/", 200}, {"POST", "/write?n=1", 200}, {"GET", "/ranges", 200},
		{"GET", "/write?n=2", 405}, {"POST", "/", 405}, {"POST", "/fetch", 405}, {"POST", "/ranges", 405}, {"GET", "/missing", 404},
	} {
		logs.Reset()
		w := request(f, tc.method, tc.path, "")
		path, _, _ := strings.Cut(tc.path, "?")
		want := fmt.Sprintf(LogFormat+"\n", tc.status, "fixture.invalid", path, "-")
		if w.Code != tc.status || logs.String() != want {
			t.Fatalf("%s %s: status=%d log=%q want=%q", tc.method, tc.path, w.Code, logs.String(), want)
		}
	}
}

type logOrderWriter struct {
	*httptest.ResponseRecorder
	logs *bytes.Buffer
	t    *testing.T
}

func (w logOrderWriter) Write(body []byte) (int, error) {
	if w.logs.Len() != 0 {
		w.t.Error("response logged before its body was written")
	}
	return w.ResponseRecorder.Write(body)
}

func TestFixtureLogAfterResponse(t *testing.T) {
	f, logs := testFixture(t)
	w := logOrderWriter{httptest.NewRecorder(), logs, t}
	f.ServeHTTP(w, httptest.NewRequest("GET", "https://fixture.invalid/", nil))
	if logs.String() != "g2fixture status=200 host=fixture.invalid path=/ rid=-\n" || w.Body.Len() == 0 {
		t.Fatalf("body=%q log=%q", w.Body.String(), logs.String())
	}
}
