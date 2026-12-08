package inferencebox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/ops"
	"github.com/carlosframework/platform/internal/release"
)

// Task 4's approved text (docs/superpowers/notes/inference-box-copy.md),
// verbatim; approved_inference_box_copy_test.go pins every one.
const (
	// UsageInference is `carlos inference`'s usage (usage.inference): plan
	// 4's customer and operator verbs above plan 3's three (preflight F1).
	UsageInference = `usage: carlos inference <command>

  enable -app <app>
      give an app a key to call models; it arrives as CARLOS_INFERENCE in
      the app's config
  disable -app <app>
      retire the app's key and remove CARLOS_INFERENCE from its config
  status [-app <app>]
      show the account's balance and apps, or one app's key and routes
  models
      list the models your account can call, with prices per million tokens
  credit -account <sqid> -amount <n> [-currency <c>] [-note <text>]
      operator: add credit to an account and wait for the gateway to apply
      it
  credit wait <id>
      operator: wait again for the gateway to apply a saved credit
  alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n>
      -max-tokens-cap <n> [-reasoning -efforts <list> -reasoning-in-cap]
      operator: set a model name and its vendor model
  price set -alias <a> (-currency <c> | -vendor) -input <n> -output <n>
      [-cached-input <n>]
      operator: set an alias's price per million tokens, or its vendor cost
  authority recover [-confirm]
      operator: after a console restore or move, retire every app key and
      publish again; without -confirm, show the plan only
  restore confirm [-accept <fingerprint>]
      show what a new or restored database holds; with -accept, let the
      gateway serve it (as root, on the gateway box)
  serve
      run the gateway; carlos-inference.service runs this, not you
  replicate [-flush]
      run the gateway's replicator; carlos-inference-litestream.service
      runs this, and -flush as its stop step, not you

enable, disable, status and models also take -account <sqid|name> and
-json. credit, alias, price and authority need a system operator
(CARLOS_SYSTEM_OPERATORS).`

	msgServeLabelEmpty   = "waiting for this box's label; the gateway starts when the label is set"
	msgServeLabelInvalid = "waiting for a valid box label: %s is not one"
	msgServePending      = "restore pending (%s): the gateway serves nothing until root runs carlos inference restore confirm on this box"
	msgServeVendor       = "vendor %s: %s"
	msgServeRecover      = "recovery at start failed: %s; the unit will restart and try again"
)

const (
	// KeyWatchEvery is how often serve checks the vendor key file for a
	// rotation (relay.WatchMasters' poll).
	KeyWatchEvery = 5 * time.Second

	// The gateway's HTTP server: a slow header is cut, an idle keep-alive
	// closed. No read or write timeout: a stream runs up to MaxStream, and
	// plan 1 bounds each downstream write itself.
	httpReadHeaderTimeout = 10 * time.Second
	httpIdleTimeout       = 120 * time.Second

	// shutdownGrace bounds the HTTP and control servers' shutdown once
	// Drain has returned (preflight F1): Drain takes up to DrainBudget
	// (34 s) of the unit's 35 s, so what follows must be short. Both run
	// at once.
	shutdownGrace = 500 * time.Millisecond

	// The box label's backoff (R12): 1 s, doubling, at most 30 s.
	labelWaitFirst = time.Second
	labelWaitMax   = 30 * time.Second
)

// Gateway is plan 1's *inference.Server as serve drives it.
type Gateway interface {
	Handler() http.Handler
	Recover(ctx context.Context) error
	RunSweeper(ctx context.Context)
	Drain(ctx context.Context)
	authority.Cutter // CutWhere: the reader's Run takes the gateway (R3)
	RestoreGate
}

// AuthorityReader is plan 2's *authority.Reader as serve drives it.
type AuthorityReader interface {
	inference.Authority
	Run(ctx context.Context, cut authority.Cutter)
}

