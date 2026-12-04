// External test package: the Hetzner test builds its client through
// s3compat, which imports s3meter.
package s3meter_test

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/s3compat"
	"github.com/carlosframework/platform/internal/s3meter"
)

func TestClassOf(t *testing.T) {
	for key, want := range map[string]s3meter.Class{
		"control/host-incarnations/a.example.json": s3meter.ClassSlots,
		"control/serial":                      s3meter.ClassControl,
		"apps/bab/shop/config.json":           s3meter.ClassApps,
		"metrics/boxes/x/raw/2026112711.json": s3meter.ClassMetrics,
		"accounts/bab/account.json":           s3meter.ClassAccounts,
		"":                                    s3meter.ClassOther,
	} {
		if got := s3meter.ClassOf(key); got != want {
			t.Errorf("ClassOf(%q) = %q, want %q", key, got, want)
		}
	}
}

// meteredClient is an S3 client for srv with only the meter added, and a
// retryer that does not sleep between attempts.
func meteredClient(srv *httptest.Server, opts ...func(*awss3.Options)) *awss3.Client {
	cfg := aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("k", "s", ""),
	}
	base := func(o *awss3.Options) {
		o.BaseEndpoint = aws.String(srv.URL)
		o.UsePathStyle = true
		o.Retryer = retry.NewStandard(func(so *retry.StandardOptions) {
			so.Backoff = retry.BackoffDelayerFunc(func(int, error) (time.Duration, error) { return 0, nil })
		})
	}
	return awss3.NewFromConfig(cfg, append([]func(*awss3.Options){base, s3meter.Option()}, opts...)...)
}

// TestMeterCountsEveryAttempt: a GET the SDK retries once is two requests
// on the bill, so it is two in the meter.
func TestMeterCountsEveryAttempt(t *testing.T) {
	var mu sync.Mutex
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gets++
		n := gets
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `<Error><Code>InternalError</Code><Message>try again</Message></Error>`)
			return
		}
		fmt.Fprint(w, "7")
	}))
	defer srv.Close()
	s3meter.Take()

	out, err := meteredClient(srv).GetObject(context.Background(), &awss3.GetObjectInput{
		Bucket: aws.String("b"), Key: aws.String("control/serial"),
	})
	if err != nil {
		t.Fatalf("GetObject: %v", err)
	}
	out.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	if gets != 2 {
		t.Fatalf("server saw %d GETs, want 2 (one failure, one retry)", gets)
	}
	s := s3meter.Take()
	if got := s.Ops["GetObject"]; got != 2 {
		t.Errorf(`Ops["GetObject"] = %d, want 2: one per attempt`, got)
	}
	if got := s.ByClass[s3meter.ClassControl]["GetObject"]; got != 2 {
		t.Errorf(`ByClass[control]["GetObject"] = %d, want 2`, got)
	}
}

