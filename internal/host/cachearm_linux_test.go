package host

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/pageindex"
	"github.com/carlosframework/platform/internal/registry"
)

// The edge binds and serves while the asset store is still opening, and
// arms both caches on the live edge once the open finishes (v0.47.0
// flagship incident, #421). The child is this test binary running the
// production edge.RunWithActivatorReady, with a ready hook that arms
// through armEdgeCaches as runAgent's does. The store is real; one of its
// .meta files is a FIFO, so assetcache.Open blocks inside its scan until
// the parent writes to it: an open that takes as long as the parent says,
// on the real code path.

const slowOpenChild = "CARLOS_TEST_SLOW_CACHE_OPEN_CHILD"

func TestEdgeServesWhileTheCachesOpen(t *testing.T) {
	if mode := os.Getenv(slowOpenChild); mode != "" {
		slowOpenChildMain(t, mode)
		return
	}
	t.Run("open finishes", func(t *testing.T) {
		c := startSlowOpenChild(t, "dev")
		// The rendezvous: this open returns only once the child's
		// assetcache.Open has the FIFO open for reading, mid-scan, where it
		// stays until this side writes and closes.
		fifo := c.openFIFO(t)
		c.wantServed(t, "while the asset store is opening")
		if c.saw("asset cache armed") {
			t.Fatal("the asset cache armed before its open finished")
		}
		if _, err := fifo.Write([]byte("not a meta")); err != nil {
			t.Fatal(err)
		}
		fifo.Close()
		// The store's two entries are indexed, then the page index's open
		// deletes the page object (pageindex.Open), as on every start.
		c.waitFor(t, "agent: asset cache armed at")
		if !c.saw("2 entries on disk)") {
			t.Fatalf("the store did not open with its two entries:\n%s", c.log())
		}
		c.waitFor(t, "slow-open child: asset cache enabled on the live edge")
		c.waitFor(t, "agent: page cache armed")
		c.waitFor(t, "slow-open child: page index published on the live edge")
		if _, err := os.Stat(filepath.Join(c.cacheDir, c.assetID+".meta")); err != nil {
			t.Fatalf("the asset entry is gone after the opens: %v", err)
		}
		if _, err := os.Stat(filepath.Join(c.cacheDir, c.pageID+".meta")); !os.IsNotExist(err) {
			t.Fatalf("the page object survived the page index's open: %v", err)
		}
		c.wantServed(t, "once both caches are armed")
		c.stop(t)
	})
	t.Run("shutdown while opening", func(t *testing.T) {
		c := startSlowOpenChild(t, "dev")
		fifo := c.openFIFO(t)
		c.wantServed(t, "while the asset store is opening")
		// SIGTERM while assetcache.Open is blocked, then the open completes
		// across the shutdown boundary: the live edge gets nothing and the
		// policy never publishes (H5). Shutdown did not wait for the open.
		if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		c.waitFor(t, "edge: draining and shutting down")
		if _, err := fifo.Write([]byte("not a meta")); err != nil {
			t.Fatal(err)
		}
		fifo.Close()
		c.waitExit(t)
		if !c.saw("agent: asset cache not armed: the edge is shutting down (2 entries on disk)") || !c.saw("slow-open child: publishing=false") {
			t.Fatalf("an open finished after the shutdown began was not refused:\n%s", c.log())
		}
		if c.saw("enabled on the live edge") || c.saw("published on the live edge") {
			t.Fatalf("a cache reached the edge after its shutdown began:\n%s", c.log())
		}
		if _, err := os.Stat(filepath.Join(c.cacheDir, c.assetID+".meta")); err != nil {
			t.Fatalf("an interrupted arming lost the asset entry: %v", err)
		}
	})
}