// ServeDeps are Serve's seams. DefaultServeDeps fills them for the box.
type ServeDeps struct {
	Getenv func(string) string
	Euid   int
	Now    func() time.Time     // nil is time.Now
	Logf   func(string, ...any) // nil is log.Printf

	OpenStore   func(ctx context.Context, path string, opt store.OpenOptions) (*store.Store, error)
	DeployStore func(ctx context.Context) (release.Store, error)
	BoxLabel    func() string
	NewVendor   func(vendor.HTTPConfig) (vendor.Vendor, error)
	NewGateway  func(inference.Config) (Gateway, error)
	NewReader   func(authority.ReaderConfig) (AuthorityReader, error)
	Ensure      func(ctx context.Context, env Env) (string, error)
	Listen      func(network, addr string) (net.Listener, error)

	// KeyTick drives the key file's watch; nil never rechecks.
	KeyTick <-chan time.Time
	// DrainBudget is the SIGTERM drain's ctx timeout, inference.DrainBudget
	// (R21, preflight F1); zero is inference.DrainBudget.
	DrainBudget time.Duration

	// Test seams; "" or nil is production's.
	keyPath, dbPath, controlSocket string
	labelWait                      func(ctx context.Context, d time.Duration) error
	onControl                      func(*Control)
}

// DefaultServeDeps is ServeDeps for the gateway box: the process
// environment and euid, plan 1's store, adapters and server, plan 2's
// reader, EnsureDatabase over the deployment store, and net.Listen.
// deployStore is host.OpenDeployStore and boxLabel host.BoxLabel (the
// root package passes them; this package does not import internal/host).
// The deployment store is opened once and shared by Ensure, the evidence
// and the reader. KeyTick is the caller's.
func DefaultServeDeps(deployStore func(context.Context) (release.Store, error), boxLabel func() string) ServeDeps {
	ds := onceStore(deployStore)
	return ServeDeps{
		Getenv:      os.Getenv,
		Euid:        os.Geteuid(),
		Now:         time.Now,
		Logf:        log.Printf,
		OpenStore:   store.Open,
		DeployStore: ds,
		BoxLabel:    boxLabel,
		NewVendor: func(c vendor.HTTPConfig) (vendor.Vendor, error) {
			v, err := vendor.NewHTTP(c)
			if err != nil {
				return nil, err
			}
			return v, nil
		},
		NewGateway: func(c inference.Config) (Gateway, error) {
			s, err := inference.NewServer(c)
			if err != nil {
				return nil, err
			}
			return s, nil
		},
		NewReader: func(c authority.ReaderConfig) (AuthorityReader, error) {
			r, err := authority.NewReader(c)
			if err != nil {
				return nil, err
			}
			return r, nil
		},
		Ensure: func(ctx context.Context, env Env) (string, error) {
			st, err := ds(ctx)
			if err != nil {
				return "", fmt.Errorf("inference box: deployment store: %w", err)
			}
			return EnsureDatabase(ctx, EnsureDeps{
				List:    st.List,
				Run:     RunCommand,
				Check:   ops.CheckRestoredDB,
				Remove:  os.Remove,
				TempDir: os.TempDir(), // the unit's PrivateTmp
			}, env)
		},
		Listen:      net.Listen,
		DrainBudget: inference.DrainBudget,
	}
}

// onceStore opens the deployment store at the first call that succeeds
// and returns that store from then on.
func onceStore(open func(context.Context) (release.Store, error)) func(context.Context) (release.Store, error) {
	var (
		mu sync.Mutex
		st release.Store
	)
	return func(ctx context.Context) (release.Store, error) {
		mu.Lock()
		defer mu.Unlock()
		if st != nil {
			return st, nil
		}
		s, err := open(ctx)
		if err != nil {
			return nil, err
		}
		st = s
		return st, nil
	}
}

// RunCommand runs argv and returns its combined output: litestream's
// restores (Ensure and the replicator's -flush).
func RunCommand(ctx context.Context, argv []string) ([]byte, error) {
	return exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
}

