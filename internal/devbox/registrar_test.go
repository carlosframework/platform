package devbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

const testDomain = "devbox.example.com"

var testUsers = map[uint32]string{1001: "ana", 1002: "ben"}

type fixture struct {
	r         *Registrar
	reg       *registry.Registry
	spool     string
	linksPath string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "routes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	linksPath := filepath.Join(dir, "links.json")
	links, err := OpenLinks(linksPath)
	if err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(dir, "spool")
	return &fixture{
		r: &Registrar{
			Reg:        reg,
			Links:      links,
			Domain:     testDomain,
			SpoolRoot:  spool,
			SpoolCap:   5 << 30,
			LookupUser: func(uid uint32) string { return testUsers[uid] },
		},
		reg:       reg,
		spool:     spool,
		linksPath: linksPath,
	}
}

func (f *fixture) do(t *testing.T, uid uint32, method, target string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://devbox"+target, body)
	req = req.WithContext(WithPeerUID(req.Context(), uid))
	rec := httptest.NewRecorder()
	f.r.Handler().ServeHTTP(rec, req)
	return rec
}

func (f *fixture) shareLive(t *testing.T, uid uint32, name string, port int) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"name": name, "port": port})
	return f.do(t, uid, "POST", "/share/live", bytes.NewReader(body))
}

func (f *fixture) shareFolder(t *testing.T, uid uint32, name string, site []byte) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, uid, "POST", "/share/folder?name="+url.QueryEscape(name), bytes.NewReader(site))
}

func (f *fixture) unshare(t *testing.T, uid uint32, name string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"name": name})
	return f.do(t, uid, "POST", "/unshare", bytes.NewReader(body))
}

func (f *fixture) list(t *testing.T, uid uint32) []ListEntry {
	t.Helper()
	rec := f.do(t, uid, "GET", "/list", nil)
	if rec.Code != 200 {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var out []ListEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("list body %q: %v", rec.Body, err)
	}
	return out
}

func (f *fixture) row(t *testing.T, name string) *registry.Route {
	t.Helper()
	rt, err := f.reg.Get(name + "." + testDomain)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func wantOK(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("status %d, body %s; want 200", rec.Code, rec.Body)
	}
}

func wantCode(t *testing.T, rec *httptest.ResponseRecorder, code string) WireError {
	t.Helper()
	var e WireError
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("status %d, body %q is not a wire error: %v", rec.Code, rec.Body, err)
	}
	if e.Code != code {
		t.Fatalf("status %d, code %q (body %s); want %q", rec.Code, e.Code, rec.Body, code)
	}
	if rec.Code < 400 {
		t.Fatalf("refusal %q answered %d", code, rec.Code)
	}
	// R1: codes and data only. A socket-path refusal may name the service
	// sockets directory; other refusals carry only code and owner.
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	for k := range raw {
		if k != "code" && k != "owner" && !(k == "socketsDir" && code == CodeSocketPath) {
			t.Fatalf("wire error carries %q: %s", k, rec.Body)
		}
	}
	return e
}

// packSite builds a site.tar.gz in edge.PackDir's format from files.
func packSite(t *testing.T, files map[string]string) []byte {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := edge.PackDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// rawTar builds a site.tar.gz from raw headers, for archives PackDir would
// never emit.
func rawTar(t *testing.T, hdrs ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range hdrs {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg && h.Size > 0 {
			if _, err := tw.Write(bytes.Repeat([]byte("x"), int(h.Size))); err != nil {
				t.Fatal(err)
			}
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func readCurrent(t *testing.T, spool, name, file string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(spool, name, "current", file))
	if err != nil {
		t.Fatalf("read %s/current/%s: %v", name, file, err)
	}
	return string(data)
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func TestShareLiveWritesServiceRoute(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareLive(t, 1001, "shop", 5173))

	rt := f.row(t, "shop")
	if rt == nil {
		t.Fatal("no registry row")
	}
	got := registry.Route{Host: rt.Host, Kind: rt.Kind, Addr: rt.Addr, App: rt.App, Status: rt.Status}
	want := registry.Route{Host: "shop." + testDomain, Kind: "service", Addr: "127.0.0.1:5173", App: "shop", Status: "ready"}
	if got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
	if rt.Socket != "" || rt.Addrs != "" || rt.Runtime != "" {
		t.Fatalf("row carries extra upstreams: socket %q addrs %q runtime %q", rt.Socket, rt.Addrs, rt.Runtime)
	}
	k, ok := f.r.Links.Get("shop")
	if !ok || k.OwnerUID != 1001 || k.OwnerName != "ana" || k.Name != "shop" || k.Kind != KindLive || k.Port != 5173 {
		t.Fatalf("link = %+v, %v", k, ok)
	}
}

func TestShareLiveRefusesBadPort(t *testing.T) {
	for _, port := range []int{0, 70000, -1, 65536} {
		f := newFixture(t)
		wantCode(t, f.shareLive(t, 1001, "shop", port), CodeBadPort)
		if rt := f.row(t, "shop"); rt != nil {
			t.Fatalf("port %d: row written: %+v", port, rt)
		}
		if _, ok := f.r.Links.Get("shop"); ok {
			t.Fatalf("port %d: link written", port)
		}
	}
	// The wire carries a port, never a host: a host in the body is ignored,
	// the upstream is loopback.
	f := newFixture(t)
	body := `{"name":"shop","port":8080,"host":"10.0.0.5","addr":"10.0.0.5:8080"}`
	wantOK(t, f.do(t, 1001, "POST", "/share/live", strings.NewReader(body)))
	if rt := f.row(t, "shop"); rt.Addr != "127.0.0.1:8080" {
		t.Fatalf("addr = %q", rt.Addr)
	}
}

func TestShareRefusesInvalidName(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"", "..", "../etc", "a/b", "Shop", "-shop", "shop.example", strings.Repeat("a", 64)} {
		wantCode(t, f.shareLive(t, 1001, name, 8080), CodeInvalidName)
		wantCode(t, f.shareFolder(t, 1001, name, packSite(t, map[string]string{"index.html": "x"})), CodeInvalidName)
		wantCode(t, f.unshare(t, 1001, name), CodeInvalidName)
	}
	if got := f.r.Links.All(); len(got) != 0 {
		t.Fatalf("links = %+v", got)
	}
	if _, err := os.Stat(f.spool); err == nil {
		if names := dirNames(t, f.spool); len(names) != 0 {
			t.Fatalf("spool has %v", names)
		}
	}
}

func TestShareRefusesOtherOwnersName(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareLive(t, 1001, "shop", 5173))
	before, _ := f.r.Links.Get("shop")
	rowBefore := f.row(t, "shop")

	e := wantCode(t, f.shareLive(t, 1002, "shop", 9999), CodeOwned)
	if e.Owner != "ana" {
		t.Fatalf("owner = %q, want ana", e.Owner)
	}
	e = wantCode(t, f.shareFolder(t, 1002, "shop", packSite(t, map[string]string{"index.html": "ben"})), CodeOwned)
	if e.Owner != "ana" {
		t.Fatalf("folder owner = %q, want ana", e.Owner)
	}

	after, _ := f.r.Links.Get("shop")
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("link changed: %+v -> %+v", before, after)
	}
	if rowAfter := f.row(t, "shop"); rowAfter.Addr != rowBefore.Addr || rowAfter.Kind != rowBefore.Kind {
		t.Fatalf("row changed: %+v -> %+v", rowBefore, rowAfter)
	}
	if _, err := os.Stat(filepath.Join(f.spool, "shop")); err == nil {
		t.Fatal("refused folder upload left a spool dir")
	}
}