// H2: the cache work starts after the public listeners are taken and
// served, never before: in production (TLS) mode, with the listeners bound
// by the edge itself and with systemd's inherited ones. At its first store
// operation the child asks the edge whether it serves (Edge.Serving, set
// after both Serve calls launch); then, with the asset open held on the
// FIFO, the edge answers an HTTP request. No timed wait decides anything.
func TestCacheWorkWaitsForThePublicListeners(t *testing.T) {
	if os.Getenv(slowOpenChild) != "" {
		return // the child runs in TestEdgeServesWhileTheCachesOpen
	}
	for _, mode := range []string{"self-bound", "inherited"} {
		t.Run(mode, func(t *testing.T) {
			c := startSlowOpenChild(t, mode)
			first := c.waitFor(t, "slow-open child: first cache operation")
			if !strings.Contains(first, "serving=true") {
				t.Fatalf("the cache work started before the edge served: %q\n%s", first, c.log())
			}
			if mode == "inherited" {
				// Both listeners are the parent's sockets, not fresh ones,
				// and the request goes to the address the parent bound.
				want := fmt.Sprintf("http %s inherited from systemd, https %s inherited from systemd", c.inheritedHTTP, c.inheritedHTTPS)
				if l := c.waitFor(t, "edge: listeners: "); !strings.Contains(l, want) {
					t.Fatalf("the listeners line %q does not name both inherited listeners (%s)", l, want)
				}
				c.addr = c.inheritedHTTP
			}
			fifo := c.openFIFO(t) // the asset open is held mid-scan
			c.wantServed(t, "while the asset open is held")
			if _, err := fifo.Write([]byte("not a meta")); err != nil {
				t.Fatal(err)
			}
			fifo.Close()
			if l := c.waitFor(t, "edge: listeners: "); !strings.Contains(l, "after the process started") {
				t.Fatalf("the listeners line does not say when the bind was: %q", l)
			}
			c.waitFor(t, "slow-open child: page index published on the live edge")
			c.stop(t)
		})
	}
}

// slowOpenChildMain is the child: the edge, armed as runAgent arms.
func slowOpenChildMain(t *testing.T, mode string) {
	dd := os.Getenv("CARLOS_DATA_DIR")
	w := catchingWorld(t)
	p := armAssetPolicy(bothCachesEnv, w.reg, w.auth, w.cache, w.servingBuild)
	args := []string{"-registry", filepath.Join(dd, "registry.db")}
	if mode == "dev" {
		args = append(args, "-dev", "-http", "127.0.0.1:0")
	} else {
		args = append(args, "-acme-cache", filepath.Join(dd, "acme"), "-http", "127.0.0.1:0", "-https", "127.0.0.1:0")
	}
	if mode == "inherited" {
		// systemd sets LISTEN_PID to the process it starts.
		os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	}
	fs := &childFS{fs: roomyFS}
	var done <-chan struct{}
	edge.RunWithActivatorReady(args, nil, nil, func(e *edge.Edge) {
		fs.e = e
		done = armEdgeCaches(t.Context(), bothCachesEnv, dd, fs, p, imageHelper{}, liveEdgeLogger{e})
	})
	// After the shutdown: wait for an arming still under way, then say
	// what the policy publishes.
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
	log.Printf("slow-open child: publishing=%v", p.active() != nil)
	os.Exit(0)
}

// childFS logs the first touch of the store, and whether the edge served
// at that moment.
type childFS struct {
	fs    assetcache.FS
	e     *edge.Edge
	first sync.Once
}

func (f *childFS) Space(dir string) (uint64, uint64, error) {
	f.first.Do(func() { log.Printf("slow-open child: first cache operation; serving=%v", f.e.Serving()) })
	return f.fs.Space(dir)
}

// liveEdgeLogger is the live edge, saying when each cache reached it.
type liveEdgeLogger struct{ *edge.Edge }

func (l liveEdgeLogger) EnableAssetCache(s *assetcache.Store, local edge.LocalAssets) {
	l.Edge.EnableAssetCache(s, local)
	log.Print("slow-open child: asset cache enabled on the live edge")
}

func (l liveEdgeLogger) PublishPageIndex(x *pageindex.Index) {
	l.Edge.PublishPageIndex(x)
	log.Print("slow-open child: page index published on the live edge")
}

type slowOpen struct {
	cmd             *exec.Cmd
	addr            string
	cacheDir        string
	fifo            string
	assetID, pageID string
	lines           chan string
	all             []string
	ctx             context.Context
	inheritedHTTP   string // the addresses the parent bound and handed over
	inheritedHTTPS  string
	exited          chan struct{} // closed once the child is reaped
	exitErr         error
}

