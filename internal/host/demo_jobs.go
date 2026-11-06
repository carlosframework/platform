package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/net/websocket"
)

// demoRootBuilder is implemented by Task 6 on the existing peer-vetted root
// control socket. Build readiness does not gate retirement delivery.
// Readiness must verify the toolchain manifest, nested isolation and root's
// persistent slot budget. An agent-local semaphore cannot supply that proof.
type demoRootBuilder interface {
	DemoBuildReadiness(context.Context) (demobuild.WorkerReady, error)
	BuildDemo(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error)
}

type demoWorker struct {
	movedError     string
	claimMu        sync.Mutex
	claimActivator demoClaimActivator
	claimFreeze    func(context.Context, demo.Descriptor, string) error
	claimSnapshot  func(context.Context, democlaim.Work, registry.Route) (demoClaimSnapshot, error)
	serving        demoServingState
	trafficGate    *sync.RWMutex
	traffic        *demoTrafficStore
	stopTraffic    func(context.Context, demo.TrafficIdentity) error
	reg            *registry.Registry
	data           release.Store
	dataPrefix     string
	purge          func(context.Context, instancectl.DemoPurgeRequest) error
	acknowledge    func(context.Context, []byte) error
	complete       func(context.Context, []byte) error
	cfg            demo.Config
	pub            ed25519.PublicKey
	box, base      string
	ready          demobuild.WorkerReady
	readyMu        sync.RWMutex
	readiness      func(context.Context) (demobuild.WorkerReady, error)
	retirements    map[string]demoRetirementRetry
	store          release.Store
	credentials    func() (string, string, bool)
	http           *http.Client
	build          func(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error)
	pickup         func(context.Context, demobuild.Job) ([]byte, error)
	notify         func()
}

