package inferencebox

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
	"github.com/carlosframework/platform/internal/release"
)

// callLog is the order serve's seams were called in, across goroutines.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *callLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, s)
}

func (l *callLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

// before fails the test unless a's first call precedes b's.
func (l *callLog) before(t *testing.T, a, b string) {
	t.Helper()
	calls := l.list()
	ia, ib := slices.Index(calls, a), slices.Index(calls, b)
	if ia < 0 || ib < 0 || ia >= ib {
		t.Errorf("want %s before %s; calls %v", a, b, calls)
	}
}

func (l *callLog) has(s string) bool { return slices.Contains(l.list(), s) }

// snapshot is every line logged so far.
func (r *logRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.all)
}

// controlStatusCode is GET /restore's status over dial, 0 when it fails;
// safe off the test goroutine.
func controlStatusCode(dial func(context.Context) (net.Conn, error)) int {
	client := &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true,
	}}
	resp, err := client.Get("http://inference-control" + controlStatusPath)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

// recordingStore is the deployment store, recording each key read into
// the call log as get:<key>. It streams (release.Opener) and reads
// conditionally, as the real stores do.
type recordingStore struct {
	release.Store
	log *callLog
}

func (s *recordingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.log.add("get:" + key)
	return s.Store.Get(ctx, key)
}

func (s *recordingStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	s.log.add("get:" + key)
	return release.OpenObject(ctx, s.Store, key)
}

func (s *recordingStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	s.log.add("get:" + key)
	return s.Store.(release.ConditionalGetter).GetIfChanged(ctx, key, etag)
}

// storeOpen reports whether st still answers: Serve closes it last.
func storeOpen(st *store.Store) bool {
	_, err := st.RestorePending(context.Background())
	return err == nil
}

// fakeGateway stands in for *inference.Server.
type fakeGateway struct {
	log        *callLog
	st         func() *store.Store
	recoverErr error
	drain      func(ctx context.Context)
	ready      chan struct{}
	sweepCtx   chan context.Context // RunSweeper's ctx, once
}

func (g *fakeGateway) Handler() http.Handler {
	g.log.add("handler")
	close(g.ready)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s", r.Method, r.URL.Path)
	})
}

func (g *fakeGateway) Recover(context.Context) error { g.log.add("recover"); return g.recoverErr }

func (g *fakeGateway) RunSweeper(ctx context.Context) {
	g.log.add("sweeper")
	g.sweepCtx <- ctx
	<-ctx.Done()
	if !storeOpen(g.st()) {
		g.log.add("store closed under the sweeper")
	}
	g.log.add("sweeper-end")
}

func (g *fakeGateway) Drain(ctx context.Context) {
	g.log.add("drain")
	if g.drain != nil {
		g.drain(ctx)
	}
	g.log.add("drain-end")
}

func (g *fakeGateway) CutWhere(string, func(inference.Parent) bool) int { return 0 }
func (g *fakeGateway) RestorePending() bool                             { return true }
func (g *fakeGateway) ConfirmRestore(context.Context) error             { return nil }

// fakeReader stands in for *authority.Reader; serve never asks it as an
// Authority (the fake gateway does not), so the embedded nil is never
// called.
type fakeReader struct {
	inference.Authority
	log    *callLog
	st     func() *store.Store
	cut    authority.Cutter
	runCtx chan context.Context // Run's ctx, once
}

func (r *fakeReader) Run(ctx context.Context, cut authority.Cutter) {
	r.log.add("run")
	r.cut = cut
	r.runCtx <- ctx
	<-ctx.Done()
	if !storeOpen(r.st()) {
		r.log.add("store closed under the reader")
	}
	r.log.add("run-end")
}