func (d *ServeDeps) fill() {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logf == nil {
		d.Logf = log.Printf
	}
	if d.DrainBudget <= 0 {
		d.DrainBudget = inference.DrainBudget
	}
	if d.keyPath == "" {
		d.keyPath = KeyPath
	}
	if d.dbPath == "" {
		d.dbPath = DBPath
	}
	if d.controlSocket == "" {
		d.controlSocket = ControlSocket
	}
	if d.labelWait == nil {
		d.labelWait = sleepCtx
	}
}

// Serve is `carlos inference serve`, carlos-inference.service's
// ExecStart. In order:
//
//  1. ReadEnv (refuses euid 0 and a box that is not a platform box);
//  2. the vendor key file, and one adapter per vendor from its base_url,
//     key getter and caps (R4, R11);
//  3. the box label, waited for with backoff and logged while it waits,
//     never empty or invalid (R12); ctx ending meanwhile returns nil with
//     nothing started;
//  4. the deployment store, then EnsureDatabase: it restores from the
//     replica, or reports a new database, or finds the file present;
//  5. plan 1's store, opened NewIsPending (R2, R13); if it is pending,
//     the restore evidence is captured now, before the reader or recovery
//     can write anything, and the pending line is logged;
//  6. the reader (the store is its State, the label its box) and the
//     gateway (the reader its Authority, the label its BoxLabel; F3);
//  7. Recover; its error returns the approved line, and the unit restarts;
//  8. the reader's Run with the gateway as its cutter (R3), the sweeper
//     and the key watch, on a background ctx that the signal does not end;
//  9. the control socket at ControlSocket (always, so a confirm on a
//     confirmed database says so) and HTTP at ListenAddr, loopback only.
//
// When ctx ends (SIGTERM), or a server fails: Drain under a ctx of
// DrainBudget from that moment while HTTP and the control socket keep
// serving (grant GET and DELETE work while draining) and the store stays
// open (R21, preflight F1). Only after Drain returns are both servers shut
// down, bounded by shutdownGrace; then the background goroutines end and
// are joined, and the store closes last. Drain is never abandoned: plan 1
// bounds it within DrainBudget, and the unit's TimeoutStopSec=35 is the
// backstop. Serve returns nil after a signal, or the server's error.
func Serve(ctx context.Context, d ServeDeps) error {
	d.fill()
	env, err := ReadEnv(d.Getenv, d.Euid)
	if err != nil {
		return err
	}
	kf, err := LoadKeyFile(d.keyPath)
	if err != nil {
		return err
	}
	vendors := map[string]vendor.Vendor{}
	for _, n := range kf.Names() {
		v, err := d.NewVendor(vendor.HTTPConfig{BaseURL: kf.BaseURL(n), Key: kf.Key(n), Caps: kf.Caps(n)})
		if err != nil {
			return refusef(err, msgServeVendor, n, err)
		}
		vendors[n] = v
	}
	label, ok := waitForLabel(ctx, d)
	if !ok {
		return nil
	}
	ds, err := d.DeployStore(ctx)
	if err != nil {
		return fmt.Errorf("inference box: deployment store: %w", err)
	}
	reason, err := d.Ensure(ctx, env)
	if err != nil {
		return err
	}
	if reason == "" {
		reason = ReasonChanged // the file was here: a restart, or a hand copy
	}
	st, err := d.OpenStore(ctx, d.dbPath, store.OpenOptions{NewIsPending: true})
	if err != nil {
		return err
	}
	g := &gateway{d: d, env: env, keys: kf, vendors: vendors, label: label,
		bucket: &deployBucket{st: ds}, reason: reason, st: st}
	err = g.run(ctx)
	if cerr := st.Close(); cerr != nil {
		d.Logf("inference box: close %s: %v", d.dbPath, cerr)
		if err == nil {
			err = fmt.Errorf("inference box: close %s: %w", d.dbPath, cerr)
		}
	}
	return err
}