// A row at the host that the registrar did not write (an operator's own
// `carlos add`) is not a free name.
func TestShareRefusesForeignRegistryRow(t *testing.T) {
	f := newFixture(t)
	foreign := registry.Route{Host: "shop." + testDomain, Kind: "service", Addr: "127.0.0.1:1", App: "other", Status: "ready"}
	if err := f.reg.UpsertUnlessRootfs(foreign); err != nil {
		t.Fatal(err)
	}
	wantCode(t, f.shareLive(t, 1001, "shop", 8080), CodeOwned)
	wantCode(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "x"})), CodeOwned)
	if rt := f.row(t, "shop"); rt.Addr != "127.0.0.1:1" || rt.App != "other" {
		t.Fatalf("foreign row overwritten: %+v", rt)
	}
	if _, ok := f.r.Links.Get("shop"); ok {
		t.Fatal("link written")
	}
}

// On a registry failure partway through, Links goes back to what it was.
// A rootfs row landing at an owned host makes UpsertUnlessRootfs refuse
// after Links has been written, so the rollback itself runs.
func TestShareRollsBackLinksOnRegistryFailure(t *testing.T) {
	g := newFixture(t)
	wantOK(t, g.shareFolder(t, 1001, "mock", packSite(t, map[string]string{"index.html": "one"})))
	k0, _ := g.r.Links.Get("mock")
	rootfs := registry.Route{Host: "mock." + testDomain, Kind: "instance", Runtime: registry.RuntimeRootfsV1, Hibernate: true, Status: "ready"}
	if err := g.reg.Upsert(rootfs); err != nil {
		t.Fatal(err)
	}
	if rec := g.shareLive(t, 1001, "mock", 6000); rec.Code != 500 {
		t.Fatalf("reshare live over a rootfs row = %d %s", rec.Code, rec.Body)
	}
	if k, _ := g.r.Links.Get("mock"); !reflect.DeepEqual(k, k0) {
		t.Fatalf("live reshare not rolled back: %+v -> %+v", k0, k)
	}
	if rec := g.shareFolder(t, 1001, "mock", packSite(t, map[string]string{"index.html": "two"})); rec.Code != 500 {
		t.Fatalf("reshare folder over a rootfs row = %d %s", rec.Code, rec.Body)
	}
	if k, _ := g.r.Links.Get("mock"); !reflect.DeepEqual(k, k0) {
		t.Fatalf("folder reshare not rolled back: %+v -> %+v", k0, k)
	}
	if got := readCurrent(t, g.spool, "mock", "index.html"); got != "one" {
		t.Fatalf("current after rollback = %q", got)
	}
	if names := dirNames(t, filepath.Join(g.spool, "mock")); !equal(names, sorted("current", k0.Snapshot)) {
		t.Fatalf("spool after rollback: %v", names)
	}
	if rt := g.row(t, "mock"); rt.Runtime != registry.RuntimeRootfsV1 {
		t.Fatalf("rootfs row touched: %+v", rt)
	}
	if again, err := OpenLinks(g.linksPath); err != nil {
		t.Fatal(err)
	} else if k, _ := again.Get("mock"); !reflect.DeepEqual(k, k0) {
		t.Fatalf("on disk: %+v", k)
	}

	// A registry that fails outright: nothing is written anywhere.
	f := newFixture(t)
	wantOK(t, f.shareLive(t, 1001, "shop", 5173))
	before, _ := f.r.Links.Get("shop")
	f.reg.Close()

	rec := f.shareLive(t, 1001, "shop", 6000)
	if rec.Code < 500 {
		t.Fatalf("share with a closed registry = %d %s", rec.Code, rec.Body)
	}
	if after, _ := f.r.Links.Get("shop"); !reflect.DeepEqual(after, before) {
		t.Fatalf("link not rolled back: %+v -> %+v", before, after)
	}
	rec = f.shareLive(t, 1001, "fresh", 6000)
	if rec.Code < 500 {
		t.Fatalf("fresh share with a closed registry = %d", rec.Code)
	}
	if _, ok := f.r.Links.Get("fresh"); ok {
		t.Fatal("fresh link not rolled back")
	}
	rec = f.shareFolder(t, 1001, "site", packSite(t, map[string]string{"index.html": "x"}))
	if rec.Code < 500 {
		t.Fatalf("folder share with a closed registry = %d", rec.Code)
	}
	if _, ok := f.r.Links.Get("site"); ok {
		t.Fatal("folder link not rolled back")
	}
	if _, err := os.Lstat(filepath.Join(f.spool, "site", "current")); err == nil {
		t.Fatal("folder current left behind")
	}
	// Reopen the store from disk: the file agrees with memory.
	again, err := OpenLinks(f.linksPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := again.Get("shop"); got.Port != 5173 {
		t.Fatalf("on disk port = %d", got.Port)
	}
}

func TestUnshareRefusesNonOwner(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "ana"})))

	e := wantCode(t, f.unshare(t, 1002, "shop"), CodeNotYours)
	if e.Owner != "ana" {
		t.Fatalf("owner = %q", e.Owner)
	}
	if _, ok := f.r.Links.Get("shop"); !ok {
		t.Fatal("link removed")
	}
	if f.row(t, "shop") == nil {
		t.Fatal("row removed")
	}
	if got := readCurrent(t, f.spool, "shop", "index.html"); got != "ana" {
		t.Fatalf("current = %q", got)
	}
	wantCode(t, f.unshare(t, 1002, "nothing"), CodeUnknownLink)
}