// serveFixture is one Serve with fakes for plan 1's server and plan 2's
// reader, plan 1's real store in a temp dir, and a DirStore as the
// deployment store.
type serveFixture struct {
	t      *testing.T
	log    *callLog
	logs   *logRecorder
	priv   ed25519.PrivateKey
	deploy *recordingStore
	keyDir string
	db     string
	sock   string

	labels       []string
	labelWaits   []time.Duration
	onLabelWait  func(n int)
	ensureReason string
	ensureErr    error
	vendorErr    error

	mu         sync.Mutex
	st         *store.Store
	openOpt    store.OpenOptions
	vendorCfgs []vendor.HTTPConfig
	readerCfg  authority.ReaderConfig
	gwCfg      inference.Config
	listens    []string
	httpAddr   string
	httpLn     *closeRecorder
	ctl        *Control

	gw     *fakeGateway
	reader *fakeReader
}

// closeRecorder logs its listener's Close into the call log.
type closeRecorder struct {
	net.Listener
	log  *callLog
	once sync.Once
}

func (c *closeRecorder) Close() error {
	c.once.Do(func() { c.log.add("http-closed") })
	return c.Listener.Close()
}

func newServeFixture(t *testing.T) *serveFixture {
	t.Helper()
	rootOwned(t)
	f := &serveFixture{t: t, log: &callLog{}, logs: &logRecorder{},
		priv:   ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)), // testPub's
		keyDir: t.TempDir(), db: filepath.Join(t.TempDir(), "inference.db"),
		sock: filepath.Join(socketDir(t), "control.sock"), labels: []string{"box-a1"},
		ensureReason: ReasonNew}
	f.deploy = &recordingStore{Store: release.NewDirStore(t.TempDir()), log: f.log}
	writeFile(t, f.keyPath(), doc(t, "https://a.example/v1", "sk-test", &fullCaps), 0o640)
	f.gw = &fakeGateway{log: f.log, st: f.store, ready: make(chan struct{}), sweepCtx: make(chan context.Context, 1)}
	f.reader = &fakeReader{log: f.log, st: f.store, runCtx: make(chan context.Context, 1)}
	return f
}

func (f *serveFixture) keyPath() string { return filepath.Join(f.keyDir, "vendor-key") }

func (f *serveFixture) store() *store.Store {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

func (f *serveFixture) deps() ServeDeps {
	_, pub := testPub(f.t)
	env := map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "dep-bucket", "CARLOS_RELEASE_PUBKEY": pub}
	label := 0
	return ServeDeps{
		Getenv: envOf(env),
		Euid:   1000,
		Now:    func() time.Time { return evidenceNow },
		Logf:   f.logs.logf,
		OpenStore: func(ctx context.Context, path string, opt store.OpenOptions) (*store.Store, error) {
			f.log.add("open")
			st, err := store.Open(ctx, path, opt)
			f.mu.Lock()
			f.st, f.openOpt = st, opt
			f.mu.Unlock()
			return st, err
		},
		DeployStore: func(context.Context) (release.Store, error) { f.log.add("deploy"); return f.deploy, nil },
		BoxLabel: func() string {
			f.log.add("label")
			l := f.labels[min(label, len(f.labels)-1)]
			label++
			return l
		},
		NewVendor: func(c vendor.HTTPConfig) (vendor.Vendor, error) {
			f.log.add("vendor:" + c.BaseURL)
			f.mu.Lock()
			f.vendorCfgs = append(f.vendorCfgs, c)
			f.mu.Unlock()
			if f.vendorErr != nil {
				return nil, f.vendorErr
			}
			return vendor.NewHTTP(c)
		},
		NewGateway: func(c inference.Config) (Gateway, error) {
			f.log.add("gateway")
			f.mu.Lock()
			f.gwCfg = c
			f.mu.Unlock()
			return f.gw, nil
		},
		NewReader: func(c authority.ReaderConfig) (AuthorityReader, error) {
			f.log.add("reader")
			f.mu.Lock()
			f.readerCfg = c
			f.mu.Unlock()
			return f.reader, nil
		},
		Ensure: func(context.Context, Env) (string, error) {
			f.log.add("ensure")
			return f.ensureReason, f.ensureErr
		},
		Listen: func(network, addr string) (net.Listener, error) {
			f.log.add("listen:" + network)
			f.mu.Lock()
			defer f.mu.Unlock()
			f.listens = append(f.listens, network+" "+addr)
			if network != "tcp" {
				return net.Listen(network, addr)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0") // the test's stand-in for ListenAddr
			if err != nil {
				return nil, err
			}
			f.httpAddr = ln.Addr().String()
			f.httpLn = &closeRecorder{Listener: ln, log: f.log}
			return f.httpLn, nil
		},
		DrainBudget:   inference.DrainBudget,
		keyPath:       f.keyPath(),
		dbPath:        f.db,
		controlSocket: f.sock,
		labelWait: func(ctx context.Context, d time.Duration) error {
			f.mu.Lock()
			f.labelWaits = append(f.labelWaits, d)
			n := len(f.labelWaits)
			f.mu.Unlock()
			if f.onLabelWait != nil {
				f.onLabelWait(n)
			}
			return ctx.Err()
		},
		onControl: func(c *Control) {
			c.peerUID = asUID(0)
			f.mu.Lock()
			f.ctl = c
			f.mu.Unlock()
		},
	}
}

// start runs Serve until the test cancels it; done carries its result.
func (f *serveFixture) start(d ServeDeps) (cancel func(), done chan error) {
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() { done <- Serve(ctx, d) }()
	f.t.Cleanup(cancel)
	return cancel, done
}

// serving starts Serve and waits until it serves HTTP.
func (f *serveFixture) serving() (cancel func(), done chan error) {
	f.t.Helper()
	cancel, done = f.start(f.deps())
	select {
	case <-f.gw.ready:
	case err := <-done:
		f.t.Fatalf("Serve returned before serving: %v", err)
	}
	return cancel, done
}

// stop cancels Serve and requires nil.
func (f *serveFixture) stop(cancel func(), done chan error) {
	f.t.Helper()
	cancel()
	if err := <-done; err != nil {
		f.t.Fatalf("Serve: %v", err)
	}
}

func (f *serveFixture) dialControl(ctx context.Context) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", f.sock)
}