// TestMeterCountsListPages: each page of a paginated listing is a request.
func TestMeterCountsListPages(t *testing.T) {
	var mu sync.Mutex
	var prefixes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		prefixes = append(prefixes, r.URL.Query().Get("prefix"))
		mu.Unlock()
		page, _ := strconv.Atoi(r.URL.Query().Get("continuation-token"))
		next := ""
		truncated := page < 2
		if truncated {
			next = fmt.Sprintf("<NextContinuationToken>%d</NextContinuationToken>", page+1)
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>b</Name><KeyCount>1</KeyCount>`+
			`<Contents><Key>apps/k%d</Key></Contents><IsTruncated>%v</IsTruncated>%s</ListBucketResult>`, page, truncated, next)
	}))
	defer srv.Close()
	s3meter.Take()

	p := awss3.NewListObjectsV2Paginator(meteredClient(srv), &awss3.ListObjectsV2Input{
		Bucket: aws.String("b"), Prefix: aws.String("apps/"),
	})
	pages := 0
	for p.HasMorePages() {
		if _, err := p.NextPage(context.Background()); err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		pages++
	}
	if pages != 3 {
		t.Fatalf("listed %d pages, want 3 (prefixes seen: %q)", pages, prefixes)
	}
	s := s3meter.Take()
	if got := s.Ops["ListObjectsV2"]; got != 3 {
		t.Errorf(`Ops["ListObjectsV2"] = %d, want 3`, got)
	}
	if got := s.ByClass[s3meter.ClassAppsFlat]["ListObjectsV2"]; got != 3 {
		t.Errorf(`ByClass[apps-flat]["ListObjectsV2"] = %d, want 3: class from the request Prefix and Delimiter`, got)
	}
}

// TestMeterKeepsHetznerQuirk: a client built through s3compat alone carries
// the meter beside the endpoint quirks, and the quirk still rewrites
// If-Match. Adding s3meter.Option() on top must not count the request twice.
func TestMeterKeepsHetznerQuirk(t *testing.T) {
	var mu sync.Mutex
	var ifMatch []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ifMatch = append(ifMatch, r.Header.Get("If-Match"))
		mu.Unlock()
		w.Header().Set("ETag", `"def"`)
	}))
	defer srv.Close()
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	t.Setenv("CARLOS_S3_QUIRKS", "unquoted-if-match")
	cfg := aws.Config{Region: "nbg1", Credentials: credentials.NewStaticCredentialsProvider("k", "s", "")}

	for name, opts := range map[string][]func(*awss3.Options){
		"s3compat":         {s3compat.Options()},
		"s3compat+s3meter": {s3compat.Options(), s3meter.Option()},
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			ifMatch = nil
			mu.Unlock()
			s3meter.Take()

			c := awss3.NewFromConfig(cfg, opts...)
			if _, err := c.PutObject(context.Background(), &awss3.PutObjectInput{
				Bucket: aws.String("b"), Key: aws.String("apps/bab/shop/config.json"),
				Body: strings.NewReader("x"), IfMatch: aws.String(`"abc"`),
			}); err != nil {
				t.Fatalf("PutObject: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(ifMatch) != 1 || ifMatch[0] != "abc" {
				t.Errorf("server saw If-Match %q, want one PUT with abc (quotes stripped)", ifMatch)
			}
			s := s3meter.Take()
			if got := s.Ops["PutObject"]; got != 1 {
				t.Errorf(`Ops["PutObject"] = %d, want 1`, got)
			}
			if got := s.ByClass[s3meter.ClassApps]["PutObject"]; got != 1 {
				t.Errorf(`ByClass[apps]["PutObject"] = %d, want 1`, got)
			}
		})
	}
}

// TestTakeResets: Take reads and clears; Peek reads only.
func TestTakeResets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	s3meter.Take()

	if _, err := meteredClient(srv).HeadObject(context.Background(), &awss3.HeadObjectInput{
		Bucket: aws.String("b"), Key: aws.String("metrics/boxes/x/raw/2026112711.json"),
	}); err != nil {
		t.Fatalf("HeadObject: %v", err)
	}
	if got := s3meter.Peek().Ops["HeadObject"]; got != 1 {
		t.Fatalf(`Peek Ops["HeadObject"] = %d, want 1`, got)
	}
	if got := s3meter.Take().ByClass[s3meter.ClassMetrics]["HeadObject"]; got != 1 {
		t.Fatalf(`first Take ByClass[metrics]["HeadObject"] = %d, want 1 (Peek must not reset)`, got)
	}
	s := s3meter.Take()
	if got := s.Ops["HeadObject"]; got != 0 {
		t.Errorf(`second Take Ops["HeadObject"] = %d, want 0`, got)
	}
	if got := s.ByClass[s3meter.ClassMetrics]["HeadObject"]; got != 0 {
		t.Errorf(`second Take ByClass[metrics]["HeadObject"] = %d, want 0`, got)
	}
}

func TestSnapshotLine(t *testing.T) {
	s := s3meter.Snapshot{
		Ops: map[string]uint64{
			"GetObject": 10, "HeadObject": 3, "ListObjectsV2": 2, "ListObjectVersions": 1,
			"PutObject": 4, "DeleteObject": 1, "DeleteObjects": 1, "GetBucketLocation": 5,
		},
		ByClass: map[s3meter.Class]map[string]uint64{
			s3meter.ClassSlots:    {"GetObject": 6, "HeadObject": 1},
			s3meter.ClassApps:     {"GetObject": 2, "PutObject": 4},
			s3meter.ClassAccounts: {"HeadObject": 1},
			s3meter.ClassMetrics:  {"ListObjectsV2": 2},
			s3meter.ClassControl:  {"GetObject": 1},
			s3meter.ClassOther:    {"GetObject": 1, "HeadObject": 1, "GetBucketLocation": 5},
		},
	}
	want := "s3 requests: GET 10 HEAD 3 LIST 3 PUT 4 DELETE 2 other 5 (slots 7, apps 2, accounts 1, metrics 0, control 1, other 2)"
	if got := s.Line(); !strings.HasPrefix(got, want) {
		t.Errorf("Line() =\n  %s\nwant it to start\n  %s", got, want)
	}
}

// TestClassOfListInput: a flat listing of exactly apps/ is apps-flat, the
// same prefix with a delimiter is apps, and keys and list prefixes below an
// app fall in the finer Tier 1 classes alike.
func TestClassOfListInput(t *testing.T) {
	list := func(prefix, delimiter string) any {
		in := &awss3.ListObjectsV2Input{Bucket: aws.String("dep"), Prefix: aws.String(prefix)}
		if delimiter != "" {
			in.Delimiter = aws.String(delimiter)
		}
		return in
	}
	for i, tc := range []struct {
		in   any
		want s3meter.Class
	}{
		{list("apps/", ""), s3meter.ClassAppsFlat},
		{list("apps/", "/"), s3meter.ClassApps},
		{&awss3.ListObjectVersionsInput{Bucket: aws.String("dep"), Prefix: aws.String("apps/")}, s3meter.ClassAppsFlat},
		{&awss3.ListObjectVersionsInput{Bucket: aws.String("dep"), Prefix: aws.String("apps/"), Delimiter: aws.String("/")}, s3meter.ClassApps},
		// An object operation on the key apps/ is not a listing.
		{&awss3.GetObjectInput{Bucket: aws.String("dep"), Key: aws.String("apps/")}, s3meter.ClassApps},
		{&awss3.HeadObjectInput{Bucket: aws.String("dep"), Key: aws.String("apps/")}, s3meter.ClassApps},
		{&awss3.PutObjectInput{Bucket: aws.String("dep"), Key: aws.String("apps/")}, s3meter.ClassApps},
		{&awss3.DeleteObjectInput{Bucket: aws.String("dep"), Key: aws.String("apps/")}, s3meter.ClassApps},
		{list("apps/a/b/instances/", ""), s3meter.ClassAppsRecords},
		{&awss3.GetObjectInput{Bucket: aws.String("dep"), Key: aws.String("apps/a/b/sidecars/x")}, s3meter.ClassAppsRecords},
		{list("apps/a/b/instances-config/", ""), s3meter.ClassAppsConfig},
		{list("apps/a/b/logs/annie/2026112812/", ""), s3meter.ClassAppsLogs},
		{list("apps/a/b/errors/", ""), s3meter.ClassAppsLogs},
		{list("db-reads/queue/eu/2026120101/", ""), s3meter.ClassDBReads},
		{list("apps/a/b/channels/", ""), s3meter.ClassApps},
	} {
		if got := s3meter.ClassOfInput(tc.in); got != tc.want {
			t.Errorf("case %d: class of %T = %q, want %q", i, tc.in, got, tc.want)
		}
	}
}

// TestDataBucketClass: a request to a bucket other than the registered
// deployment bucket is data; with no deployment bucket registered nothing
// is.
func TestDataBucketClass(t *testing.T) {
	s3meter.SetDeploymentBucket("")
	t.Cleanup(func() { s3meter.SetDeploymentBucket("") })
	data := &awss3.GetObjectInput{Bucket: aws.String("carlos-data-ie"), Key: aws.String("instances/h/x")}
	app := &awss3.GetObjectInput{Bucket: aws.String("dep"), Key: aws.String("apps/bab/shop/config.json")}
	if got := s3meter.ClassOfInput(data); got != s3meter.ClassOther {
		t.Errorf("before SetDeploymentBucket: data-bucket GET is %q, want %q", got, s3meter.ClassOther)
	}
	if got := s3meter.ClassOfInput(app); got != s3meter.ClassApps {
		t.Errorf("before SetDeploymentBucket: app GET is %q, want %q", got, s3meter.ClassApps)
	}
	s3meter.SetDeploymentBucket("dep")
	if got := s3meter.ClassOfInput(data); got != s3meter.ClassData {
		t.Errorf("data-bucket GET is %q, want %q", got, s3meter.ClassData)
	}
	if got := s3meter.ClassOfInput(app); got != s3meter.ClassApps {
		t.Errorf("deployment-bucket app GET is %q, want %q", got, s3meter.ClassApps)
	}
}

// TestLabelCounts: a labelled client's attempts count under its label and
// in the unlabelled totals, and the label applied twice counts once.
func TestLabelCounts(t *testing.T) {
	var mu sync.Mutex
	lists := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lists++
		n := lists
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `<Error><Code>InternalError</Code><Message>try again</Message></Error>`)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>b</Name><KeyCount>0</KeyCount><IsTruncated>false</IsTruncated></ListBucketResult>`)
	}))
	defer srv.Close()
	s3meter.Take()

	c := meteredClient(srv, s3meter.Label("litestream"), s3meter.Label("litestream"))
	if _, err := c.ListObjectsV2(context.Background(), &awss3.ListObjectsV2Input{
		Bucket: aws.String("b"), Prefix: aws.String("instances/h/"),
	}); err != nil {
		t.Fatalf("ListObjectsV2: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if lists != 2 {
		t.Fatalf("server saw %d LISTs, want 2 (one failure, one retry)", lists)
	}
	s := s3meter.Take()
	if got := s.ByLabel["litestream"]["ListObjectsV2"]; got != 2 {
		t.Errorf(`ByLabel["litestream"]["ListObjectsV2"] = %d, want 2`, got)
	}
	if got := s.Ops["ListObjectsV2"]; got != 2 {
		t.Errorf(`Ops["ListObjectsV2"] = %d, want 2: labelled requests stay in the totals`, got)
	}
}

