package objstore

import (
	"context"
	"encoding/xml"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// Paul's ruling on Astra round 2's P1 (2026-11-22): every store version
// listing goes through ListObjectVersionsPage, which asks for URL-encoded
// keys and decodes them once. These tests hold that against a real SDK
// client talking XML to a fake S3, because a typed stub never meets the XML
// decoder that a control-character key breaks.

// fakeVersion is one version or delete marker in the fake bucket.
type fakeVersion struct {
	key, id string
	size    int
	marker  bool
	at      time.Time
}

// fakeS3 is just enough of S3's REST API for the versioning calls:
// ListObjectVersions (raw keys unless encoding-type=url is asked for, as S3
// does), HeadObject naming a version, CopyObject, DeleteObjects and
// DeleteObject naming a version.
type fakeS3 struct {
	mu       sync.Mutex
	t        *testing.T
	versions []fakeVersion
	next     int
	sawRaw   bool // a listing asked for raw keys
}

func (f *fakeS3) sorted() []fakeVersion {
	vs := append([]fakeVersion(nil), f.versions...)
	sort.SliceStable(vs, func(i, j int) bool {
		if vs[i].key != vs[j].key {
			return vs[i].key < vs[j].key
		}
		return vs[i].at.After(vs[j].at)
	})
	return vs
}

func (f *fakeS3) latest(key string) string {
	for _, v := range f.sorted() {
		if v.key == key {
			return v.id
		}
	}
	return ""
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	path := strings.TrimPrefix(r.URL.Path, "/b")
	key := strings.TrimPrefix(path, "/")
	switch {
	case r.Method == http.MethodGet && q.Has("versions"):
		f.list(w, q)
	case r.Method == http.MethodHead:
		for _, v := range f.versions {
			if v.key == key && v.id == q.Get("versionId") {
				if v.marker {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				w.Header().Set("Content-Length", strconv.Itoa(v.size))
				w.Header().Set("Last-Modified", v.at.UTC().Format(http.TimeFormat))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		src, _ := url.PathUnescape(strings.SplitN(r.Header.Get("X-Amz-Copy-Source"), "?", 2)[0])
		if src != "b/"+key {
			f.t.Errorf("copy source %q for key %q", src, key)
		}
		f.next++
		id := fmt.Sprintf("r%d", f.next)
		f.versions = append(f.versions, fakeVersion{key: key, id: id, size: 1, at: time.Date(2026, 11, 23, 0, 0, f.next, 0, time.UTC)})
		w.Header().Set("x-amz-version-id", id)
		fmt.Fprint(w, `<CopyObjectResult><ETag>"e"</ETag></CopyObjectResult>`)
	case r.Method == http.MethodPost && q.Has("delete"):
		var body struct {
			Objects []struct{ Key, VersionId string } `xml:"Object"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Errorf("DeleteObjects body: %v", err)
		}
		for _, o := range body.Objects {
			if !xmlSafeKey(o.Key) {
				f.t.Errorf("DeleteObjects carried a key XML cannot hold: %q", o.Key)
			}
			f.remove(o.Key, o.VersionId)
		}
		fmt.Fprint(w, `<DeleteResult></DeleteResult>`)
	case r.Method == http.MethodDelete:
		f.remove(key, q.Get("versionId"))
		w.WriteHeader(http.StatusNoContent)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func (f *fakeS3) remove(key, id string) {
	out := f.versions[:0]
	for _, v := range f.versions {
		if v.key != key || v.id != id {
			out = append(out, v)
		}
	}
	f.versions = out
}

// list answers ListObjectVersions. Without encoding-type=url it writes keys
// raw, exactly as S3 would: a control character lands in the XML as is.
func (f *fakeS3) list(w http.ResponseWriter, q url.Values) {
	encoded := q.Get("encoding-type") == "url"
	if !encoded {
		f.sawRaw = true
	}
	enc := func(s string) string {
		if encoded {
			return url.QueryEscape(s)
		}
		return s
	}
	max := 1000
	if n, err := strconv.Atoi(q.Get("max-keys")); err == nil {
		max = n
	}
	prefix, km, vm := q.Get("prefix"), q.Get("key-marker"), q.Get("version-id-marker")
	var page []fakeVersion
	started := km == ""
	truncated := false
	for _, v := range f.sorted() {
		if !strings.HasPrefix(v.key, prefix) {
			continue
		}
		if !started {
			if v.key == km && v.id == vm {
				started = true
			}
			continue
		}
		if len(page) == max {
			truncated = true
			break
		}
		page = append(page, v)
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListVersionsResult>`)
	if encoded {
		b.WriteString(`<EncodingType>url</EncodingType>`)
	}
	fmt.Fprintf(&b, `<Prefix>%s</Prefix><IsTruncated>%v</IsTruncated>`, enc(prefix), truncated)
	if truncated && len(page) > 0 {
		last := page[len(page)-1]
		fmt.Fprintf(&b, `<NextKeyMarker>%s</NextKeyMarker><NextVersionIdMarker>%s</NextVersionIdMarker>`, enc(last.key), last.id)
	}
	for _, v := range page {
		latest := f.latest(v.key) == v.id
		at := v.at.UTC().Format("2006-01-02T15:04:05.000Z")
		if v.marker {
			fmt.Fprintf(&b, `<DeleteMarker><Key>%s</Key><VersionId>%s</VersionId><IsLatest>%v</IsLatest><LastModified>%s</LastModified></DeleteMarker>`, enc(v.key), v.id, latest, at)
		} else {
			fmt.Fprintf(&b, `<Version><Key>%s</Key><VersionId>%s</VersionId><IsLatest>%v</IsLatest><LastModified>%s</LastModified><Size>%d</Size></Version>`, enc(v.key), v.id, latest, at, v.size)
		}
	}
	b.WriteString(`</ListVersionsResult>`)
	w.Header().Set("Content-Type", "application/xml")
	fmt.Fprint(w, b.String())
}

// The bucket: an ordinary key with two versions, a key planted under its
// prefix that holds a control character, and keys with literal % escapes
// and + signs that a double decode or a plus-as-space slip would corrupt.
const plantedKey = "blobs/a\x01planted"

func newFakeS3(t *testing.T) (*fakeS3, *awsProvisioner) {
	t.Helper()
	at := func(s int) time.Time { return time.Date(2026, 11, 22, 10, 0, s, 0, time.UTC) }
	f := &fakeS3{t: t, versions: []fakeVersion{
		{key: "blobs/a", id: "a1", size: 4, at: at(1)},
		{key: "blobs/a", id: "a2", size: 7, at: at(2)},
		{key: plantedKey, id: "p1", size: 1, at: at(3)},
		{key: "blobs/a%2Fb+c d", id: "e1", size: 2, at: at(4)},
		{key: "blobs/z\x7f\x02", id: "z1", size: 3, at: at(5)},
		{key: "blobs/z\x7f\x02", id: "z2", marker: true, at: at(6)},
	}}
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	client := awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider("k", "s", ""),
		BaseEndpoint:               aws.String(ts.URL),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return f, &awsProvisioner{s3v: client}
}

// The fixture is realistic: a raw listing of this bucket fails to parse,
// which is the failure the helper exists to prevent.
func TestFakeS3RawListingBreaks(t *testing.T) {
	_, p := newFakeS3(t)
	_, err := p.s3v.ListObjectVersions(context.Background(), &awss3.ListObjectVersionsInput{Bucket: aws.String("b"), Prefix: aws.String("blobs/a")})
	if err == nil {
		t.Fatal("a raw listing holding a control-character key parsed; the fixture proves nothing")
	}
}

// Listing and restoring an ordinary key work with a control-character key
// planted under its prefix, and the odd keys themselves list exactly.
func TestVersionListingSurvivesHostileKeys(t *testing.T) {
	ctx := context.Background()
	f, p := newFakeS3(t)
	ids := func(vs []ObjectVersion) string {
		var out []string
		for _, v := range vs {
			out = append(out, fmt.Sprintf("%s:%v:%v", v.VersionID, v.Current, v.DeleteMarker))
		}
		return strings.Join(out, " ")
	}
	for key, want := range map[string]string{
		"blobs/a":         "a2:true:false a1:false:false",
		plantedKey:        "p1:true:false",
		"blobs/a%2Fb+c d": "e1:true:false",
		"blobs/z\x7f\x02": "z2:true:true z1:false:false",
	} {
		got, _, err := p.ListVersions(ctx, "b", key, "", 0)
		if err != nil || ids(got) != want {
			t.Errorf("ListVersions(%q) = %s, %v; want %s", key, ids(got), err, want)
		}
	}
	// Paging past the planted key: one version per page.
	page, next, err := p.ListVersions(ctx, "b", "blobs/a", "", 1)
	if err != nil || ids(page) != "a2:true:false" || next != "a2" {
		t.Fatalf("first page = %s next %q, %v", ids(page), next, err)
	}
	page, next, err = p.ListVersions(ctx, "b", "blobs/a", next, 1)
	if err != nil || ids(page) != "a1:false:false" {
		t.Fatalf("second page = %s next %q, %v", ids(page), next, err)
	}
	// Restore of the ordinary key: the lookup's one-entry listing shares the
	// prefix with the planted key.
	v, err := p.StatVersion(ctx, "b", "blobs/a", "a1")
	if err != nil || v.Current || v.Size != 4 {
		t.Fatalf("StatVersion = %+v, %v", v, err)
	}
	if id, err := p.RestoreVersion(ctx, "b", "blobs/a", "a1"); err != nil || id == "" {
		t.Fatalf("RestoreVersion = %q, %v", id, err)
	}
	if v, err := p.StatVersion(ctx, "b", plantedKey, "p1"); err != nil || !v.Current {
		t.Fatalf("StatVersion(planted) = %+v, %v", v, err)
	}
	if f.sawRaw {
		t.Fatal("a listing asked for raw keys")
	}
}

// Teardown empties a bucket holding keys XML cannot carry: those go by URL,
// the rest in a DeleteObjects batch.
func TestEmptyVersionsDeletesHostileKeys(t *testing.T) {
	f, p := newFakeS3(t)
	if err := p.EmptyVersions(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	if len(f.versions) != 0 {
		t.Fatalf("left behind: %+v", f.versions)
	}
	if f.sawRaw {
		t.Fatal("a listing asked for raw keys")
	}
}

func TestXMLSafeKey(t *testing.T) {
	for k, want := range map[string]bool{"a/b c": true, "tab\tnl\n": true, "é": true, "\x01": false, "cr\r": false, "\x7f": true, string([]byte{0xff}): false} {
		if xmlSafeKey(k) != want {
			t.Errorf("xmlSafeKey(%q) = %v", k, !want)
		}
	}
}

// listingBypasses names every way file reaches S3's version listing other
// than through ListObjectVersionsPage: any reference to a ListObjectVersions
// method (a call, a method value such as `list := api.ListObjectVersions`,
// a method expression, in a function body or a package-level initializer),
// and the SDK's version paginator, which lists raw internally. Only the
// helper's own body is exempt. Interface method declarations are fields,
// not references, so the seams that declare the method are not flagged.
func listingBypasses(fset *token.FileSet, f *ast.File, base string) []string {
	var out []string
	var walk func(n ast.Node, inHelper bool)
	walk = func(n ast.Node, inHelper bool) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Body != nil {
					walk(n.Body, base == "versionlist.go" && n.Recv == nil && n.Name.Name == "ListObjectVersionsPage")
				}
				return false
			case *ast.SelectorExpr:
				if n.Sel.Name == "ListObjectVersions" && !inHelper {
					out = append(out, fmt.Sprintf("%s: references ListObjectVersions", fset.Position(n.Pos())))
				}
			case *ast.Ident:
				if n.Name == "NewListObjectVersionsPaginator" {
					out = append(out, fmt.Sprintf("%s: uses the SDK's raw version paginator", fset.Position(n.Pos())))
				}
			}
			return true
		})
	}
	walk(f, false)
	return out
}

// The guard: in the store code (internal/objstore, internal/console), every
// version listing goes through ListObjectVersionsPage. internal/release
// lists the deployment bucket's own versions and is not store code.
func TestEveryStoreVersionListingUsesTheHelper(t *testing.T) {
	for _, dir := range []string{".", "../console"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range listingBypasses(fset, f, filepath.Base(file)) {
				t.Errorf("%s; list store versions through objstore.ListObjectVersionsPage", p)
			}
		}
	}
}

// The guard catches every shape Astra round 3 named, and passes the helper.
func TestListingGuardCatchesEveryShape(t *testing.T) {
	const head = "package x\nimport (\n\t\"context\"\n\tawss3 \"github.com/aws/aws-sdk-go-v2/service/s3\"\n)\nvar _ = context.Background\nvar _ awss3.Options\n"
	for name, src := range map[string]string{
		"call":          "func f(api *awss3.Client) { api.ListObjectVersions(context.Background(), nil) }",
		"method value":  "func f(api *awss3.Client) { list := api.ListObjectVersions; list(context.Background(), nil) }",
		"method expr":   "func f(api *awss3.Client) { _ = (*awss3.Client).ListObjectVersions }",
		"package var":   "var c *awss3.Client\nvar list = c.ListObjectVersions",
		"init closure":  "var x = func() int { var c *awss3.Client; c.ListObjectVersions(context.Background(), nil); return 0 }()",
		"paginator":     "func f(api *awss3.Client) { awss3.NewListObjectVersionsPaginator(api, nil) }",
		"helper method": "type T struct{}\nfunc (T) ListObjectVersionsPage(api *awss3.Client) { api.ListObjectVersions(context.Background(), nil) }",
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "versionlist.go", head+src, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := listingBypasses(fset, f, "versionlist.go"); len(got) == 0 {
			t.Errorf("%s: the guard missed it", name)
		}
	}
	ok := head + "type L interface{ ListObjectVersions() }\nfunc ListObjectVersionsPage(api *awss3.Client) { api.ListObjectVersions(context.Background(), nil) }"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "versionlist.go", ok, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := listingBypasses(fset, f, "versionlist.go"); len(got) != 0 {
		t.Errorf("the helper and an interface declaration were flagged: %v", got)
	}
	if got := listingBypasses(fset, f, "other.go"); len(got) != 1 {
		t.Errorf("a helper-named function in another file must not be exempt: %v", got)
	}
}