func TestUnshareRemovesRowLinkAndSpool(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "ana"})))
	wantOK(t, f.unshare(t, 1001, "shop"))
	if rt := f.row(t, "shop"); rt != nil {
		t.Fatalf("row left: %+v", rt)
	}
	if _, ok := f.r.Links.Get("shop"); ok {
		t.Fatal("link left")
	}
	if _, err := os.Lstat(filepath.Join(f.spool, "shop")); !os.IsNotExist(err) {
		t.Fatalf("spool dir left: %v", err)
	}
	// The name is free again, for anyone.
	wantOK(t, f.shareLive(t, 1002, "shop", 8080))
}

func TestShareFolderSwapsCurrent(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "one"})))
	k1, _ := f.r.Links.Get("shop")
	if got := readCurrent(t, f.spool, "shop", "index.html"); got != "one" {
		t.Fatalf("current = %q", got)
	}
	rt := f.row(t, "shop")
	if rt.Kind != "static" || rt.App != "shop" || rt.Status != "ready" || rt.Addr != "" || rt.Host != "shop."+testDomain {
		t.Fatalf("row = %+v", rt)
	}

	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "two"})))
	k2, _ := f.r.Links.Get("shop")
	if got := readCurrent(t, f.spool, "shop", "index.html"); got != "two" {
		t.Fatalf("current = %q", got)
	}
	if k2.Snapshot == k1.Snapshot {
		t.Fatal("snapshot did not change")
	}
	// R7: the tree before stays until the next swap, so a request that
	// resolved current just before the swap can finish reading.
	if names := dirNames(t, filepath.Join(f.spool, "shop")); !equal(names, sorted("current", k1.Snapshot, k2.Snapshot)) {
		t.Fatalf("after two uploads: %v", names)
	}

	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "three"})))
	k3, _ := f.r.Links.Get("shop")
	if got := readCurrent(t, f.spool, "shop", "index.html"); got != "three" {
		t.Fatalf("current = %q", got)
	}
	// The first tree is gone; only the one before current stays.
	if names := dirNames(t, filepath.Join(f.spool, "shop")); !equal(names, sorted("current", k2.Snapshot, k3.Snapshot)) {
		t.Fatalf("after three uploads: %v", names)
	}
	target, err := os.Readlink(filepath.Join(f.spool, "shop", "current"))
	if err != nil || target != k3.Snapshot {
		t.Fatalf("current -> %q, %v; want %q", target, err, k3.Snapshot)
	}
	if k3.Created != k1.Created || !k3.Updated.After(k1.Updated) && !k3.Updated.Equal(k1.Updated) {
		t.Fatalf("created %v -> %v, updated %v -> %v", k1.Created, k3.Created, k1.Updated, k3.Updated)
	}
}

// zeros streams n zero bytes and counts what was read, so a test can send an
// over-cap body without allocating it.
type zeros struct{ n, read int64 }

func (z *zeros) Read(p []byte) (int, error) {
	if z.read >= z.n {
		return 0, io.EOF
	}
	k := int64(len(p))
	if rest := z.n - z.read; k > rest {
		k = rest
	}
	clear(p[:k])
	z.read += k
	return int(k), nil
}

func TestShareFolderOverCapRefused(t *testing.T) {
	f := newFixture(t)
	over := int64(MaxFolderBytes) + 1
	z := &zeros{n: over}
	req := httptest.NewRequest("POST", "http://devbox/share/folder?name=shop", z)
	req.ContentLength = over
	req = req.WithContext(WithPeerUID(req.Context(), 1001))
	rec := httptest.NewRecorder()
	f.r.Handler().ServeHTTP(rec, req)
	wantCode(t, rec, CodeFolderTooBig)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d", rec.Code)
	}
	if z.read > 1<<20 {
		t.Fatalf("read %d bytes of a body refused by its length", z.read)
	}
	if _, err := os.Stat(filepath.Join(f.spool, "shop")); err == nil {
		t.Fatal("extracted something")
	}
	if _, ok := f.r.Links.Get("shop"); ok {
		t.Fatal("link written")
	}

	// A body longer than it declared is cut at the cap by MaxBytesReader,
	// never buffered past it. (A real http.Server frames by Content-Length;
	// this drives the handler directly with a body that lies.)
	z = &zeros{n: over}
	req = httptest.NewRequest("POST", "http://devbox/share/folder?name=shop", z)
	req.ContentLength = 64
	req = req.WithContext(WithPeerUID(req.Context(), 1001))
	rec = httptest.NewRecorder()
	f.r.Handler().ServeHTTP(rec, req)
	if rec.Code == 200 {
		t.Fatal("a lying body was accepted")
	}
	if z.read > 1<<20 {
		t.Fatalf("read %d bytes of a body that declared 64", z.read)
	}

	// No declared length is refused before reading: the cap is decided up
	// front.
	z = &zeros{n: over}
	req = httptest.NewRequest("POST", "http://devbox/share/folder?name=shop", z)
	req.ContentLength = -1
	req = req.WithContext(WithPeerUID(req.Context(), 1001))
	rec = httptest.NewRecorder()
	f.r.Handler().ServeHTTP(rec, req)
	wantCode(t, rec, CodeBadRequest)
	if z.read != 0 {
		t.Fatalf("read %d bytes of a body with no length", z.read)
	}

	// A small archive that unpacks to more than the spool can ever hold is
	// too big, refused before anything is written (a gzip bomb).
	f.r.SpoolCap = 1 << 20
	bomb := rawTar(t, &tar.Header{Name: "big.bin", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2 << 20})
	wantCode(t, f.shareFolder(t, 1001, "shop", bomb), CodeFolderTooBig)
	if _, err := os.Stat(filepath.Join(f.spool, "shop")); err == nil {
		t.Fatal("bomb extracted")
	}
}