// waitForLabel is R12: BoxLabel until it is non-empty and valid, with a
// doubling wait between tries, logging the approved line whenever the
// label read changes. false means ctx ended first.
func waitForLabel(ctx context.Context, d ServeDeps) (string, bool) {
	wait := labelWaitFirst
	logged, last := false, ""
	for {
		l := d.BoxLabel()
		if l != "" && authority.ValidBoxLabel(l) {
			return l, true
		}
		if !logged || l != last {
			if l == "" {
				d.Logf(msgServeLabelEmpty)
			} else {
				d.Logf(msgServeLabelInvalid, shown(l))
			}
			logged, last = true, l
		}
		if d.labelWait(ctx, wait) != nil || ctx.Err() != nil {
			return "", false
		}
		wait = min(2*wait, labelWaitMax)
	}
}

// sleepCtx waits d, or until ctx ends (its error).
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// gateway is one Serve run from the open store on; Serve closes the store
// after run returns.
type gateway struct {
	d       ServeDeps
	env     Env
	keys    *KeyFile
	vendors map[string]vendor.Vendor
	label   string
	bucket  *deployBucket
	reason  string
	st      *store.Store
}

// run is Serve's steps 5 to 9 and the shutdown. Everything it starts has
// ended when it returns, so the store can close.
func (g *gateway) run(ctx context.Context) error {
	d := g.d
	pending, err := g.st.RestorePending(ctx)
	if err != nil {
		return fmt.Errorf("inference box: %w", err)
	}
	var ev *Evidence
	if pending {
		ev, err = CaptureEvidence(ctx, g.st, g.bucket, g.env.Pub, g.label, g.reason, d.Now())
		if err != nil {
			return err
		}
		d.Logf(msgServePending, g.reason)
	}
	reader, err := d.NewReader(authority.ReaderConfig{Store: g.bucket, Pub: g.env.Pub,
		BoxLabel: g.label, State: g.st, Now: d.Now, Logf: d.Logf})
	if err != nil {
		return fmt.Errorf("inference box: %w", err)
	}
	gw, err := d.NewGateway(inference.Config{Authority: reader, Store: g.st, Vendors: g.vendors,
		Now: d.Now, BoxLabel: g.label, Logf: d.Logf})
	if err != nil {
		return fmt.Errorf("inference box: %w", err)
	}
	if err := gw.Recover(ctx); err != nil {
		if ctx.Err() != nil {
			return nil // stopped during recovery; the next start recovers
		}
		return refusef(err, msgServeRecover, err)
	}

	// The background work outlives the signal: the reader keeps the lease
	// and the sweeper settles while Drain runs (F1).
	bg, stopBg := context.WithCancel(context.Background())
	var bgWG sync.WaitGroup
	for _, f := range []func(){
		func() { reader.Run(bg, gw) },
		func() { gw.RunSweeper(bg) },
		func() { g.keys.Watch(bg, d.KeyTick, d.Logf) },
	} {
		bgWG.Add(1)
		go func() { defer bgWG.Done(); f() }()
	}
	err = g.serve(ctx, gw, ev)
	stopBg()
	bgWG.Wait()
	return err
}