// TestLineListsAndPuts: the line keeps today's text, then LISTs and PUTs
// by the full class list, then each label's group.
func TestLineListsAndPuts(t *testing.T) {
	s := s3meter.Snapshot{
		Ops: map[string]uint64{"GetObject": 1, "ListObjectsV2": 5, "PutObject": 2},
		ByClass: map[s3meter.Class]map[string]uint64{
			s3meter.ClassApps:        {"ListObjectsV2": 1},
			s3meter.ClassAppsFlat:    {"ListObjectsV2": 2},
			s3meter.ClassAppsRecords: {"GetObject": 1},
			s3meter.ClassDBReads:     {"ListObjectsV2": 1},
			s3meter.ClassData:        {"ListObjectsV2": 1, "PutObject": 2},
		},
		ByLabel: map[string]map[string]uint64{"litestream": {"ListObjectsV2": 2}},
	}
	line := s.Line()
	// apps-records reads count under apps in today's GET+HEAD group.
	if want := "s3 requests: GET 1 HEAD 0 LIST 5 PUT 2 DELETE 0 other 0 (slots 0, apps 1, accounts 0, metrics 0, control 0, other 0)"; !strings.HasPrefix(line, want) {
		t.Errorf("Line() =\n  %s\nwant it to start\n  %s", line, want)
	}
	for _, want := range []string{
		" lists (slots 0, apps 1, apps-flat 2,",
		" lists (slots 0, apps 1, apps-flat 2, apps-records 0, apps-config 0, apps-logs 0, accounts 0, metrics 0, control 0, dbreads 1, data 1, other 0)",
		" puts (slots 0, apps 0, apps-flat 0, apps-records 0, apps-config 0, apps-logs 0, accounts 0, metrics 0, control 0, dbreads 0, data 2, other 0)",
		" litestream (GET 0 LIST 2 PUT 0 DELETE 0)",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("Line() =\n  %s\nwant it to contain\n  %s", line, want)
		}
	}
}