func TestSpoolFullRefused(t *testing.T) {
	f := newFixture(t)
	// The spool counts blocks: "one" occupies its dir, current, the
	// snapshot dir and a.bin, a block each (16 KiB). Admitting an upload
	// charges its snapshot dir and file plus three publication blocks
	// (20 KiB), so a second upload no longer fits under 32 KiB.
	f.r.SpoolCap = 32 << 10
	wantOK(t, f.shareFolder(t, 1001, "one", packSite(t, map[string]string{"a.bin": strings.Repeat("a", 2000)})))
	wantCode(t, f.shareFolder(t, 1002, "two", packSite(t, map[string]string{"b.bin": strings.Repeat("b", 2000)})), CodeSpoolFull)
	if _, err := os.Stat(filepath.Join(f.spool, "two")); err == nil {
		if names := dirNames(t, filepath.Join(f.spool, "two")); len(names) != 0 {
			t.Fatalf("refused upload left %v", names)
		}
	}
	if _, ok := f.r.Links.Get("two"); ok {
		t.Fatal("link written")
	}
	if rt := f.row(t, "two"); rt != nil {
		t.Fatal("row written")
	}
	// Re-sharing counts the trees already there, which go only after the
	// swap: the same upload again does not fit.
	wantCode(t, f.shareFolder(t, 1001, "one", packSite(t, map[string]string{"a.bin": strings.Repeat("c", 2000)})), CodeSpoolFull)
	if got := readCurrent(t, f.spool, "one", "a.bin"); got[0] != 'a' {
		t.Fatal("current changed on a refused upload")
	}

	// Empty files are not free: each costs a block, so an archive of many
	// empty files cannot fill the disk's inodes for nothing.
	g := newFixture(t)
	g.r.SpoolCap = 64 << 10
	empty := map[string]string{}
	for i := 0; i < 20; i++ {
		empty[fmt.Sprintf("e%02d", i)] = ""
	}
	wantOK(t, g.shareFolder(t, 1001, "few", packSite(t, map[string]string{"e": ""})))
	for i := 20; i < 40; i++ {
		empty[fmt.Sprintf("e%02d", i)] = ""
	}
	wantCode(t, g.shareFolder(t, 1001, "many", packSite(t, empty)), CodeFolderTooBig)
	if _, err := os.Stat(filepath.Join(g.spool, "many")); err == nil {
		t.Fatal("refused upload left a spool dir")
	}
}

func TestShareFolderRefusesEscapes(t *testing.T) {
	f := newFixture(t)
	outside := t.TempDir()
	cases := map[string][]byte{
		"dotdot":   rawTar(t, &tar.Header{Name: "../escape.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}),
		"absolute": rawTar(t, &tar.Header{Name: filepath.Join(outside, "abs.txt"), Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}),
		"symlink":  rawTar(t, &tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: outside}),
		"hardlink": rawTar(t, &tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}),
		"notgzip":  []byte("not an archive"),
	}
	for label, data := range cases {
		wantCode(t, f.shareFolder(t, 1001, "shop", data), CodeBadRequest)
		if _, ok := f.r.Links.Get("shop"); ok {
			t.Fatalf("%s: link written", label)
		}
	}
	if names := dirNames(t, outside); len(names) != 0 {
		t.Fatalf("wrote outside the spool: %v", names)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.spool), "escape.txt")); err == nil {
		t.Fatal("dotdot escaped")
	}
}

// A symlink planted where a link's spool dir belongs is never written
// through, and never followed on removal.
func TestShareFolderRefusesPlantedSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	f := newFixture(t)
	outside := t.TempDir()
	if err := os.MkdirAll(f.spool, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.spool, "shop")); err != nil {
		t.Fatal(err)
	}
	rec := f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "x"}))
	if rec.Code == 200 {
		t.Fatal("shared through a planted symlink")
	}
	if names := dirNames(t, outside); len(names) != 0 {
		t.Fatalf("wrote through the symlink: %v", names)
	}
	if _, ok := f.r.Links.Get("shop"); ok {
		t.Fatal("link written")
	}

	// Removing a folder link whose dir was swapped for a symlink removes the
	// symlink, not what it names.
	if err := os.Remove(filepath.Join(f.spool, "shop")); err != nil {
		t.Fatal(err)
	}
	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "x"})))
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.spool, "shop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.spool, "shop")); err != nil {
		t.Fatal(err)
	}
	wantOK(t, f.unshare(t, 1001, "shop"))
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatalf("unshare followed the symlink: %v", err)
	}
}

func TestReshareSwitchesKind(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareLive(t, 1001, "shop", 5173))
	created, _ := f.r.Links.Get("shop")

	// live -> folder
	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "mock"})))
	rt := f.row(t, "shop")
	if rt.Kind != "static" || rt.Addr != "" || rt.App != "shop" || rt.Status != "ready" {
		t.Fatalf("row after live->folder = %+v", rt)
	}
	k, _ := f.r.Links.Get("shop")
	if k.Kind != KindFolder || k.Port != 0 || k.Snapshot == "" || k.OwnerUID != 1001 || !k.Created.Equal(created.Created) {
		t.Fatalf("link after live->folder = %+v", k)
	}
	if got := readCurrent(t, f.spool, "shop", "index.html"); got != "mock" {
		t.Fatalf("current = %q", got)
	}

	// folder -> live
	wantOK(t, f.shareLive(t, 1001, "shop", 3000))
	rt = f.row(t, "shop")
	if rt.Kind != "service" || rt.Addr != "127.0.0.1:3000" || rt.App != "shop" || rt.Status != "ready" {
		t.Fatalf("row after folder->live = %+v", rt)
	}
	k, _ = f.r.Links.Get("shop")
	if k.Kind != KindLive || k.Port != 3000 || k.Snapshot != "" {
		t.Fatalf("link after folder->live = %+v", k)
	}
	if _, err := os.Lstat(filepath.Join(f.spool, "shop")); !os.IsNotExist(err) {
		t.Fatalf("spool dir left after folder->live: %v", err)
	}
}