func startDemoWorker(ctx context.Context, reg *registry.Registry, data release.Store, dataPrefix string, traffic *demoTrafficStore, stopTraffic func(context.Context, demo.TrafficIdentity) error, installed func(*demoWorker)) {
	if os.Getenv("CARLOS_DEMO_BUILD_WORKER") != "1" {
		return
	}
	cfg, err := demo.LoadConfig(os.Getenv)
	boxCfg, boxErr := demo.BoxConfig(os.Getenv)
	if err != nil || boxErr != nil || !boxCfg.BoxMode() || !cfg.BuildWorker || hostwrite.Enabled(os.Getenv) {
		log.Printf("agent: demo worker: box configuration refused")
		return
	}
	identity, err := resolveFleetIdentity(os.Getenv)
	if err != nil || identity.Fleet != cfg.Fleet {
		log.Printf("agent: demo worker: fleet identity refused")
		return
	}
	root, ok := any(instancectl.NewClient(controlsock.Path)).(demoRootBuilder)
	if !ok {
		log.Printf("agent: demo worker: root build backend unavailable")
		return
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Printf("agent: demo worker: release key unavailable")
		return
	}
	// Even a bucket-backed fleet worker uses the existing read-only door.
	store, err := openFleetDoorStore(os.Getenv, identity)
	if err != nil {
		log.Printf("agent: demo worker: store door unavailable")
		return
	}
	base, err := demoConsoleOrigin(os.Getenv)
	if err != nil {
		log.Printf("agent: demo worker: console origin unavailable")
		return
	}
	w := &demoWorker{traffic: traffic, stopTraffic: stopTraffic, reg: reg, data: data, dataPrefix: dataPrefix, purge: instancectl.NewClient(controlsock.Path).PurgeDemo, cfg: cfg, pub: pub, box: identity.Label, base: base, store: store, credentials: fleetCredential(os.Getenv), build: root.BuildDemo, notify: func() { backstopFullDue.Store(true) }}
	w.http = &http.Client{Timeout: demobuild.ResultGrace, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	w.claimFreeze = instancectl.NewClient(controlsock.Path).FreezeDemo
	w.readiness = root.DemoBuildReadiness
	w.pickup = w.pickupHTTP
	w.acknowledge = w.acknowledgeDemoHTTP
	w.complete = func(ctx context.Context, b []byte) error { return w.acknowledgeDemoPhaseHTTP(ctx, b, true) }
	recovery, stopRecovery := context.WithTimeout(ctx, 30*time.Second)
	err = w.restoreDemoClaimHolds(recovery)
	stopRecovery()
	if err != nil {
		log.Printf("agent: DEMO-CLAIM-WORK: %v", err)
	}
	installed(w)
	go func() {
		var delay time.Duration
		for {
			err := w.Connect(ctx)
			if ctx.Err() != nil {
				return
			} else if err != nil {
				log.Printf("agent: demo stream: %v", err)
			}
			delay = w.demoReconnectDelay(delay)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

func (w *demoWorker) validate(wire []byte) (demobuild.Job, error) {
	j, err := demobuild.VerifyJob(w.pub, wire, time.Now())
	if err != nil {
		return j, err
	}
	d := demo.Descriptor{ID: j.DemoID, Host: j.Host, Lifetime: j.Lifetime, ExpiresAt: j.Deadline.Unix()}
	if w.cfg.ValidateBinding(d, j.Account, j.App, j.Host, j.Lifetime, j.Fleet) != nil || j.Box != w.box || j.BundleSHA256 != w.buildReady().BundleSHA256 {
		return j, demobuild.ErrJob
	}
	return j, nil
}

// Accept must win the console pickup before reading source or entering root.
// Root independently checks the returned grant and owns restart-safe slots.
func (w *demoWorker) Accept(ctx context.Context, signedJob []byte) error {
	if !w.buildReady().Valid() {
		return demobuild.ErrBuild
	}
	j, err := w.validate(signedJob)
	if err != nil {
		return err
	}
	if !w.demoJobAllowed(j, time.Now()) {
		return demobuild.ErrJob
	}
	wire, err := w.pickup(ctx, j)
	if err != nil {
		return err
	}
	picked, err := w.validate(wire)
	if err != nil {
		return err
	}
	expected := j
	expected.Deadline = picked.Deadline
	if picked != expected || time.Until(picked.Deadline) > demobuild.BuildWindow+demobuild.ClockSkew {
		return demobuild.ErrJob
	}
	buildCtx, cancel := context.WithDeadline(ctx, minDemoDeadline(picked.Deadline))
	defer cancel()
	if !w.demoJobAllowed(j, time.Now()) {
		return demobuild.ErrJob
	}
	src, err := w.readSource(buildCtx, j)
	var out demobuild.BuildOutput
	if err == nil {
		out, err = w.build(buildCtx, wire, bytes.NewReader(src.Archive))
	}

	if err != nil {
		out.Binary = nil
		if len(out.Diagnostics) == 0 {
			out.Diagnostics = []demobuild.Diagnostic{{Message: "DEMO-BUILD"}}
		}
	}
	if len(out.Binary) > demobuild.BinaryMaxBytes {
		return demobuild.ErrJob
	}
	sum := sha256.Sum256(out.Binary)
	result := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySHA256: hex.EncodeToString(sum[:]), BinarySize: int64(len(out.Binary)), Diagnostics: out.Diagnostics, DiagnosticsTruncated: out.DiagnosticsTruncated}
	uploadCtx, uploadCancel := context.WithDeadline(ctx, picked.Deadline.Add(demobuild.ResultGrace))
	defer uploadCancel()
	return w.uploadResult(uploadCtx, picked, result, out.Binary)
}

func (w *demoWorker) headers() (http.Header, error) {
	name, token, ok := w.credentials()
	if !ok || name != w.cfg.Fleet+"/"+w.box {
		return nil, demobuild.ErrJob
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	h.Set("Carlos-Tunnel-Name", name)
	return h, nil
}
func (w *demoWorker) pickupHTTP(ctx context.Context, j demobuild.Job) ([]byte, error) {
	raw, _ := json.Marshal(struct {
		Attempt uint32 `json:"attempt"`
	}{j.Attempt})
	req, err := http.NewRequestWithContext(ctx, "POST", w.base+"/api/box/demo-builds/"+j.ID+"/pickup", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header, err = w.headers()
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := w.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, demobuild.ErrJob
	}
	raw, err = io.ReadAll(io.LimitReader(res.Body, demobuild.MaxJobWire+1))
	if len(raw) > demobuild.MaxJobWire {
		return nil, demobuild.ErrJob
	}
	return raw, err
}
func (w *demoWorker) uploadResult(ctx context.Context, j demobuild.Job, result demobuild.Result, binary []byte) error {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	p, err := mw.CreateFormField("metadata")
	if err != nil {
		return err
	}
	if err = json.NewEncoder(p).Encode(result); err != nil {
		return err
	}
	p, err = mw.CreateFormFile("binary", "app")
	if err != nil {
		return err
	}
	if _, err = p.Write(binary); err != nil {
		return err
	}
	if err = mw.Close(); err != nil {
		return err
	}
	for {
		req, err := http.NewRequestWithContext(ctx, "POST", w.base+"/api/box/demo-builds/"+j.ID+"/result", bytes.NewReader(body.Bytes()))
		if err != nil {
			return err
		}
		req.Header, err = w.headers()
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		res, err := w.http.Do(req)
		if err == nil {
			io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
			res.Body.Close()
			if res.StatusCode == 204 {
				return nil
			}
			if res.StatusCode < 500 {
				return demobuild.ErrJob
			}
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// drain retains at most the global queue bound and runs at most the declared
// local concurrency. This is scheduling only: root's semaphore is authoritative.
func (w *demoWorker) drain(ctx context.Context, in <-chan []byte) {
	limit := w.cfg.BuildConcurrency
	if limit < 1 || limit > 4 {
		return
	}
	slots := make(chan struct{}, limit)
	done := make(chan string, demobuild.QueueLimit)
	seen := map[string]bool{}
	type queued struct {
		id   string
		wire []byte
	}
	pending := []queued{}
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	defer func() { cancel(); wg.Wait() }()
	for {
		if len(pending) > 0 && len(slots) < cap(slots) {
			item := pending[0]
			pending = pending[1:]
			wire := item.wire
			j, err := w.validate(wire)
			if err != nil {
				delete(seen, item.id)
				continue
			}
			slots <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = w.Accept(ctx, wire)
				<-slots // Release before waking the scheduler.
				select {
				case done <- j.ID:
				case <-ctx.Done():
				}
			}()
			continue
		}
		select {
		case <-ctx.Done():
			return
		case id := <-done:
			delete(seen, id)
		case wire, ok := <-in:
			if !ok {
				return
			}
			j, err := w.validate(wire)
			if err != nil || seen[j.ID] || len(seen) >= demobuild.QueueLimit {
				continue
			}
			seen[j.ID] = true
			pending = append(pending, queued{j.ID, wire})
		}
	}
}

func (w *demoWorker) Connect(ctx context.Context) error {
	recoveryOK := true
	if w.reg != nil {
		recovery, stop := context.WithTimeout(ctx, 30*time.Second)
		recoveryOK = w.restoreDemoClaimHolds(recovery) == nil
		stop()
	}
	w.beginDemoServing()
	if !recoveryOK {
		w.closeDemoServing()
	}
	defer w.closeDemoServing()
	w.clearReady()
	defer w.clearReady()
	h, err := w.headers()
	if err != nil {
		return err
	}
	target := w.base + "/api/box/demo-builds"
	wsURL, err := interactive.WebSocketURL(target)
	if err != nil {
		return err
	}
	u, err := url.Parse(w.base)
	if err != nil {
		return err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	ws, err := interactive.DialFrame(dialCtx, wsURL, u.Scheme+"://"+u.Host, h, democlaim.MaxMovedWire*2)
	cancel()
	if err != nil {
		return err
	}
	defer ws.Close()
	ctx, cancel = context.WithCancel(ctx)
	defer cancel()

	type retirementDelivery struct {
		id   string
		wire []byte
	}
	var retirementMu sync.Mutex
	var retirements []retirementDelivery
	queuedRetirements := make(map[string]bool)
	retirementWake := make(chan struct{}, 1)
	queueRetirement := func(wire []byte) {
		receipt, err := demobuild.VerifyRetirement(w.pub, wire)
		if err != nil || receipt.Box != w.box || w.cfg.ValidateBinding(receipt.Demo, receipt.Account, receipt.App, receipt.Demo.Host, receipt.Demo.Lifetime, receipt.Fleet) != nil {
			return
		}
		if err := w.fenceDemoServing(ctx, demo.TrafficIdentity{ID: receipt.Demo.ID, Lifetime: receipt.Demo.Lifetime, Host: receipt.Demo.Host}); err != nil {
			return
		}
		retirementMu.Lock()
		if !queuedRetirements[receipt.Demo.ID] {
			queuedRetirements[receipt.Demo.ID] = true
			retirements = append(retirements, retirementDelivery{receipt.Demo.ID, wire})
		}
		retirementMu.Unlock()
		select {
		case retirementWake <- struct{}{}:
		default:
		}
	}
	retirementDone := make(chan struct{})
	go func() {
		defer close(retirementDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-retirementWake:
			}
			for ctx.Err() == nil {
				retirementMu.Lock()
				if len(retirements) == 0 {
					retirementMu.Unlock()
					break
				}
				delivery := retirements[0]
				retirements[0] = retirementDelivery{}
				retirements = retirements[1:]
				retirementMu.Unlock()
				w.deliverDemoRetirement(ctx, delivery.wire, time.Now())
				retirementMu.Lock()
				delete(queuedRetirements, delivery.id)
				retirementMu.Unlock()
			}
		}
	}()

	claims := make(chan []byte, demobuild.QueueLimit)
	claimDone := make(chan struct{})
	go func() {
		defer close(claimDone)
		for {
			select {
			case <-ctx.Done():
				return
			case wire := <-claims:
				_ = w.claimDemo(ctx, wire)
			}
		}
	}()
	in := make(chan []byte, demobuild.QueueLimit)
	done := make(chan struct{})
	go func() { defer close(done); w.drain(ctx, in) }()
	// Root readiness can take the full timeout. Keep its probe independent
	// of heartbeats so a broken builder cannot delay retirement delivery.
	readinessDone := make(chan struct{})
	go func() {
		defer close(readinessDone)
		if w.readiness == nil {
			return
		}
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			rctx, stop := context.WithTimeout(ctx, 10*time.Second)
			ready, err := w.readiness(rctx)
			stop()
			if err != nil || !ready.Valid() || ready.Slots != w.cfg.BuildConcurrency {
				ready = demobuild.WorkerReady{}
			}
			if !recoveryOK {
				ready.ClaimCapability = ""
			}
			w.readyMu.Lock()
			w.ready = ready
			w.readyMu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))

			if err := websocket.JSON.Send(ws, w.demoHeartbeat(time.Now())); err != nil {
				cancel()
				ws.Close()
				return
			}
			select {
			case <-ctx.Done():
				ws.Close()
				return
			case <-ticker.C:
			}
		}
	}()
	defer func() {
		cancel()
		w.closeDemoServing()
		ws.Close()
		<-done
		<-stopped
		<-readinessDone
		<-retirementDone
		<-claimDone
	}()
	for {
		_ = ws.SetReadDeadline(time.Now().Add(30 * time.Second))
		var raw []byte
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			return err
		}
		var msg demobuild.StreamMessage
		if demobuild.DecodeMessageLimit(raw, &msg, democlaim.MaxMovedWire*2) != nil {
			return errors.New("demo-build: malformed stream")
		}
		if len(msg.Moved) > 0 {
			if err := installDemoMoved(w.reg, w.pub, msg.Moved, time.Now()); err != nil {
				if message := err.Error(); message != w.movedError {
					log.Printf("agent: demo moved: %s", message)
					w.movedError = message
				}
			} else {
				w.movedError = ""
			}
		}
		if msg.Serving != nil {
			// Refusal closes serving, but retirement delivery must keep running.
			_ = w.applyDemoServing(*msg.Serving, time.Now())
		}
		if len(msg.Retirement) > 0 {
			// Keep one pending or running receipt per signed demo ID. Cleanup
			// cannot block the stream, and repeated delivery cannot fill its queue.
			queueRetirement(msg.Retirement)
		}
		if len(msg.Claim) > 0 {
			// Bounded, serial execution does not delay serving heartbeats or
			// retirement. The console replays work dropped by a full queue.
			select {
			case claims <- msg.Claim:
			default:
			}
		}
		if msg.Reconcile && w.notify != nil {
			w.notify()
		}
		if len(msg.Job) > 0 && w.demoControlInstalled() {
			select {
			case in <- msg.Job:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// readSource refuses a buffering Get fallback and bounds compressed bytes even
// if the object was replaced after the console's admission validation.
func (w *demoWorker) readSource(ctx context.Context, j demobuild.Job) (demobuild.Source, error) {
	var zero demobuild.Source
	source, _, err := release.OpenObjectStreaming(ctx, w.store, "apps/"+j.Account+"/"+j.App+"/demo-build-data/"+j.ID+"/source.tar.gz")
	if err != nil {
		return zero, err
	}
	defer source.Close()
	lock, err := demobuild.DefaultLock()
	if err != nil {
		return zero, err
	}
	src, _, err := demobuild.ValidateSource(source, lock)
	if err != nil {
		return zero, err
	}
	if src.SHA256 != j.SourceSHA256 {
		return zero, demobuild.ErrSource
	}
	return src, nil
}

// CARLOS_DEMO_CONSOLE_URL names the console origin in this box's root-owned
// host.env. It stays out of shared/region hostenv parameters. The reserved
// tunnel host serves registration and store reads, never console box doors.
func demoConsoleOrigin(getenv func(string) string) (string, error) {
	u, err := url.Parse(getenv("CARLOS_DEMO_CONSOLE_URL"))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", demobuild.ErrJob
	}
	tunnel, err := url.Parse(getenv("CARLOS_TUNNEL_URL"))
	if err == nil && strings.EqualFold(u.Hostname(), tunnel.Hostname()) {
		return "", demobuild.ErrJob
	}
	return u.Scheme + "://" + u.Host, nil
}

func minDemoDeadline(deadline time.Time) time.Time {
	if limit := time.Now().Add(demobuild.BuildWindow); limit.Before(deadline) {
		return limit
	}
	return deadline
}

func (w *demoWorker) buildReady() demobuild.WorkerReady {
	w.readyMu.RLock()
	defer w.readyMu.RUnlock()
	return w.ready
}

func (w *demoWorker) clearReady() {
	w.readyMu.Lock()
	w.ready = demobuild.WorkerReady{}
	w.readyMu.Unlock()
}