func TestServeOrder(t *testing.T) {
	f := newServeFixture(t)
	cancel, done := f.serving()
	f.stop(cancel, done)

	for _, p := range [][2]string{
		{"vendor:https://a.example/v1", "label"},
		{"label", "deploy"},
		{"deploy", "ensure"},
		{"ensure", "open"},
		{"open", "get:" + authority.Key}, // the evidence
		{"get:" + authority.HeartbeatKey("box-a1"), "reader"},
		{"reader", "gateway"},
		{"gateway", "recover"},
		{"recover", "run"},
		{"recover", "sweeper"},
		{"recover", "listen:unix"},
		{"listen:unix", "listen:tcp"},
		{"listen:tcp", "handler"},
		{"handler", "drain"},
		{"drain-end", "http-closed"},
		{"drain-end", "run-end"},
		{"drain-end", "sweeper-end"},
	} {
		f.log.before(t, p[0], p[1])
	}
	for _, bad := range []string{"store closed under the reader", "store closed under the sweeper"} {
		if f.log.has(bad) {
			t.Error(bad)
		}
	}
	if f.reader.cut != Gateway(f.gw) {
		t.Errorf("reader.Run's cutter is %v, want the gateway", f.reader.cut)
	}
	if storeOpen(f.store()) {
		t.Error("the store is still open after Serve returned")
	}
}