func TestShareLiveBeforeServerUp(t *testing.T) {
	if AnswerTimeout != 300*time.Millisecond {
		t.Fatalf("dial timeout = %v, want 300ms", AnswerTimeout)
	}
	f := newFixture(t)
	port := closedPort(t)
	wantOK(t, f.shareLive(t, 1001, "shop", port))
	got := f.list(t, 1002) // any local caller may list
	if len(got) != 1 || got[0].Name != "shop" || got[0].Answering {
		t.Fatalf("list before the server = %+v", got)
	}
	if got[0].Target != fmt.Sprintf("127.0.0.1:%d", port) || got[0].Kind != KindLive || got[0].Owner != "ana" {
		t.Fatalf("entry = %+v", got[0])
	}
	if got[0].Host != "shop."+testDomain {
		t.Fatalf("host = %q", got[0].Host)
	}

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Skipf("port %d was taken in between: %v", port, err)
	}
	defer ln.Close()
	if got := f.list(t, 1002); len(got) != 1 || !got[0].Answering {
		t.Fatalf("list after the server = %+v", got)
	}
}

// The dials run at once, so many silent ports cost one timeout, not many.
// The dial is swapped for one that takes the whole timeout, as a filtered
// port would; loopback refusals are too quick to tell serial from parallel.
func TestListDialsConcurrently(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 8; i++ {
		wantOK(t, f.shareLive(t, 1001, fmt.Sprintf("app%d", i), closedPort(t)))
	}
	dialAnswer = func(context.Context, int) bool { time.Sleep(AnswerTimeout); return false }
	t.Cleanup(func() { dialAnswer = answering })
	start := time.Now()
	got := f.list(t, 1001)
	if len(got) != 8 {
		t.Fatalf("list = %d entries", len(got))
	}
	if d := time.Since(start); d > 4*AnswerTimeout {
		t.Fatalf("list took %v", d)
	}
}

// An account the machine no longer knows is listed as structured state: an
// empty owner and the uid, never a "uid N" string. Refusals still name it
// as "uid N", which the deck's owner placeholder shows as is.
func TestListShowsUnknownOwnerAsEmptyWithUID(t *testing.T) {
	f := newFixture(t)
	f.r.LookupUser = func(uint32) string { return "" }
	wantOK(t, f.shareLive(t, 1003, "shop", closedPort(t)))
	got := f.list(t, 1001)
	if len(got) != 1 || got[0].Owner != "" || got[0].OwnerUID != 1003 {
		t.Fatalf("list = %+v", got)
	}
	e := wantCode(t, f.shareLive(t, 1001, "shop", 8080), CodeOwned)
	if e.Owner != "uid 1003" {
		t.Fatalf("owned owner = %q", e.Owner)
	}
	// A nil LookupUser behaves the same.
	f.r.LookupUser = nil
	if got := f.list(t, 1001); got[0].Owner != "" || got[0].OwnerUID != 1003 {
		t.Fatalf("nil lookup entry = %+v", got[0])
	}
	// A known account is listed by name.
	f.r.LookupUser = func(uid uint32) string { return testUsers[uid] }
	wantOK(t, f.shareLive(t, 1001, "mine", closedPort(t)))
	for _, e := range f.list(t, 1001) {
		if e.Name == "mine" && (e.Owner != "ana" || e.OwnerUID != 1001) {
			t.Fatalf("known owner entry = %+v", e)
		}
	}
}

func TestRegistrarRestartKeepsLinks(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareLive(t, 1001, "live", closedPort(t)))
	wantOK(t, f.shareFolder(t, 1002, "mock", packSite(t, map[string]string{"index.html": "kept"})))
	before := f.list(t, 1001)
	rowsBefore, err := f.reg.List()
	if err != nil {
		t.Fatal(err)
	}

	links, err := OpenLinks(f.linksPath)
	if err != nil {
		t.Fatal(err)
	}
	fresh := &Registrar{Reg: f.reg, Links: links, Domain: testDomain, SpoolRoot: f.spool, SpoolCap: 5 << 30, LookupUser: f.r.LookupUser}
	f.r = fresh
	after := f.list(t, 1001)
	if len(after) != len(before) {
		t.Fatalf("list %+v -> %+v", before, after)
	}
	for i := range before {
		b, a := before[i], after[i]
		if b.Name != a.Name || b.Owner != a.Owner || b.OwnerUID != a.OwnerUID || b.Kind != a.Kind || b.Target != a.Target || !b.Created.Equal(a.Created) || !b.Updated.Equal(a.Updated) {
			t.Fatalf("entry %d: %+v -> %+v", i, b, a)
		}
	}
	rowsAfter, err := f.reg.List()
	if err != nil || len(rowsAfter) != len(rowsBefore) {
		t.Fatalf("rows %d -> %d (%v)", len(rowsBefore), len(rowsAfter), err)
	}

	// The folder still serves through the edge's local-static handler.
	e, err := edge.New(f.reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	edge.WithLocalStatic(f.spool)(e)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "http://mock."+testDomain+"/", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "kept" {
		t.Fatalf("edge GET / = %d %q", rec.Code, rec.Body.String())
	}

	// And the owner is still the owner.
	wantCode(t, f.unshare(t, 1001, "mock"), CodeNotYours)
	wantOK(t, f.unshare(t, 1002, "mock"))
}