func startSlowOpenChild(t *testing.T, mode string) *slowOpen {
	t.Helper()
	dd := t.TempDir()
	c := &slowOpen{cacheDir: filepath.Join(dd, assetCacheDirName), lines: make(chan string, 256)}
	// One asset entry and one page object, as a running edge leaves them.
	s, err := assetcache.Open(assetcache.Config{Dir: c.cacheDir, Budget: 1 << 20, FS: roomyFS})
	if err != nil {
		t.Fatal(err)
	}
	asset := assetcache.Key{Account: "abc", App: "shop", Gen: "g1", Host: "shop.example.com", Path: "/assets/app.js"}
	page := assetcache.Key{Account: "abc", App: "shop", Gen: assetcache.PageGenPrefix + "1-x", Host: "shop.example.com", Path: "/"}
	for _, k := range []assetcache.Key{asset, page} {
		f, err := s.Reserve(k, 2)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("ok")); err != nil {
			t.Fatal(err)
		}
		if err := f.Commit(assetcache.Meta{Header: http.Header{}, Lifetime: time.Hour, Expires: time.Now().Add(time.Hour)}, false); err != nil {
			t.Fatal(err)
		}
	}
	c.assetID, c.pageID = asset.ID(), page.ID()
	c.fifo = filepath.Join(c.cacheDir, strings.Repeat("f", 64)+".meta")
	if err := syscall.Mkfifo(c.fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	c.ctx = ctx
	c.cmd = exec.CommandContext(ctx, exe, "-test.run=^TestEdgeServesWhileTheCachesOpen$")
	c.cmd.Dir = dd
	// The child's scratch is this test's (H6): it exits without its own
	// cleanup, and this directory goes with the test whatever the child did.
	childTmp := filepath.Join(dd, "tmp")
	if err := os.Mkdir(childTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	c.cmd.Env = []string{"HOME=" + dd, "TMPDIR=" + childTmp, "CARLOS_DATA_DIR=" + dd, slowOpenChild + "=" + mode}
	if mode == "inherited" {
		var files []*os.File
		files, c.inheritedHTTP, c.inheritedHTTPS = inheritedListenerFiles(t)
		c.cmd.ExtraFiles = files
		c.cmd.Env = append(c.cmd.Env, "LISTEN_FDS=2", "LISTEN_FDNAMES=http:https")
	}
	stderr, err := c.cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c.exited = make(chan struct{})
	t.Cleanup(func() {
		_ = c.cmd.Process.Kill()
		for range c.lines {
		}
		<-c.exited
	})
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
		close(c.lines)
		c.exitErr = c.cmd.Wait()
		close(c.exited)
	}()
	bound := regexp.MustCompile(`edge: listeners: http (127\.0\.0\.1:\d+) `)
	line := c.waitFor(t, "edge: listeners: http ")
	m := bound.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("unexpected listeners line %q", line)
	}
	c.addr = m[1]
	return c
}

// inheritedListenerFiles binds the http and https listeners as systemd
// would hand them over, and returns their files and addresses.
func inheritedListenerFiles(t *testing.T) (files []*os.File, httpAddr, httpsAddr string) {
	t.Helper()
	for i := range 2 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		f, err := ln.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		ln.Close()
		t.Cleanup(func() { f.Close() })
		files = append(files, f)
		if i == 0 {
			httpAddr = ln.Addr().String()
		} else {
			httpsAddr = ln.Addr().String()
		}
	}
	return files, httpAddr, httpsAddr
}

// waitFor reads the child's log until a line contains want, and returns it.
func (c *slowOpen) waitFor(t *testing.T, want string) string {
	t.Helper()
	for _, l := range c.all {
		if strings.Contains(l, want) {
			return l
		}
	}
	for {
		select {
		case l, ok := <-c.lines:
			if !ok {
				t.Fatalf("the child ended before logging %q:\n%s", want, c.log())
			}
			c.all = append(c.all, l)
			if strings.Contains(l, want) {
				return l
			}
		case <-c.ctx.Done():
			t.Fatalf("no %q from the child:\n%s", want, c.log())
		}
	}
}

// saw reports whether a line read so far contains want, after taking in
// every line already written.
func (c *slowOpen) saw(want string) bool {
	for {
		select {
		case l, ok := <-c.lines:
			if ok {
				c.all = append(c.all, l)
				continue
			}
		default:
		}
		break
	}
	for _, l := range c.all {
		if strings.Contains(l, want) {
			return true
		}
	}
	return false
}

func (c *slowOpen) log() string { return strings.Join(c.all, "\n") }

// openFIFO opens the FIFO .meta for writing, which returns only once the
// child's Open has it open for reading.
func (c *slowOpen) openFIFO(t *testing.T) *os.File {
	t.Helper()
	type result struct {
		f   *os.File
		err error
	}
	got := make(chan result, 1)
	go func() {
		f, err := os.OpenFile(c.fifo, os.O_WRONLY, 0)
		got <- result{f, err}
	}()
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.f
	case <-c.ctx.Done():
		t.Fatalf("the child's asset store open never reached its scan:\n%s", c.log())
		return nil
	}
}