func TestServeWaitsForBoxLabel(t *testing.T) {
	f := newServeFixture(t)
	f.labels = []string{"", "bad label!", "box-a1"}
	if _, err := f.deploy.Store.Put(context.Background(), authority.Key,
		signObject(t, f.priv, "box-old", evidenceNow), ""); err != nil {
		t.Fatal(err)
	}
	cancel, done := f.serving()
	defer f.stop(cancel, done)

	if got, want := f.logs.snapshot()[:2], []string{msgServeLabelEmpty, fmt.Sprintf(msgServeLabelInvalid, "bad label!")}; !reflect.DeepEqual(got, want) {
		t.Errorf("label lines %q, want %q", got, want)
	}
	if want := []time.Duration{time.Second, 2 * time.Second}; !reflect.DeepEqual(f.labelWaits, want) {
		t.Errorf("waits %v, want %v", f.labelWaits, want)
	}
	if calls := f.log.list(); slices.Index(calls, "deploy") != 4 || slices.Index(calls, "label") != 1 {
		t.Errorf("nothing but the label before it resolves: %v", calls)
	}
	f.mu.Lock()
	ev, rc, gc := f.ctl.ev, f.readerCfg, f.gwCfg
	f.mu.Unlock()
	if ev == nil || ev.BoxLabel != "box-a1" || ev.Object == nil || ev.Object.GatewayBox != "box-old" {
		t.Fatalf("evidence %+v", ev)
	}
	if rc.BoxLabel != "box-a1" || gc.BoxLabel != "box-a1" {
		t.Errorf("reader label %q, gateway label %q, want box-a1 (F3)", rc.BoxLabel, gc.BoxLabel)
	}
	if st, ok := rc.State.(*store.Store); !ok || st != f.store() {
		t.Errorf("ReaderConfig.State is %T, want the opened store (F3)", rc.State)
	}
	if gc.Store != f.store() || gc.Authority != AuthorityReader(f.reader) {
		t.Errorf("gateway config: store %p authority %v", gc.Store, gc.Authority)
	}
	if b, ok := rc.Store.(*deployBucket); !ok || b.st != release.Store(f.deploy) || !bytes.Equal(rc.Pub, f.priv.Public().(ed25519.PublicKey)) {
		t.Errorf("reader bucket %T, pub %x", rc.Store, rc.Pub)
	}
	var keys []string
	for _, c := range f.log.list() {
		if k, ok := strings.CutPrefix(c, "get:"); ok {
			keys = append(keys, k)
		}
	}
	if want := []string{authority.Key, authority.HeartbeatKey("box-old"), authority.HeartbeatKey("box-a1")}; !reflect.DeepEqual(keys, want) {
		t.Errorf("keys read %v, want %v", keys, want)
	}

	t.Run("cancelled while waiting", func(t *testing.T) {
		f := newServeFixture(t)
		f.labels = []string{""}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.onLabelWait = func(n int) {
			if n == 3 {
				cancel()
			}
		}
		if err := Serve(ctx, f.deps()); err != nil {
			t.Fatalf("Serve = %v, want nil", err)
		}
		for _, c := range f.log.list() {
			if c != "label" && !strings.HasPrefix(c, "vendor:") {
				t.Errorf("started %s while waiting for the label", c)
			}
		}
		if got := f.logs.snapshot(); !reflect.DeepEqual(got, []string{msgServeLabelEmpty}) {
			t.Errorf("lines %q, want one label_empty", got)
		}
	})
}