// TestLogEveryWritesOneLinePerInterval: each tick logs what Take returns
// then, so an hour with no requests is a line of zeros, and a cancelled
// context ends the loop.
func TestLogEveryWritesOneLinePerInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s3meter.Take()
		var mu sync.Mutex
		var lines []string
		logged := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(lines)
		}
		logf := func(format string, a ...any) {
			mu.Lock()
			defer mu.Unlock()
			lines = append(lines, fmt.Sprintf(format, a...))
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			s3meter.LogEvery(ctx, time.Hour, logf)
		}()

		// Two requests through an in-process transport: a socket would not
		// let the bubble's clock settle.
		c := inProcessClient()
		out, err := c.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String("b"), Key: aws.String("control/serial")})
		if err != nil {
			t.Fatalf("GetObject: %v", err)
		}
		out.Body.Close()
		if _, err := c.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String("b"), Key: aws.String("apps/bab/shop/config.json")}); err != nil {
			t.Fatalf("HeadObject: %v", err)
		}
		want := s3meter.Peek().Line()
		if !strings.HasPrefix(want, "s3 requests: GET 1 HEAD 1 LIST 0 PUT 0 DELETE 0 other 0 (slots 0, apps 1, accounts 0, metrics 0, control 1, other 0)") {
			t.Fatalf("Peek().Line() = %q: the two requests were not counted as expected", want)
		}

		// Waiting on a timer moves the bubble's clock once every goroutine
		// in it is blocked.
		<-time.After(time.Hour - time.Nanosecond)
		synctest.Wait()
		if got := logged(); len(got) != 0 {
			t.Fatalf("before the first hour: logged %q, want nothing", got)
		}
		<-time.After(time.Nanosecond)
		synctest.Wait()
		if got := logged(); !slices.Equal(got, []string{want}) {
			t.Fatalf("after one hour: logged %q, want exactly %q", got, want)
		}
		if got := s3meter.Peek().Ops; len(got) != 0 {
			t.Errorf("after the first line: counts %v remain, want them taken", got)
		}

		<-time.After(time.Hour)
		synctest.Wait()
		zeros := "s3 requests: GET 0 HEAD 0 LIST 0 PUT 0 DELETE 0 other 0 (slots 0, apps 0, accounts 0, metrics 0, control 0, other 0)"
		if got := logged(); len(got) != 2 || got[0] != want || !strings.HasPrefix(got[1], zeros) {
			t.Fatalf("after two hours: logged %q, want %q then a line starting %q", got, want, zeros)
		}

		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("LogEvery still running after its context was cancelled")
		}
		if got := logged(); len(got) != 2 {
			t.Errorf("after cancel: logged %q, want no further line", got)
		}
	})
}