// releaseFIFO lets the child's open finish.
func (c *slowOpen) releaseFIFO(t *testing.T) {
	t.Helper()
	f := c.openFIFO(t)
	if _, err := f.Write([]byte("not a meta")); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// wantServed asks the child's edge for a page and wants any HTTP answer.
func (c *slowOpen) wantServed(t *testing.T, when string) {
	t.Helper()
	// Any answer is served, :80's redirect to https included.
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + c.addr + "/")
	if err != nil {
		t.Fatalf("the edge did not serve %s: %v\n%s", when, err, c.log())
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

// waitExit reads the child's log to its end and wants a clean exit within
// the edge's 10 s drain bound.
func (c *slowOpen) waitExit(t *testing.T) {
	t.Helper()
	timeout := time.After(15 * time.Second)
	for {
		select {
		case l, ok := <-c.lines:
			if ok {
				c.all = append(c.all, l)
				continue
			}
			<-c.exited
			if c.exitErr != nil {
				t.Fatalf("the child exited with %v:\n%s", c.exitErr, c.log())
			}
			return
		case <-timeout:
			t.Fatalf("the edge did not shut down within its bound:\n%s", c.log())
		}
	}
}

// stop sends SIGTERM and wants the child gone within its bound.
func (c *slowOpen) stop(t *testing.T) {
	t.Helper()
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	c.waitExit(t)
}

// H1, and the window while pageindex.Open runs (Fable M3): on the real
// edge with a real LRU and an instance that holds an opt-in mark on disk,
// every request reaches the app from the moment the ready hook ran until
// well after the index is published: before the edge serves, while the
// asset store opens, between the asset handoff and the page index's open
// and publication, and after it (the mark now read).
func TestOpeningPageCacheKeepsAMarkedInstanceOffTheLRU(t *testing.T) {
	const host = "marked.example.com"
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "public, max-age=600")
		io.WriteString(w, "page")
	}))
	t.Cleanup(srv.Close)
	app := srv.Listener.Addr().String()
	reg := openReg(t, registry.Route{Host: host, Kind: "instance", Addr: app, Status: "ready", Account: "abc", App: "shop"})
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableCache(edge.NewCache(edge.DefaultCacheMaxEntries, edge.DefaultCacheMaxBodyBytes))
	data := t.TempDir()
	markInstance(t, filepath.Join(data, pageCacheDirName), pageindex.Scope{Account: "abc", App: "shop", Instance: host})

	w := catchingWorld(t)
	p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	gate, entered := make(chan struct{}), make(chan struct{})
	assetIn, assetOut := make(chan struct{}), make(chan struct{})
	target := &heldServingEdge{Edge: e, assetIn: assetIn, assetOut: assetOut}
	done := armEdgeCaches(t.Context(), bothCachesEnv, data, gatedFS{entered: entered, gate: gate, fs: roomyFS}, p, imageHelper{}, target)

	var want int64
	twice := func(when string) {
		t.Helper()
		for range 2 {
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/p", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: answer %d", when, rec.Code)
			}
			want++
		}
		if n := hits.Load(); n != want {
			t.Fatalf("%s: the app saw %d of %d requests: the LRU answered an instance", when, n, want)
		}
	}
	twice("before the edge serves")
	target.serve()
	<-entered
	twice("while the asset store opens")
	close(gate)
	<-assetIn
	twice("between the asset handoff and the page index's publication")
	close(assetOut)
	<-done
	twice("after the page index published, the mark read")
}

// heldServingEdge is the real edge, with the serving notification held
// for the test and the asset handoff held open until assetOut closes.
type heldServingEdge struct {
	*edge.Edge
	onServing []func()
	assetIn   chan struct{}
	assetOut  chan struct{}
}

func (h *heldServingEdge) OnServing(fn func()) { h.onServing = append(h.onServing, fn) }

func (h *heldServingEdge) serve() {
	for _, fn := range h.onServing {
		go fn()
	}
}

func (h *heldServingEdge) EnableAssetCache(s *assetcache.Store, local edge.LocalAssets) {
	h.Edge.EnableAssetCache(s, local)
	close(h.assetIn)
	<-h.assetOut
}