func TestServeBuildsAdaptersWithKeyFileCaps(t *testing.T) {
	alpha := wire.Caps{DeveloperRole: true, PromptCacheKey: true,
		ReasoningEcho: []string{"reasoning_content"}, MaxTokensField: "max_completion_tokens"}
	beta := wire.Caps{PromptCacheRetention: true, StoreFalse: true,
		ReasoningEcho: []string{"reasoning", "reasoning_text"}, MaxTokensField: "max_tokens"}
	body := fmt.Sprintf(`{"v":1,"vendors":{
		"alpha":{"base_url":"https://alpha.example/v1","key":"sk-alpha","caps":%s},
		"beta":{"base_url":"http://127.0.0.1:9/v1","key":"sk-beta","caps":%s}}}`, capsJSON(t, alpha), capsJSON(t, beta))
	want := map[string]struct {
		url, key string
		caps     wire.Caps
	}{"alpha": {"https://alpha.example/v1", "sk-alpha", alpha}, "beta": {"http://127.0.0.1:9/v1", "sk-beta", beta}}

	f := newServeFixture(t)
	writeFile(t, f.keyPath(), body, 0o640)
	cancel, done := f.serving()
	f.stop(cancel, done)

	if len(f.vendorCfgs) != 2 || len(f.gwCfg.Vendors) != 2 {
		t.Fatalf("%d adapters built, %d given to the gateway", len(f.vendorCfgs), len(f.gwCfg.Vendors))
	}
	for i, name := range []string{"alpha", "beta"} {
		c, w := f.vendorCfgs[i], want[name]
		if c.BaseURL != w.url || c.Key == nil || c.Key() != w.key {
			t.Errorf("%s: base_url %q", name, c.BaseURL)
		}
		if !reflect.DeepEqual(c.Caps, w.caps) {
			t.Errorf("%s: HTTPConfig.Caps %+v, want %+v", name, c.Caps, w.caps)
		}
		if got := f.gwCfg.Vendors[name].Caps(); !reflect.DeepEqual(got, w.caps) {
			t.Errorf("%s: the gateway's adapter caps %+v, want %+v", name, got, w.caps)
		}
	}

	t.Run("an adapter refused", func(t *testing.T) {
		f := newServeFixture(t)
		cause := errors.New("inference vendor: no key source")
		f.vendorErr = cause
		err := Serve(context.Background(), f.deps())
		if err == nil || err.Error() != fmt.Sprintf(msgServeVendor, "openai", cause) || !errors.Is(err, cause) {
			t.Fatalf("Serve = %v", err)
		}
		if f.log.has("label") {
			t.Error("read the label after a refused adapter")
		}
	})
}

func TestServePendsAnUnconfirmedDatabase(t *testing.T) {
	status := func(t *testing.T, f *serveFixture) controlReply {
		t.Helper()
		code, r := call(t, f.dialControl, http.MethodGet, controlStatusPath, "")
		if code != http.StatusOK || r.Pending == nil {
			t.Fatalf("GET /restore: %d %+v", code, r)
		}
		return r
	}
	t.Run("new database", func(t *testing.T) {
		f := newServeFixture(t)
		cancel, done := f.serving()
		defer f.stop(cancel, done)
		if !f.openOpt.NewIsPending {
			t.Error("opened without NewIsPending")
		}
		if !slices.Contains(f.logs.snapshot(), fmt.Sprintf(msgServePending, ReasonNew)) {
			t.Errorf("no pending line in %q", f.logs.snapshot())
		}
		if r := status(t, f); !*r.Pending || r.Evidence == nil || r.Evidence.Reason != ReasonNew {
			t.Errorf("status %+v", r)
		}
	})
	t.Run("restarted while pending", func(t *testing.T) {
		f := newServeFixture(t)
		closeStore(t, openStore(t, f.db))
		f.ensureReason = ""
		cancel, done := f.serving()
		defer f.stop(cancel, done)
		if !slices.Contains(f.logs.snapshot(), fmt.Sprintf(msgServePending, ReasonChanged)) {
			t.Errorf("no pending line in %q", f.logs.snapshot())
		}
		if r := status(t, f); !*r.Pending || r.Evidence == nil || r.Evidence.Reason != ReasonChanged {
			t.Errorf("status %+v", r)
		}
	})
	t.Run("confirmed", func(t *testing.T) {
		f := newServeFixture(t)
		st := openStore(t, f.db)
		if err := st.ConfirmRestore(context.Background()); err != nil {
			t.Fatal(err)
		}
		closeStore(t, st)
		f.ensureReason = ""
		cancel, done := f.serving()
		defer f.stop(cancel, done)
		for _, l := range f.logs.snapshot() {
			if strings.HasPrefix(l, "restore pending") {
				t.Errorf("pending line for a confirmed database: %q", l)
			}
		}
		if f.ctl.ev != nil || f.log.has("get:"+authority.Key) {
			t.Error("evidence captured for a confirmed database")
		}
		if r := status(t, f); *r.Pending || r.Evidence != nil {
			t.Errorf("status %+v", r)
		}
	})
}

