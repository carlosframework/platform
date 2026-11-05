package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// These formats are shared with the G2 evidence collectors. Bodies end in LF;
// the logger supplies the log line's LF without a timestamp or prefix.
// ResponseFormat and LogFormat use a rid containing only [A-Za-z0-9._:-],
// truncated to 64 characters after filtering, with "-" for an empty result.
// LogFormat keeps the prefix "g2fixture status=<code> host=<host> path=".
// Its path keeps [A-Za-z0-9._~/%-], replaces other characters with "_", and
// truncates to 128 characters so decoded request paths cannot forge log lines.
const (
	ResponseFormat       = "g2fixture box=%s hits=%d max=%d rid=%s\n"
	RangesFormat         = "%s\n"
	FetchFormat          = "fetch status=%d ms=%d\n"
	FetchErrorFormat     = "fetch error=%s\n"
	HairpinNotConfigured = "hairpin address not configured.\n"
	LogFormat            = "g2fixture status=%d host=%s path=%s rid=%s"
	InvalidNumberBody    = "n must be a positive integer.\n"
	DatabaseErrorBody    = "database error.\n"
	NotFoundBody         = "not found.\n"
	MethodNotAllowedBody = "method not allowed.\n"
	MisdirectedBody      = "misdirected request.\n"
)

type fixture struct {
	db     *sql.DB
	box    string
	logger *log.Logger
	roots  *x509.CertPool
}

func openDB(path string) (*sql.DB, error) {
	u := &url.URL{Scheme: "file", Path: path}
	q := u.Query()
	// DSN pragmas apply again if database/sql replaces a connection.
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS w(n INTEGER PRIMARY KEY, box TEXT, at TEXT)"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rid := requestID(r.Header.Get("X-Request-Id"))
	status, body := f.response(r, rid)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
	f.logger.Printf(LogFormat, status, r.Host, logPath(r.URL.Path), rid)
}

func logPath(raw string) string {
	var path strings.Builder
	for _, c := range raw {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("._~/%-", c) {
			path.WriteByte(byte(c))
		} else {
			path.WriteByte('_')
		}
		if path.Len() == 128 {
			break
		}
	}
	return path.String()
}

func requestID(raw string) string {
	var id strings.Builder
	for _, c := range raw {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("._:-", c) {
			id.WriteByte(byte(c))
			if id.Len() == 64 {
				break
			}
		}
	}
	if id.Len() == 0 {
		return "-"
	}
	return id.String()
}

func allowedHost(host string) bool {
	hosts := os.Getenv("G2_FIXTURE_HOSTS")
	if hosts == "" {
		return true
	}
	for _, allowed := range strings.Split(hosts, ",") {
		if host != "" && host == strings.TrimSpace(allowed) {
			return true
		}
	}
	return false
}

func (f *fixture) response(r *http.Request, rid string) (int, string) {
	if !allowedHost(r.Host) {
		return http.StatusMisdirectedRequest, MisdirectedBody
	}
	method := "GET"
	switch r.URL.Path {
	case "/write":
		method = "POST"
	case "/", "/ranges", "/fetch":
	default:
		return 404, NotFoundBody
	}
	if r.Method != method {
		return 405, MethodNotAllowedBody
	}
	switch r.URL.Path {
	case "/write":
		values, err := url.ParseQuery(r.URL.RawQuery)
		numbers := values["n"]
		if err != nil || len(numbers) != 1 || numbers[0] == "" || strings.IndexFunc(numbers[0], func(c rune) bool { return c < '0' || c > '9' }) >= 0 {
			return 400, InvalidNumberBody
		}
		n, err := strconv.ParseInt(numbers[0], 10, 64)
		if err != nil || n <= 0 {
			return 400, InvalidNumberBody
		}
		if err := f.write(r.Context(), n); err != nil {
			return 500, DatabaseErrorBody
		}
	case "/ranges":
		body, err := f.ranges(r.Context())
		if err != nil {
			return 500, DatabaseErrorBody
		}
		return 200, fmt.Sprintf(RangesFormat, body)
	case "/fetch":
		return f.fetch(r)
	}
	return f.report(r.Context(), rid)
}

func (f *fixture) write(ctx context.Context, n int64) error {
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO w(n, box, at) VALUES (?, ?, ?)", n, f.box, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

func (f *fixture) report(ctx context.Context, rid string) (int, string) {
	var hits, max int64
	if err := f.db.QueryRowContext(ctx, "SELECT count(*), coalesce(max(n), 0) FROM w").Scan(&hits, &max); err != nil {
		return 500, DatabaseErrorBody
	}
	return 200, fmt.Sprintf(ResponseFormat, f.box, hits, max, rid)
}

func (f *fixture) ranges(ctx context.Context) (string, error) {
	rows, err := f.db.QueryContext(ctx, "SELECT n FROM w ORDER BY n")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var parts []string
	var start, end int64
	have := false
	flush := func() {
		if start == end {
			parts = append(parts, strconv.FormatInt(start, 10))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", start, end))
		}
	}
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			return "", err
		}
		if have && n-end == 1 {
			end = n
			continue
		}
		if have {
			flush()
		}
		start, end, have = n, n, true
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if have {
		flush()
	}
	return strings.Join(parts, ","), nil
}

func fetchClient(addr, host string, roots *x509.CertPool) *http.Client {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			// No proxy and no hostname lookup from the request: only addr is dialled.
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},
			TLSClientConfig:   &tls.Config{ServerName: host, RootCAs: roots, MinVersion: tls.VersionTLS12},
			DisableKeepAlives: true,
		},
	}
}

func (f *fixture) fetch(r *http.Request) (int, string) {
	addr := os.Getenv("G2_HAIRPIN_ADDR")
	if addr == "" {
		return 503, HairpinNotConfigured
	}
	u := &url.URL{Scheme: "https", Host: r.Host, Path: "/"}
	req, err := http.NewRequestWithContext(r.Context(), "GET", u.String(), nil)
	if err != nil {
		return 502, fmt.Sprintf(FetchErrorFormat, "request")
	}
	client := fetchClient(addr, r.Host, f.roots)
	defer client.CloseIdleConnections()
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 502, fmt.Sprintf(FetchErrorFormat, fetchError(err))
	}
	resp.Body.Close()
	return 200, fmt.Sprintf(FetchFormat, resp.StatusCode, time.Since(start).Milliseconds())
}

func fetchError(err error) string {
	var netErr net.Error
	var certErr *tls.CertificateVerificationError
	var recordErr tls.RecordHeaderError
	var alertErr tls.AlertError
	switch {
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &certErr), errors.As(err, &recordErr), errors.As(err, &alertErr):
		return "tls"
	default:
		return "connect"
	}
}

func main() {
	logger := log.New(os.Stdout, "", 0)
	socket := flag.String("socket", "", "unix socket")
	path := flag.String("db", "g2fixture.db", "database")
	flag.Parse()
	db, err := openDB(*path)
	if err != nil {
		logger.Fatal(err)
	}
	defer db.Close()
	box, err := os.Hostname()
	if err != nil {
		logger.Fatal(err)
	}
	network, addr := "tcp", "127.0.0.1:8098"
	if *socket != "" {
		network, addr = "unix", *socket
	}
	ln, err := net.Listen(network, addr)
	if err != nil {
		logger.Fatal(err)
	}
	defer ln.Close()
	server := &http.Server{Handler: &fixture{db: db, box: box, logger: logger}, ReadHeaderTimeout: 5 * time.Second}
	logger.Fatal(server.Serve(ln))
}