// markInstance writes s's opt-in mark into markDir, as an earlier process
// left it.
func markInstance(t *testing.T, markDir string, s pageindex.Scope) {
	t.Helper()
	store, err := assetcache.Open(assetcache.Config{Dir: t.TempDir(), Budget: 1 << 20, FS: roomyFS})
	if err != nil {
		t.Fatal(err)
	}
	x, err := pageindex.Open(pageindex.Config{Store: store, MarkDir: markDir})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := x.MarkOptInFor(x.Begin(s, "inputs")); !ok || err != nil {
		t.Fatalf("mark: %v %v", ok, err)
	}
	if !x.OptedIn(s) {
		t.Fatalf("%v not opted in", s)
	}
}

// H9: a request that reaches the edge through the tunnel (the handler
// tunnelLoop serves, fleetChannelHandler over the edge) during the opening
// window, with the rest of the ready hook held (the edge never served),
// skips the LRU for an opted-in instance: both requests reach the app.
func TestTunnelRequestWhileThePageCacheOpensSkipsTheLRU(t *testing.T) {
	for _, channel := range []string{"fleet-a/box-1", "static"} {
		t.Run(channel, func(t *testing.T) {
			const host = "tunneled.example.com"
			var hits atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Cache-Control", "public, max-age=600")
				io.WriteString(w, "page")
			}))
			t.Cleanup(srv.Close)
			reg := openReg(t, registry.Route{Host: host, Kind: "instance", Addr: srv.Listener.Addr().String(), Status: "ready", Account: "abc", App: "shop"})
			e, err := edge.New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			e.EnableCache(edge.NewCache(edge.DefaultCacheMaxEntries, edge.DefaultCacheMaxBodyBytes))
			data := t.TempDir()
			markInstance(t, filepath.Join(data, pageCacheDirName), pageindex.Scope{Account: "abc", App: "shop", Instance: host})
			w := catchingWorld(t)
			p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
			// The hook's first two statements (TestReadyHookArmsTheCachesBeforeAnyHandler);
			// the edge does not serve, so the opens never start.
			armEdgeCaches(t.Context(), bothCachesEnv, data, roomyFS, p, imageHelper{}, &heldServingEdge{Edge: e})
			handler := fleetChannelHandler(channel, e)
			for i := range 2 {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/p", nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("tunneled answer %d: %d %q", i, rec.Code, rec.Body.String())
				}
			}
			if n := hits.Load(); n != 2 {
				t.Fatalf("the app saw %d of 2 tunneled requests: the LRU answered an opted-in instance", n)
			}
		})
	}
}

// Astra r3 Critical: a configured asset store that fails to open (Statfs,
// Open) leaves the opt-in marks unread, so the opening state stays: after
// the cache work has finished, an opted-in instance's two requests both
// reach the app, for the life of the process.
func TestAssetStoreFailureKeepsAMarkedInstanceOffTheLRU(t *testing.T) {
	for _, tc := range []struct {
		name string
		fs   assetcache.FS
		prep func(t *testing.T, data string)
	}{
		{"statfs", spaceFS{err: assetcache.ErrUnsupported}, func(*testing.T, string) {}},
		{"open", roomyFS, func(t *testing.T, data string) {
			// A file where the cache directory goes: Open cannot create it.
			if err := os.WriteFile(filepath.Join(data, assetCacheDirName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const host = "failed-store.example.com"
			var hits atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Cache-Control", "public, max-age=600")
				io.WriteString(w, "page")
			}))
			t.Cleanup(srv.Close)
			reg := openReg(t, registry.Route{Host: host, Kind: "instance", Addr: srv.Listener.Addr().String(), Status: "ready", Account: "abc", App: "shop"})
			e, err := edge.New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			e.EnableCache(edge.NewCache(edge.DefaultCacheMaxEntries, edge.DefaultCacheMaxBodyBytes))
			data := t.TempDir()
			markInstance(t, filepath.Join(data, pageCacheDirName), pageindex.Scope{Account: "abc", App: "shop", Instance: host})
			tc.prep(t, data)
			w := catchingWorld(t)
			p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
			target := &heldServingEdge{Edge: e}
			done := armEdgeCaches(t.Context(), bothCachesEnv, data, tc.fs, p, imageHelper{}, target)
			target.serve()
			<-done // the cache work has finished: the store did not open
			if p.active() != nil {
				t.Fatal("a store that failed to open publishes")
			}
			for i := range 2 {
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/p", nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("answer %d: %d", i, rec.Code)
				}
			}
			if n := hits.Load(); n != 2 {
				t.Fatalf("the app saw %d of 2 requests after the asset store failed: the LRU answered an opted-in instance", n)
			}
		})
	}
}