func TestServeDrainBounded(t *testing.T) {
	f := newServeFixture(t)
	type seen struct {
		deadline   time.Time
		ok         bool
		ctxErr     error
		del, get   string
		storeOpen  bool
		ctlAnswers bool
		bgLive     bool
	}
	var during seen
	release := make(chan struct{})
	drained := make(chan struct{})
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	f.gw.drain = func(ctx context.Context) {
		during.deadline, during.ok = ctx.Deadline()
		during.ctxErr = ctx.Err()
		// HTTP still serves while Drain runs: grant DELETE and GET (D5).
		for _, m := range []string{http.MethodDelete, http.MethodGet} {
			req, _ := http.NewRequest(m, "http://"+f.httpAddr+"/carlos/v1/grants/g1", nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("%s during drain: %v", m, err)
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if m == http.MethodDelete {
				during.del = string(b)
			} else {
				during.get = string(b)
			}
		}
		during.storeOpen = storeOpen(f.store())
		// The reader and the sweeper run on, past the signal (F1).
		runCtx, sweepCtx := <-f.reader.runCtx, <-f.gw.sweepCtx
		during.bgLive = runCtx.Err() == nil && sweepCtx.Err() == nil
		during.ctlAnswers = controlStatusCode(f.dialControl) == http.StatusOK
		close(drained)
		<-release
	}
	cancel, done := f.serving()
	t0 := time.Now()
	cancel()
	<-drained
	t1 := time.Now()
	select {
	case err := <-done:
		t.Fatalf("Serve returned while Drain ran: %v", err)
	default:
	}
	if f.log.has("http-closed") {
		t.Error("HTTP shut down before Drain returned")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}

	budget := inference.DrainBudget
	if !during.ok || during.deadline.Before(t0.Add(budget)) || during.deadline.After(t1.Add(budget)) {
		t.Errorf("Drain's deadline %v (set %v), want DrainBudget after the signal, in [%v, %v]",
			during.deadline, during.ok, t0.Add(budget), t1.Add(budget))
	}
	if during.ctxErr != nil {
		t.Errorf("Drain's ctx had already ended: %v", during.ctxErr)
	}
	if during.del != "DELETE /carlos/v1/grants/g1" || during.get != "GET /carlos/v1/grants/g1" {
		t.Errorf("grant calls during drain answered %q, %q", during.del, during.get)
	}
	if !during.storeOpen {
		t.Error("the store was closed while Drain ran")
	}
	if !during.ctlAnswers {
		t.Error("the control socket stopped before Drain returned")
	}
	if !during.bgLive {
		t.Error("the reader or the sweeper was stopped before Drain returned")
	}
	f.log.before(t, "drain-end", "http-closed")
	if storeOpen(f.store()) {
		t.Error("the store is still open after Serve returned")
	}
	if _, err := net.Dial("tcp", f.httpAddr); err == nil {
		t.Error("HTTP still listens after Serve returned")
	}
	if _, err := os.Stat(f.sock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("control socket left behind: %v", err)
	}
}

func TestServeListensOnLoopbackOnly(t *testing.T) {
	f := newServeFixture(t)
	cancel, done := f.serving()
	f.stop(cancel, done)
	want := []string{"unix " + f.sock, "tcp " + ListenAddr}
	if !reflect.DeepEqual(f.listens, want) {
		t.Fatalf("listens %q, want %q", f.listens, want)
	}
	host, _, err := net.SplitHostPort(ListenAddr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		t.Errorf("ListenAddr %q is not a loopback address", ListenAddr)
	}
}

func TestServeRefusesWithoutKeyFile(t *testing.T) {
	f := newServeFixture(t)
	if err := os.Remove(f.keyPath()); err != nil {
		t.Fatal(err)
	}
	err := Serve(context.Background(), f.deps())
	if err == nil || err.Error() != fmt.Sprintf(msgKeyMissing, f.keyPath()) {
		t.Fatalf("Serve = %v", err)
	}
	if calls := f.log.list(); len(calls) != 0 {
		t.Errorf("started %v without a key file", calls)
	}
}

func TestServeRecoverErrorReturns(t *testing.T) {
	f := newServeFixture(t)
	cause := errors.New("inference: recover: disk I/O error")
	f.gw.recoverErr = cause
	err := Serve(context.Background(), f.deps())
	if err == nil || err.Error() != fmt.Sprintf(msgServeRecover, cause) || !errors.Is(err, cause) {
		t.Fatalf("Serve = %v", err)
	}
	for _, c := range []string{"run", "sweeper", "listen:unix", "listen:tcp"} {
		if f.log.has(c) {
			t.Errorf("%s after a failed recovery", c)
		}
	}
	if storeOpen(f.store()) {
		t.Error("the store is still open after Serve returned")
	}
}

// getOnly is a release.Store with no conditional or streaming read, and
// ctxs records that every call carried the caller's ctx.
type getOnly struct {
	objects map[string][]byte
	etags   map[string]string
	put     error
	ctxs    []context.Context
}

func (s *getOnly) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.ctxs = append(s.ctxs, ctx)
	b, ok := s.objects[key]
	if !ok {
		return nil, "", fmt.Errorf("%s: %w", key, os.ErrNotExist)
	}
	return b, s.etags[key], nil
}