// inProcessClient is a metered S3 client whose transport answers every
// request with an empty 200, without a socket.
func inProcessClient() *awss3.Client {
	cfg := aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("k", "s", ""),
		HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{}, Request: r,
				Body: io.NopCloser(strings.NewReader("")),
			}, nil
		}),
	}
	return awss3.NewFromConfig(cfg, s3meter.Option())
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

// TestEveryS3ClientIsMetered: every S3 client the module builds from a
// config carries the meter, through s3compat.Options(), s3meter.Option(),
// or (in the vendored Litestream) the ReplicaClient.ClientOptions the lease
// sets to the meter. A new client without one would make the hourly line
// undercount without anyone noticing.
func TestEveryS3ClientIsMetered(t *testing.T) {
	t.Run("fixture", func(t *testing.T) {
		src := `package x
import (
	other "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)
func f(cfg any) {
	_ = other.NewFromConfig(cfg)
	_ = other.NewFromConfig(cfg, func(o *other.Options) {})
	_ = other.NewFromConfig(cfg, s3compat.Options())
	_ = other.NewFromConfig(cfg, s3meter.Option(), func(o *other.Options) {})
	_ = other.NewFromConfig(cfg, append(opts, c.ClientOptions...)...)
	_ = sts.NewFromConfig(cfg)
}
`
		bad, total := unmeteredS3Clients(t, "x.go", []byte(src), false)
		want := []string{"x.go:7", "x.go:8", "x.go:11"}
		if total != 5 || !slices.Equal(bad, want) {
			t.Errorf("fixture outside Litestream: %d S3 clients, unmetered %q; want 5 and %q", total, bad, want)
		}
		want = []string{"x.go:7", "x.go:8"}
		if bad, _ := unmeteredS3Clients(t, "x.go", []byte(src), true); !slices.Equal(bad, want) {
			t.Errorf("fixture in Litestream: unmetered %q, want %q", bad, want)
		}
	})

	root := filepath.Join("..", "..")
	var bad []string
	total := 0
	for _, dir := range []string{"internal", "cmd", filepath.Join("third_party", "litestream")} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !bytes.Contains(src, []byte("NewFromConfig")) {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			b, n := unmeteredS3Clients(t, filepath.ToSlash(rel), src, strings.HasPrefix(filepath.ToSlash(rel), "third_party/litestream/"))
			bad = append(bad, b...)
			total += n
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// 14 when this test was written; a scan that finds a handful proves
	// nothing about the rest.
	if total < 10 {
		t.Fatalf("found only %d S3 NewFromConfig calls; the scan is not seeing the tree", total)
	}
	for _, b := range bad {
		t.Errorf("%s: S3 client without the request meter (pass s3compat.Options() or s3meter.Option())", b)
	}

	// The lease hands Litestream the meter and the litestream label, so its
	// listings show apart from the moves pass's in the hourly line.
	t.Run("litestream label", func(t *testing.T) {
		name := filepath.Join(root, "internal", "lease", "endpoint.go")
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		sets := 0
		ast.Inspect(f, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 1 {
				return true
			}
			if sel, ok := as.Lhs[0].(*ast.SelectorExpr); !ok || sel.Sel.Name != "ClientOptions" {
				return true
			}
			sets++
			meter, label := false, false
			ast.Inspect(as.Rhs[0], func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch {
				case isSelector(call.Fun, "s3meter", "Option"):
					meter = true
				case isSelector(call.Fun, "s3meter", "Label") && len(call.Args) == 1:
					if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Value == `"litestream"` {
						label = true
					}
				}
				return true
			})
			if !meter || !label {
				t.Errorf("%s: Litestream ClientOptions without s3meter.Option() and s3meter.Label(\"litestream\")", name)
			}
			return true
		})
		if sets == 0 {
			t.Fatalf("%s sets no ClientOptions: the scan is not seeing the Litestream client", name)
		}
	})
}