// A request with no peer uid in its context is refused, whatever it asks.
func TestRegistrarRefusesNoIdentity(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/list", ""},
		{"POST", "/share/live", `{"name":"shop","port":8080}`},
		{"POST", "/unshare", `{"name":"shop"}`},
		{"POST", "/share/folder?name=shop", "x"},
	} {
		req := httptest.NewRequest(c.method, "http://devbox"+c.path, strings.NewReader(c.body))
		rec := httptest.NewRecorder()
		f.r.Handler().ServeHTTP(rec, req)
		wantCode(t, rec, CodeBadRequest)
	}
	// ConnContext on a conn it cannot read credentials from gives no
	// identity: never uid 0 or any other.
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx := ConnContext(context.Background(), a)
	if _, ok := peerUIDFrom(ctx); ok {
		t.Fatal("a pipe conn got an identity")
	}
	req := httptest.NewRequest("GET", "http://devbox/list", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	f.r.Handler().ServeHTTP(rec, req)
	wantCode(t, rec, CodeBadRequest)
	if _, ok := f.r.Links.Get("shop"); ok {
		t.Fatal("link written")
	}
}

// The client cannot name itself: an owner or uid field in the body is
// ignored.
func TestRegistrarIgnoresClaimedIdentity(t *testing.T) {
	f := newFixture(t)
	body := `{"name":"shop","port":8080,"uid":1001,"ownerUID":1001,"owner":"ana"}`
	wantOK(t, f.do(t, 1002, "POST", "/share/live", strings.NewReader(body)))
	k, _ := f.r.Links.Get("shop")
	if k.OwnerUID != 1002 || k.OwnerName != "ben" {
		t.Fatalf("link = %+v", k)
	}
}

func TestRegistrarUnknownRoutes(t *testing.T) {
	f := newFixture(t)
	wantCode(t, f.do(t, 1001, "GET", "/nope", nil), CodeBadRequest)
	wantCode(t, f.do(t, 1001, "GET", "/share/live", nil), CodeBadRequest)
	wantCode(t, f.do(t, 1001, "POST", "/list", nil), CodeBadRequest)
	wantCode(t, f.do(t, 1001, "POST", "/share/live", strings.NewReader("{")), CodeBadRequest)
	wantCode(t, f.do(t, 1001, "POST", "/unshare", strings.NewReader(`{"name":`)), CodeBadRequest)
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sorted(s ...string) []string {
	sort.Strings(s)
	return s
}

// The spool cap holds after every accepted upload, counting the
// directories ExtractSite makes implicitly for nested files and the
// publication entries (link dir, current), not just archive entries.
func TestShareFolderSpoolCapCountsImplicitDirs(t *testing.T) {
	const b = spoolBlock
	nested := rawTar(t, &tar.Header{Name: "a/b/c/file", Typeflag: tar.TypeReg, Mode: 0o644})

	// One empty a/b/c/file occupies 7 blocks once published: link dir,
	// current, snapshot dir, a, a/b, a/b/c, file. Admission charges those
	// plus the transient swap symlink: 8 blocks.
	f := newFixture(t)
	f.r.SpoolCap = 8*b - 1
	wantCode(t, f.shareFolder(t, 1001, "shop", nested), CodeSpoolFull)
	if _, err := os.Lstat(filepath.Join(f.spool, "shop")); !os.IsNotExist(err) {
		t.Fatalf("refused upload left a spool dir: %v", err)
	}
	f.r.SpoolCap = 8 * b
	wantOK(t, f.shareFolder(t, 1001, "shop", nested))
	if used, err := spoolUsage(f.spool); err != nil || used != 7*b {
		t.Fatalf("usage = %d, %v; want %d", used, err, 7*b)
	}

	// Many distinct directory chains, no directory headers, uploaded until
	// the spool refuses: usage never passes the cap. One upload is 51
	// blocks of snapshot (its dir and 10 chains of d/x/y/z/f) and admission
	// charges 54. Two names alternate, so after the first two uploads
	// (106 blocks published) every upload is a reshare that keeps the
	// previous tree beside the new one (R7): the third lands at 157 blocks
	// and the fourth at 208. The fifth would need 208+54, past the cap.
	var hdrs []*tar.Header
	for i := 0; i < 10; i++ {
		hdrs = append(hdrs, &tar.Header{Name: fmt.Sprintf("d%d/x/y/z/f", i), Typeflag: tar.TypeReg, Mode: 0o644})
	}
	chains := rawTar(t, hdrs...)
	g := newFixture(t)
	g.r.SpoolCap = 220 * b
	accepted, reshared := 0, 0
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("s%d", i%2)
		rec := g.shareFolder(t, 1001, name, chains)
		if rec.Code != 200 {
			wantCode(t, rec, CodeSpoolFull)
			break
		}
		accepted++
		if seen[name] {
			reshared++
			// The reshare kept the previous tree: two snapshots and current.
			if n := len(dirNames(t, filepath.Join(g.spool, name))); n != 3 {
				t.Fatalf("upload %d: %s holds %d entries, want current and two snapshots", i, name, n)
			}
		}
		seen[name] = true
		used, err := spoolUsage(g.spool)
		if err != nil {
			t.Fatal(err)
		}
		if used > g.r.SpoolCap {
			t.Fatalf("upload %d: usage %d passes the cap %d", i, used, g.r.SpoolCap)
		}
	}
	if accepted != 4 || reshared != 2 {
		t.Fatalf("accepted %d uploads with %d reshares, want 4 with 2", accepted, reshared)
	}
}