// serve listens, serves until ctx ends or a server fails, drains, and
// shuts both servers down. It returns once neither server runs.
func (g *gateway) serve(ctx context.Context, gw Gateway, ev *Evidence) error {
	d := g.d
	cln, err := d.Listen("unix", d.controlSocket)
	if err != nil {
		return fmt.Errorf("inference box: control socket: %w", err)
	}
	hln, err := d.Listen("tcp", ListenAddr)
	if err != nil {
		cln.Close()
		return fmt.Errorf("inference box: listen: %w", err)
	}

	dbPath := d.dbPath
	ctl := NewControl(ev, gw, func(c context.Context) (bool, error) { return Confirmed(c, dbPath) },
		filepath.Dir(d.controlSocket), d.Now)
	ctl.grace = shutdownGrace
	if d.onControl != nil {
		d.onControl(ctl)
	}
	ctlCtx, stopCtl := context.WithCancel(context.Background())
	defer stopCtl()
	ctlDone := make(chan error, 1)
	go func() { ctlDone <- ctl.Serve(ctlCtx, cln) }()

	srv := &http.Server{
		Handler:           gw.Handler(),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
	httpDone := make(chan error, 1)
	go func() { httpDone <- srv.Serve(hln) }()

	var failed error
	ctlEnded, httpEnded := false, false
	select {
	case <-ctx.Done():
	case err := <-ctlDone:
		ctlEnded = true
		if err == nil {
			err = errors.New("stopped")
		}
		failed = fmt.Errorf("inference box: control socket: %w", err)
	case err := <-httpDone:
		httpEnded = true
		failed = fmt.Errorf("inference box: http: %w", err)
	}
	if failed != nil {
		d.Logf("%v; draining", failed)
	}

	// R21: Drain gets its whole budget from now, and both servers and the
	// store stay up until it returns.
	dctx, cancel := context.WithTimeout(context.Background(), d.DrainBudget)
	gw.Drain(dctx)
	cancel()

	var down sync.WaitGroup
	down.Add(1)
	go func() {
		defer down.Done()
		sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		if srv.Shutdown(sctx) != nil {
			srv.Close()
		}
		if !httpEnded {
			<-httpDone
		}
	}()
	stopCtl()
	if !ctlEnded {
		<-ctlDone
	}
	down.Wait()
	return failed
}

// deployBucket is plan 2's authority.Bucket over the deployment store
// (R1), and the evidence's Getter. Every read is bounded at
// authority.MaxWireBytes (preflight F7) and every call takes ctx.
type deployBucket struct{ st release.Store }

var (
	_ authority.Bucket = (*deployBucket)(nil)
	_ Getter           = (*deployBucket)(nil)
)

// NewBucket adapts the deployment store to plan 2's Bucket (R1).
// GetIfChanged goes through release.ConditionalGetter; a store without
// it, or one answering errors.ErrUnsupported (a prefix store over a raw
// store), is read whole and its ETag compared. A body over
// authority.MaxWireBytes is refused. A lost Put (release.ErrCASConflict)
// wraps authority.ErrConflict.
func NewBucket(st release.Store) authority.Bucket { return &deployBucket{st: st} }

func (b *deployBucket) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	if cg, ok := b.st.(release.ConditionalGetter); ok {
		body, tag, changed, err := cg.GetIfChanged(ctx, key, etag)
		if !errors.Is(err, errors.ErrUnsupported) {
			if err != nil {
				return nil, "", false, err
			}
			if changed && len(body) > authority.MaxWireBytes {
				return nil, "", false, tooLarge(key)
			}
			return body, tag, changed, nil
		}
	}
	body, tag, err := b.Get(ctx, key)
	if err != nil {
		return nil, "", false, err
	}
	if etag != "" && tag == etag {
		return nil, etag, false, nil
	}
	return body, tag, true, nil
}

// Get reads key whole, streaming where the store can (release.OpenObject)
// and reading at most MaxWireBytes+1 bytes of it.
func (b *deployBucket) Get(ctx context.Context, key string) ([]byte, string, error) {
	rc, tag, err := release.OpenObject(ctx, b.st, key)
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, authority.MaxWireBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("inference box: bucket: read %s: %w", key, err)
	}
	if len(body) > authority.MaxWireBytes {
		return nil, "", tooLarge(key)
	}
	return body, tag, nil
}

func (b *deployBucket) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	tag, err := b.st.Put(ctx, key, body, ifMatch)
	if errors.Is(err, release.ErrCASConflict) {
		return "", fmt.Errorf("%w: %w", authority.ErrConflict, err)
	}
	return tag, err
}

func tooLarge(key string) error {
	return fmt.Errorf("inference box: bucket: %s is over %d bytes", key, authority.MaxWireBytes)
}