func (s *getOnly) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.ctxs = append(s.ctxs, ctx)
	return "e-new", s.put
}

func (s *getOnly) List(context.Context, string) ([]string, error)     { return nil, nil }
func (s *getOnly) ListDirs(context.Context, string) ([]string, error) { return nil, nil }
func (s *getOnly) Delete(context.Context, string) error               { return nil }

// endless streams more than any bounded read takes, counting what is read.
type endless struct {
	release.Store
	read int
}

func (e *endless) Open(context.Context, string) (io.ReadCloser, string, error) {
	return io.NopCloser(e), "e1", nil
}

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	e.read += len(p)
	return len(p), nil
}

type ctxKey struct{}

func TestBucketAdapter(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey{}, "caller")

	t.Run("dir store", func(t *testing.T) {
		b := NewBucket(release.NewDirStore(t.TempDir()))
		if _, _, _, err := b.GetIfChanged(ctx, "k", ""); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("absent: %v", err)
		}
		tag, err := b.Put(ctx, "k", []byte("one"), "")
		if err != nil {
			t.Fatal(err)
		}
		if body, got, changed, err := b.GetIfChanged(ctx, "k", ""); err != nil || !changed || string(body) != "one" || got != tag {
			t.Errorf("read: %q %q %v %v", body, got, changed, err)
		}
		if body, got, changed, err := b.GetIfChanged(ctx, "k", tag); err != nil || changed || body != nil || got != tag {
			t.Errorf("same etag: %q %q %v %v", body, got, changed, err)
		}
		if _, err := b.Put(ctx, "k", []byte("two"), ""); !errors.Is(err, authority.ErrConflict) || !errors.Is(err, release.ErrCASConflict) {
			t.Errorf("create over an object: %v", err)
		}
		if _, err := b.Put(ctx, "k", []byte("two"), "stale"); !errors.Is(err, authority.ErrConflict) {
			t.Errorf("stale etag: %v", err)
		}
		if _, err := b.Put(ctx, "k", []byte("two"), tag); err != nil {
			t.Errorf("current etag: %v", err)
		}
	})

	raw := &getOnly{objects: map[string][]byte{"k": []byte("body")}, etags: map[string]string{"k": "e1"}}
	for _, c := range []struct {
		name string
		st   release.Store
	}{
		{"no GetIfChanged", raw},
		{"a prefix store over it", release.NewPrefixStore(&getOnly{objects: map[string][]byte{"p/k": []byte("body")},
			etags: map[string]string{"p/k": "e1"}}, "p/")},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := NewBucket(c.st)
			if body, tag, changed, err := b.GetIfChanged(ctx, "k", ""); err != nil || !changed || string(body) != "body" || tag != "e1" {
				t.Errorf("plain read: %q %q %v %v", body, tag, changed, err)
			}
			if body, tag, changed, err := b.GetIfChanged(ctx, "k", "e1"); err != nil || changed || body != nil || tag != "e1" {
				t.Errorf("equal etag: %q %q %v %v", body, tag, changed, err)
			}
			if body, _, changed, err := b.GetIfChanged(ctx, "k", "e0"); err != nil || !changed || string(body) != "body" {
				t.Errorf("other etag: %q %v %v", body, changed, err)
			}
		})
	}

	t.Run("lost put", func(t *testing.T) {
		s := &getOnly{put: fmt.Errorf("put k: %w", release.ErrCASConflict)}
		if _, err := NewBucket(s).Put(ctx, "k", nil, "e1"); !errors.Is(err, authority.ErrConflict) {
			t.Errorf("Put = %v, want ErrConflict", err)
		}
		other := errors.New("network")
		s.put = other
		if _, err := NewBucket(s).Put(ctx, "k", nil, "e1"); !errors.Is(err, other) || errors.Is(err, authority.ErrConflict) {
			t.Errorf("Put = %v, want the store's own error", err)
		}
	})

	t.Run("ctx on every call", func(t *testing.T) {
		s := &getOnly{objects: map[string][]byte{"k": []byte("b")}}
		b := NewBucket(s)
		b.GetIfChanged(ctx, "k", "")
		b.Put(ctx, "k", nil, "")
		if len(s.ctxs) != 2 {
			t.Fatalf("%d calls", len(s.ctxs))
		}
		for _, c := range s.ctxs {
			if c.Value(ctxKey{}) != "caller" {
				t.Error("a store call without the caller's ctx")
			}
		}
	})

	t.Run("over MaxWireBytes", func(t *testing.T) {
		e := &endless{Store: &getOnly{}}
		if _, _, _, err := NewBucket(e).GetIfChanged(ctx, "k", ""); err == nil {
			t.Error("an endless object was accepted")
		}
		if e.read > authority.MaxWireBytes+1+64<<10 {
			t.Errorf("read %d bytes, want about MaxWireBytes+1", e.read)
		}
		big := make([]byte, authority.MaxWireBytes+1)
		dir := release.NewDirStore(t.TempDir())
		if _, err := dir.Put(ctx, "k", big, ""); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := NewBucket(dir).GetIfChanged(ctx, "k", ""); err == nil {
			t.Error("an object over MaxWireBytes was accepted through GetIfChanged")
		}
		if _, err := dir.Put(ctx, "small", big[:authority.MaxWireBytes], ""); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := NewBucket(dir).GetIfChanged(ctx, "small", ""); err != nil {
			t.Errorf("an object of exactly MaxWireBytes: %v", err)
		}
	})
}