// A directory sync that fails after the rename landed leaves current
// pointing at the previous tree, not at the new one rollback deletes.
func TestShareFolderSyncFailureRestoresCurrent(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "one"})))
	k0, _ := f.r.Links.Get("shop")
	row0 := f.row(t, "shop")

	failed := 0
	syncSpoolDir = func(string) error { failed++; return syscall.EIO }
	t.Cleanup(func() { syncSpoolDir = syncDir })
	if rec := f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "two"})); rec.Code != 500 {
		t.Fatalf("reshare with a failing sync = %d %s", rec.Code, rec.Body)
	}
	if failed == 0 {
		t.Fatal("the sync seam was not reached")
	}
	if got := readCurrent(t, f.spool, "shop", "index.html"); got != "one" {
		t.Fatalf("current after rollback = %q", got)
	}
	if target, _ := os.Readlink(filepath.Join(f.spool, "shop", "current")); target != k0.Snapshot {
		t.Fatalf("current -> %q, want %q", target, k0.Snapshot)
	}
	if k, _ := f.r.Links.Get("shop"); !reflect.DeepEqual(k, k0) {
		t.Fatalf("link not restored: %+v -> %+v", k0, k)
	}
	if names := dirNames(t, filepath.Join(f.spool, "shop")); !equal(names, sorted("current", k0.Snapshot)) {
		t.Fatalf("spool after rollback: %v", names)
	}
	if rt := f.row(t, "shop"); rt.Kind != row0.Kind || rt.App != row0.App {
		t.Fatalf("row changed: %+v", rt)
	}

	// A first share whose sync fails leaves nothing behind.
	if rec := f.shareFolder(t, 1001, "fresh", packSite(t, map[string]string{"index.html": "x"})); rec.Code != 500 {
		t.Fatalf("first share with a failing sync = %d", rec.Code)
	}
	if _, err := os.Lstat(filepath.Join(f.spool, "fresh")); !os.IsNotExist(err) {
		t.Fatalf("spool dir left: %v", err)
	}
	if _, ok := f.r.Links.Get("fresh"); ok {
		t.Fatal("link left")
	}
	if f.row(t, "fresh") != nil {
		t.Fatal("row written")
	}

	// With the sync back, the next upload works.
	syncSpoolDir = syncDir
	wantOK(t, f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "three"})))
	if got := readCurrent(t, f.spool, "shop", "index.html"); got != "three" {
		t.Fatalf("current = %q", got)
	}
}

// An Lstat error other than not-exist while naming the snapshot is returned,
// not retried forever under the registrar lock, and the extracted temp tree
// is removed.
func TestShareFolderLstatErrorDoesNotSpin(t *testing.T) {
	f := newFixture(t)
	calls := 0
	lstatSnapshot = func(string) (os.FileInfo, error) { calls++; return nil, syscall.EACCES }
	t.Cleanup(func() { lstatSnapshot = os.Lstat })

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.shareFolder(t, 1001, "shop", packSite(t, map[string]string{"index.html": "x"})) }()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("share did not return: the snapshot loop spins")
	}
	if rec.Code != 500 {
		t.Fatalf("share = %d %s", rec.Code, rec.Body)
	}
	if calls != 1 {
		t.Fatalf("lstat called %d times, want 1", calls)
	}
	if _, err := os.Lstat(filepath.Join(f.spool, "shop")); !os.IsNotExist(err) {
		t.Fatalf("spool dir left: %v", err)
	}
	if _, ok := f.r.Links.Get("shop"); ok {
		t.Fatal("link written")
	}

	// The lock was released: the next share goes through.
	lstatSnapshot = os.Lstat
	wantOK(t, f.shareLive(t, 1001, "other", 8080))
}

// checkOwnedRoutes reopens the link store from disk, as a restarted
// registrar would, and checks the invariant every failed mutation must keep:
// every route under the devbox domain has an owner record, and every owner
// record has its route. The store in memory must match the disk too.
func checkOwnedRoutes(t *testing.T, f *fixture) *Links {
	t.Helper()
	again, err := OpenLinks(f.linksPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	hosts := map[string]bool{}
	for _, rt := range rows {
		if strings.HasSuffix(rt.Host, "."+testDomain) {
			hosts[rt.Host] = true
		}
	}
	for _, k := range again.All() {
		h := k.Name + "." + testDomain
		if !hosts[h] {
			t.Fatalf("owner record %s has no route", k.Name)
		}
		delete(hosts, h)
	}
	for h := range hosts {
		t.Fatalf("route %s has no owner record", h)
	}
	if disk, mem := again.All(), f.r.Links.All(); !reflect.DeepEqual(disk, mem) {
		t.Fatalf("links on disk %+v, in memory %+v", disk, mem)
	}
	return again
}

// failLinksSyncOnce fails the next links directory sync after its rename,
// and only that one; failLinksSync (links_test.go) fails every one.
func failLinksSyncOnce(t *testing.T) *int {
	t.Helper()
	calls := 0
	syncLinksDir = func(dir string) error {
		calls++
		if calls == 1 {
			return syscall.EIO
		}
		return syncDir(dir)
	}
	t.Cleanup(func() { syncLinksDir = syncDir })
	return &calls
}

// A share whose links write lands but whose directory sync fails is rolled
// back on disk, not only in memory: after a restart there is no owner
// record without its route, whether the sync fails once or keeps failing
// through the rollback.
func TestShareRollsBackUnsyncedLink(t *testing.T) {
	for _, mode := range []string{"once", "always"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			wantOK(t, f.shareLive(t, 1001, "live", 5173))
			wantOK(t, f.shareFolder(t, 1001, "site", packSite(t, map[string]string{"index.html": "one"})))
			live0, _ := f.r.Links.Get("live")
			site0, _ := f.r.Links.Get("site")
			var calls *int
			if mode == "once" {
				calls = failLinksSyncOnce(t)
			} else {
				calls = failLinksSync(t)
			}
			// rearm zeroes the count, so in "once" mode the next operation's
			// first sync fails again.
			rearm := func() { *calls = 0 }

			// First shares: no record and no row survive.
			wantCode(t, f.shareLive(t, 1001, "fresh", 6000), CodeInternal)
			if *calls < 2 {
				t.Fatalf("sync seam called %d times; the rollback did not write", *calls)
			}
			rearm()
			wantCode(t, f.shareFolder(t, 1001, "page", packSite(t, map[string]string{"index.html": "x"})), CodeInternal)
			rearm()
			// Reshares: the earlier record and row survive, unchanged.
			wantCode(t, f.shareLive(t, 1001, "live", 6000), CodeInternal)
			rearm()
			wantCode(t, f.shareFolder(t, 1001, "site", packSite(t, map[string]string{"index.html": "two"})), CodeInternal)

			again := checkOwnedRoutes(t, f)
			for _, n := range []string{"fresh", "page"} {
				if _, ok := again.Get(n); ok {
					t.Fatalf("%s: record left on disk", n)
				}
			}
			if _, err := os.Lstat(filepath.Join(f.spool, "page")); !os.IsNotExist(err) {
				t.Fatalf("page: spool dir left: %v", err)
			}
			if k, _ := again.Get("live"); !reflect.DeepEqual(k, live0) {
				t.Fatalf("live on disk %+v, want %+v", k, live0)
			}
			if k, _ := again.Get("site"); !reflect.DeepEqual(k, site0) {
				t.Fatalf("site on disk %+v, want %+v", k, site0)
			}
			if rt := f.row(t, "live"); rt.Addr != liveAddr(5173) {
				t.Fatalf("live row %+v", rt)
			}
			if got := readCurrent(t, f.spool, "site", "index.html"); got != "one" {
				t.Fatalf("site current = %q", got)
			}

			// Once the disk behaves, the names work as before: free ones are
			// free, and the owner still owns the rest.
			syncLinksDir = syncDir
			wantOK(t, f.shareLive(t, 1002, "fresh", 6000))
			wantOK(t, f.shareFolder(t, 1002, "page", packSite(t, map[string]string{"index.html": "x"})))
			wantCode(t, f.shareLive(t, 1002, "live", 6000), CodeOwned)
			wantOK(t, f.unshare(t, 1001, "site"))
			checkOwnedRoutes(t, f)
		})
	}
}