const s3ServicePath = "github.com/aws/aws-sdk-go-v2/service/s3"

// unmeteredS3Clients parses src and returns "file:line" for each S3
// NewFromConfig call whose options carry no meter, and the number of S3
// NewFromConfig calls it found. The S3 package is recognised by import
// path, so an alias cannot hide a call. allowClientOptions accepts
// Litestream's x.ClientOptions.
func unmeteredS3Clients(t *testing.T, name string, src []byte, allowClientOptions bool) ([]string, int) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	local := ""
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == s3ServicePath {
			local = "s3"
			if imp.Name != nil {
				local = imp.Name.Name
			}
		}
	}
	if local == "" || local == "_" {
		return nil, 0
	}
	var bad []string
	total := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isSelector(call.Fun, local, "NewFromConfig") {
			return true
		}
		total++
		metered := false
		for _, arg := range call.Args[1:] {
			ast.Inspect(arg, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if isSelector(x.Fun, "s3compat", "Options") || isSelector(x.Fun, "s3meter", "Option") {
						metered = true
					}
				case *ast.SelectorExpr:
					if allowClientOptions && x.Sel.Name == "ClientOptions" {
						metered = true
					}
				}
				return !metered
			})
		}
		if !metered {
			bad = append(bad, fmt.Sprintf("%s:%d", name, fset.Position(call.Pos()).Line))
		}
		return true
	})
	return bad, total
}

func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}