func TestDefaultServeDeps(t *testing.T) {
	opens := 0
	d := DefaultServeDeps(func(context.Context) (release.Store, error) {
		opens++
		if opens == 1 {
			return nil, errors.New("not yet")
		}
		return &getOnly{}, nil
	}, func() string { return "box-a1" })
	if d.DrainBudget != inference.DrainBudget {
		t.Errorf("DrainBudget %v, want inference.DrainBudget", d.DrainBudget)
	}
	if d.OpenStore == nil || d.NewVendor == nil || d.NewGateway == nil || d.NewReader == nil || d.Ensure == nil || d.Listen == nil {
		t.Fatal("a production seam is nil")
	}
	ctx := context.Background()
	if _, err := d.DeployStore(ctx); err == nil {
		t.Fatal("the first open's error was not returned")
	}
	a, _ := d.DeployStore(ctx)
	b, _ := d.DeployStore(ctx)
	if a == nil || a != b || opens != 2 {
		t.Errorf("deployment store opened %d times", opens)
	}
	if _, err := d.NewGateway(inference.Config{}); err == nil {
		t.Error("NewGateway accepted a config with no authority")
	}
	if _, err := d.NewReader(authority.ReaderConfig{}); err == nil {
		t.Error("NewReader accepted an empty config")
	}
}