// An unshare whose links delete lands but whose directory sync fails puts
// the record back and then the row, so the owner still owns a link that
// serves and can unshare it again.
func TestUnshareRollsBackUnsyncedLink(t *testing.T) {
	for _, mode := range []string{"once", "always"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			wantOK(t, f.shareLive(t, 1001, "shop", 5173))
			wantOK(t, f.shareFolder(t, 1001, "site", packSite(t, map[string]string{"index.html": "one"})))
			shop0, _ := f.r.Links.Get("shop")
			if mode == "once" {
				failLinksSyncOnce(t)
			} else {
				failLinksSync(t)
			}
			wantCode(t, f.unshare(t, 1001, "shop"), CodeInternal)
			if mode == "once" {
				failLinksSyncOnce(t)
			}
			wantCode(t, f.unshare(t, 1001, "site"), CodeInternal)

			again := checkOwnedRoutes(t, f)
			if k, _ := again.Get("shop"); !reflect.DeepEqual(k, shop0) {
				t.Fatalf("shop on disk %+v, want %+v", k, shop0)
			}
			if rt := f.row(t, "shop"); rt == nil || rt.Addr != liveAddr(5173) {
				t.Fatalf("shop row %+v", rt)
			}
			if got := readCurrent(t, f.spool, "site", "index.html"); got != "one" {
				t.Fatalf("site current = %q", got)
			}

			syncLinksDir = syncDir
			wantCode(t, f.unshare(t, 1002, "shop"), CodeNotYours)
			wantOK(t, f.unshare(t, 1001, "shop"))
			wantOK(t, f.unshare(t, 1001, "site"))
			checkOwnedRoutes(t, f)
			if f.row(t, "shop") != nil || f.row(t, "site") != nil {
				t.Fatal("rows left after unshare")
			}
		})
	}
}

// When the record cannot be put back after an unsynced delete, the unshare
// is finished instead: the row stays deleted and the spool goes, so no
// route is left without an owner.
func TestUnshareFinishesWhenRecordCannotReturn(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.shareFolder(t, 1001, "site", packSite(t, map[string]string{"index.html": "one"})))
	path := f.r.Links.path
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The delete's rename lands and its sync fails; from then on every
	// rename fails, so the record cannot be put back.
	syncLinksDir = func(string) error {
		f.r.Links.path = blocked
		return syscall.EIO
	}
	t.Cleanup(func() { syncLinksDir = syncDir })
	wantCode(t, f.unshare(t, 1001, "site"), CodeInternal)
	f.r.Links.path = path

	checkOwnedRoutes(t, f)
	if f.row(t, "site") != nil {
		t.Fatal("row restored with no owner record behind it")
	}
	if _, err := os.Lstat(filepath.Join(f.spool, "site")); !os.IsNotExist(err) {
		t.Fatalf("spool dir left: %v", err)
	}
}

// A _headers or _redirects at the root over the edge's limit is refused at
// admission, before anything is written, however well it compresses. At
// the limit, or deeper in the tree where the edge never reads it as rules,
// the same file is accepted.
func TestShareFolderRefusesOversizedRuleFiles(t *testing.T) {
	for _, file := range []string{"_headers", "_redirects"} {
		t.Run(file, func(t *testing.T) {
			limit, ok := edge.RuleFileLimit(file)
			if !ok {
				t.Fatalf("edge has no limit for %s", file)
			}
			f := newFixture(t)
			for _, name := range []string{file, "./" + file} {
				over := rawTar(t, &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: limit + 1})
				wantCode(t, f.shareFolder(t, 1001, "shop", over), CodeFolderTooBig)
			}
			if _, err := os.Lstat(filepath.Join(f.spool, "shop")); !os.IsNotExist(err) {
				t.Fatalf("refused upload left a spool dir: %v", err)
			}
			if _, ok := f.r.Links.Get("shop"); ok {
				t.Fatal("refused upload wrote a link")
			}
			at := rawTar(t, &tar.Header{Name: file, Typeflag: tar.TypeReg, Mode: 0o644, Size: limit})
			wantOK(t, f.shareFolder(t, 1001, "shop", at))
			nested := rawTar(t, &tar.Header{Name: "sub/" + file, Typeflag: tar.TypeReg, Mode: 0o644, Size: limit + 1})
			wantOK(t, f.shareFolder(t, 1001, "deep", nested))
		})
	}
}
