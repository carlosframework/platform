package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// awsShapedStorage is the fake fleet store with AWS-shaped answers, so the
// box's own reply checks (managedboot.CheckReply) accept what the console
// delivers: a 24-character bucket suffix and AKIA key IDs.
type awsShapedStorage struct {
	*fleetstore.Fake
	mu    sync.Mutex
	toAWS map[string]string
	toFak map[string]string
}

func newAWSShapedStorage() *awsShapedStorage {
	return &awsShapedStorage{Fake: fleetstore.NewFake(), toAWS: map[string]string{}, toFak: map[string]string{}}
}
func (p *awsShapedStorage) EnsureFleetStorage(ctx context.Context, fleet, region string) (fleetstore.FleetStorage, error) {
	got, err := p.Fake.EnsureFleetStorage(ctx, fleet, region)
	if err != nil {
		return got, err
	}
	sum := sha256.Sum256([]byte(fleet))
	return fleetstore.FleetStorage{Bucket: "carlos-fleet-" + hex.EncodeToString(sum[:])[:24], Region: got.Region}, nil
}
func (p *awsShapedStorage) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	p.mu.Lock()
	keepFake := p.toFak[keep]
	var fakeDelivered []string
	for _, id := range delivered {
		fakeDelivered = append(fakeDelivered, p.toFak[id])
	}
	p.mu.Unlock()
	if keep != "" && keepFake == "" {
		keepFake = "unknown-" + keep
	}
	c, err := p.Fake.RotateFleetCredentials(ctx, fleet, keepFake, fakeDelivered)
	if err != nil {
		return c, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	id := fmt.Sprintf("AKIAEXAMPLE%09d", len(p.toAWS)+1)
	p.toAWS[c.ID], p.toFak[id] = id, c.ID
	return fleetstore.Credentials{ID: id, Secret: []byte(fmt.Sprintf("examplesecret%027d", len(p.toAWS)))}, nil
}

// DeleteAWSKey removes one delivered key, as an operator deleting it in IAM.
func (p *awsShapedStorage) DeleteAWSKey(fleet, id string) {
	p.mu.Lock()
	fake := p.toFak[id]
	p.mu.Unlock()
	p.Fake.DeleteKey(fleet, fake)
}

// launchSpecs records every Launch's frozen request.
type launchSpecs struct {
	*compute.Fake
	mu      sync.Mutex
	specs   []compute.LaunchSpec
	console func() (string, error)
	outputs atomic.Int32
	findErr atomic.Bool
}

func (l *launchSpecs) Launch(ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
	l.mu.Lock()
	l.specs = append(l.specs, spec)
	l.mu.Unlock()
	return l.Fake.Launch(ctx, spec)
}
func (l *launchSpecs) Find(ctx context.Context, region string, id compute.Identity) ([]compute.Instance, error) {
	if l.findErr.Load() {
		return nil, errors.New("describe failed")
	}
	return l.Fake.Find(ctx, region, id)
}
func (l *launchSpecs) ConsoleOutput(ctx context.Context, region, cloudID string) (string, error) {
	l.outputs.Add(1)
	if _, err := l.Fake.ConsoleOutput(ctx, region, cloudID); err != nil {
		return "", err
	}
	if l.console == nil {
		return "", nil
	}
	return l.console()
}

// oneBox is a console with the real doors, worker and probe bridge, a fake
// cloud, a fake fleet hub whose answers are the box's, and the box's own
// view of everything the console sent it.
type oneBox struct {
	t       *testing.T
	s       *Server
	cloud   *launchSpecs
	storage *awsShapedStorage
	hub     *fakeProbeHub
	now     time.Time

	in    managedboot.LaunchInput
	reply managedboot.EnrolReply
	key   managedboot.FleetKey
}

func newOneBox(t *testing.T) *oneBox {
	t.Helper()
	s := managedAPIFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	s.cfg.SecretsPub, _ = mustTestSecretsKey()
	storage := newAWSShapedStorage()
	s.cfg.ManagedStorage = storage
	cloud := &launchSpecs{Fake: s.cfg.ManagedCompute.(*compute.Fake)}
	s.cfg.ManagedCompute = cloud
	ctx := context.Background()
	if err := edge.MintMeshKey(ctx, s.cfg.Releases); err != nil {
		t.Fatal(err)
	}
	cur, _, err := edgeproof.LoadKeys(ctx, s.cfg.Releases)
	if err != nil || len(cur) == 0 {
		t.Fatal("mesh key", err)
	}
	h := &fakeProbeHub{t: t, key: cur}
	h.answer = func(req managedboot.ProbeRequest, w http.ResponseWriter) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	h.srv = httptest.NewServer(h)
	t.Cleanup(h.srv.Close)
	// The production bridge, built from the live server as NewServer does.
	p := managedExtraFor(s).(*managedProbeChecks)
	p.url = h.srv.URL + edge.FleetProbePath
	s.managedExtra = p
	g := &oneBox{t: t, s: s, cloud: cloud, storage: storage, hub: h, now: time.Now().UTC()}
	out := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 1)))
	if out.Operation == nil || out.Operation.State != "open" {
		t.Fatalf("create: %+v", out)
	}
	return g
}

func (g *oneBox) box() managedBox {
	g.t.Helper()
	bs := e2eBoxes(g.t, g.s)
	if len(bs) != 1 {
		g.t.Fatalf("boxes: %d", len(bs))
	}
	return bs[0]
}

// launch runs the first pass and decodes the launched user data the way
// the box's cloud-init does.
func (g *oneBox) launch(boot func(script string) []byte) {
	t := g.t
	t.Helper()
	e2ePass(t, g.s, g.now)
	b := g.box()
	if (b.State != "launching" && b.State != "booting") || b.CloudID == "" || b.Boot.IsZero() || len(g.cloud.specs) != 1 {
		t.Fatalf("launch: %s %v", b.State, len(g.cloud.specs))
	}
	in, err := managedboot.DecodeLaunchInput(boot(g.cloud.specs[0].UserData))
	if err != nil {
		t.Fatal("boot input:", err)
	}
	if in.Frozen != b.Boot || in.Fleet != b.Fleet || in.Label != b.Label || in.Op != b.OpID {
		t.Fatalf("frozen boot differs: %+v %+v", in, b.Boot)
	}
	g.in = in
}

// seedAndTrade fetches the seed with the one-time token, checks its digest
// as the script does, and trades the token once.
func (g *oneBox) seedAndTrade() {
	t := g.t
	t.Helper()
	w := seedHTTP(g.s, seedBody(g.in.Token), "192.0.2.10")
	sum := sha256.Sum256(w.Body.Bytes())
	if w.Code != 200 || hex.EncodeToString(sum[:]) != g.in.Frozen.SeedSHA256 {
		t.Fatalf("seed: %d", w.Code)
	}
	e := enrolHTTP(g.s, enrolBody(g.in.Token))
	if e.Code != 200 {
		t.Fatalf("trade: %d %s", e.Code, e.Body)
	}
	if err := json.Unmarshal(e.Body.Bytes(), &g.reply); err != nil {
		t.Fatal(err)
	}
	if err := managedboot.CheckReply(g.in, g.reply); err != nil {
		t.Fatal("box refuses the reply:", err)
	}
	id := managedboot.IdentityOf(g.in)
	env, err := managedboot.ManagedHostEnv(id, g.reply, g.in.Frozen, "")
	if err != nil || len(env) == 0 {
		t.Fatal("host.env:", err)
	}
	creds, err := managedboot.RenderCredentials(g.reply.Credentials)
	if err != nil {
		t.Fatal(err)
	}
	if kid, err := managedboot.CredentialsKeyID(creds); err != nil || kid != g.reply.Credentials.ID {
		t.Fatal("credentials file", kid, err)
	}
	if again := enrolHTTP(g.s, enrolBody(g.in.Token)); again.Code != 403 {
		t.Fatal("token traded twice", again.Code)
	}
}

// mintKey is the first box's key: minted locally, registered at the door.
func (g *oneBox) mintKey() {
	t := g.t
	t.Helper()
	k, err := managedboot.MintFleetKey(managedboot.IdentityOf(g.in))
	if err != nil {
		t.Fatal(err)
	}
	b := g.box()
	w := keyDoorHTTP(g.s, g.reply.TunnelToken, keyDoorBody(b, k.Public))
	var reply managedboot.FleetKeyReply
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Fingerprint != k.Fingerprint || !reply.Changed {
		t.Fatalf("key door: %d %s", w.Code, w.Body)
	}
	g.key = k
}

// joining is the box's heartbeat and its probe responder: the delivered
// key, the given managed_key status and the installed key's fingerprint.
func (g *oneBox) joining(at time.Time, keyStatus string) {
	g.t.Helper()
	b := g.box()
	readyBeat(g.t, g.s, b, status.Box{Label: b.Label, GeneratedAt: at, ManagedKey: keyStatus, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
	fp := g.key.Fingerprint
	kid := g.reply.Credentials.ID
	g.hub.set(func(req managedboot.ProbeRequest, w http.ResponseWriter) {
		attest(w, req.Channel(), probeEcho(req, fp, func(r *managedboot.ProbeReply) { r.Storage.KeyID = kid }))
	})
}

// TestManagedExtraWired: NewServer builds the probe bridge from the live
// server when a hub host is configured; without one the bridge is a true
// nil interface, so storage and router stay pending.
func TestManagedExtraWired(t *testing.T) {
	rel := release.NewDirStore(t.TempDir())
	st := openGatedStore(t)
	wired, err := NewServer(Config{Origin: "https://console.example", Keymail: "https://keymail.example", Releases: rel, TunnelHost: "tunnel.example.com",
		ManagedCompute: compute.NewFake(), ManagedStorage: fleetstore.NewFake(), ManagedDeployment: "test"}, st)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := wired.managedExtra.(*managedProbeChecks)
	if !ok || p.s != wired || p.url != "https://tunnel.example.com"+edge.FleetProbePath {
		t.Fatalf("bridge: %#v", wired.managedExtra)
	}
	bare, err := NewServer(Config{Origin: "https://console.example", Keymail: "https://keymail.example", Releases: rel,
		ManagedCompute: compute.NewFake(), ManagedStorage: fleetstore.NewFake(), ManagedDeployment: "test"}, st)
	if err != nil {
		t.Fatal(err)
	}
	if bare.managedExtra != nil {
		t.Fatalf("no hub host, bridge %#v", bare.managedExtra)
	}
	b := managedBox{State: "enrolled", Fleet: "shop", Label: "box-1"}
	checks, _, err := bare.observeManagedReadiness(context.Background(), b, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if checks["storage"].State != "pending" || checks["router_probe"].State != "pending" {
		t.Fatalf("checks without a bridge: %+v", checks)
	}
}

// TestManaged2B2LaunchNotSent (2b-1 carry C1): a failure that provably
// precedes the launch dispatch, on the dispatch that directly follows the
// launching commit, fails the box with its reason and releases the quota.
// After any possible earlier dispatch it stays ambiguity and holds quota.
func TestManaged2B2LaunchNotSent(t *testing.T) {
	notSent := fmt.Errorf("adapter: describe image: %w", compute.ErrLaunchNotSent)
	t.Run("first", func(t *testing.T) {
		s, p, _, now := managedWorkerFixture(t)
		s.cfg.ManagedCompute = &managedComputeScript{Fake: p, launch: func(context.Context, compute.LaunchSpec) (compute.Instance, error) {
			return compute.Instance{}, notSent
		}}
		b := workerStep(t, s, now)
		if b.State != "terminated" || b.LastError != "managed_launch_not_sent" || managedHeld(t, s) != 0 || b.CloudID != "" {
			t.Fatalf("not sent: %+v", b)
		}
		view, err := s.managedFleetView(context.Background(), b.Account, b.Fleet, nil)
		if err != nil || len(view.Boxes) != 1 || view.Boxes[0].LastError != "managed_launch_not_sent" || view.Operation == nil {
			t.Fatalf("show: %+v %v", view, err)
		}
		// Nothing more happens to it: no Find, no Terminate.
		for i := 1; i <= 3; i++ {
			workerStep(t, s, now.Add(time.Duration(i)*time.Hour))
		}
		if c := p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 || c["Lookup"] != 0 {
			t.Fatal("terminated box polled", c)
		}
	})
	t.Run("crash-after-commit", func(t *testing.T) {
		s, p, b, now := managedWorkerFixture(t)
		workerAdvance(t, s, b, func(b *managedBox) {
			b.State = "launching"
			b.LaunchStartedAt = now
			b.EnrolExpires = now.Add(30 * time.Minute)
			b.Boot = managedExpectedBoot(s, "v0.34.0", managedTestSeed)
		})
		s = restartManagedWorker(t, s)
		s.cfg.ManagedCompute = &managedComputeScript{Fake: p, launch: func(context.Context, compute.LaunchSpec) (compute.Instance, error) {
			return compute.Instance{}, notSent
		}}
		b = workerStep(t, s, now.Add(time.Second))
		if b.State == "terminated" || managedHeld(t, s) != 1 {
			t.Fatalf("recovery not-sent released quota: %+v", b)
		}
	})
}

// TestManaged2B2KeepKeyMissing (2b-1 carry C2): when a complete key listing
// proves the key boxes use absent, the fleet records needs-operator with a
// reason naming that, show and the add refusal say so, and nothing reaps,
// mints or launches. An ambiguous recheck keeps the state.
func TestManaged2B2KeepKeyMissing(t *testing.T) {
	s, p, _ := managedE2E(t, 1)
	storage := &keepKeyStorage{Fake: s.cfg.ManagedStorage.(*fleetstore.Fake)}
	s.cfg.ManagedStorage = storage
	clock := func() time.Time { return time.Now().UTC() }
	e2ePass(t, s, clock())
	k1 := e2eEnrol(t, s, e2eBoxes(t, s)[0]).Credentials.ID
	e2eReady(t, s, clock())
	storage.DeleteKey("production", k1)
	if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_sealed=X'00'`); err != nil {
		t.Fatal(err)
	}
	add := func(id string) *httptest.ResponseRecorder {
		return managedAPICall(s, "add", "abc", "production", fmt.Sprintf(`{"boxes":1,"request_id":%q}`, strings.Repeat(id, 22)))
	}
	launches, mints := p.Calls()["Launch"], storage.mints
	managedAPIReply(t, add("b"))
	e2ePass(t, s, clock())
	out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.CredentialState != managedNeedsOperator || out.CredentialReason != managedReasonKeepKeyMissing {
		t.Fatalf("show: %+v", out)
	}
	if out.Operation == nil || out.Operation.State != "failed" || out.Operation.Error != managedReasonKeepKeyMissing {
		t.Fatalf("operation: %+v", out.Operation)
	}
	if p.Calls()["Launch"] != launches || storage.mints != mints {
		t.Fatal("launched or minted without the key boxes use", p.Calls(), storage.mints)
	}
	w := add("c")
	if w.Code != 409 || !strings.Contains(w.Body.String(), msgManagedKeepKeyMissing) {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	storage.ambiguous = true
	if w = add("d"); w.Code == 202 || w.Code == 200 {
		t.Fatalf("ambiguous recheck admitted: %d %s", w.Code, w.Body)
	}
	out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.CredentialState != managedNeedsOperator || out.CredentialReason != managedReasonKeepKeyMissing {
		t.Fatalf("ambiguity changed the state: %+v", out)
	}
	if p.Calls()["Launch"] != launches || storage.mints != mints {
		t.Fatal("launched or minted while needs-operator")
	}
}

// keepKeyStorage counts mints and can answer every rotation ambiguously.
type keepKeyStorage struct {
	*fleetstore.Fake
	ambiguous bool
	mints     int
}

func (k *keepKeyStorage) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	if k.ambiguous {
		return fleetstore.Credentials{}, errors.New("listing failed")
	}
	c, err := k.Fake.RotateFleetCredentials(ctx, fleet, keep, delivered)
	if err == nil {
		k.mints++
	}
	return c, err
}

// managedTestHeredoc is the named heredoc's body in a rendered script.
func managedTestHeredoc(t *testing.T, script, name string) string {
	t.Helper()
	open := "<<'" + name + "'\n"
	i := strings.Index(script, open)
	if i < 0 {
		t.Fatalf("no heredoc %s", name)
	}
	body, _, ok := strings.Cut(script[i+len(open):], "\n"+name+"\n")
	if !ok {
		t.Fatalf("unterminated heredoc %s", name)
	}
	return body + "\n"
}

// publishCountStore counts ready-object PUTs and GETs and can fail GETs.
type publishCountStore struct {
	release.Store
	key        string
	puts, gets atomic.Int32
	failGets   atomic.Int32
	lose       atomic.Bool
}

func (p *publishCountStore) Get(ctx context.Context, k string) ([]byte, string, error) {
	if k == p.key {
		p.gets.Add(1)
		if p.failGets.Load() > 0 {
			p.failGets.Add(-1)
			return nil, "", errors.New("verify read lost")
		}
		if p.lose.Load() {
			return []byte(`{"payload":"other","sig":"x"}`), "etag", nil
		}
	}
	return p.Store.Get(ctx, k)
}
func (p *publishCountStore) Put(ctx context.Context, k string, b []byte, ifMatch string) (string, error) {
	if k == p.key {
		p.puts.Add(1)
	}
	return p.Store.Put(ctx, k, b, ifMatch)
}

// TestManaged2B2Diagnostics: a launched box that misses its readiness
// deadline gets exactly one console-output read, inside cleanup. Only the
// fixed breadcrumb codes are persisted and show reports the last one; the
// tokens and keys the console printed never reach show, logs or rows. A
// healthy box is never read.
func TestManaged2B2Diagnostics(t *testing.T) {
	g := newOneBox(t)
	g.launch(func(script string) []byte { return []byte(managedTestHeredoc(t, script, "BOOTINPUT")) })
	b := g.box()
	secrets := []string{g.in.Token, "tunnel-token-0123", "AKIAEXAMPLE000000009", "-----BEGIN PRIVATE KEY-----"}
	noisy := strings.Join([]string{
		"cloud-init: token " + g.in.Token,
		managedboot.CodeSeedVerified,
		"export TUNNEL=" + secrets[1],
		managedboot.CodeEnrolPending,
		"aws_access_key_id=" + secrets[2],
		managedboot.CodeEnrolFailed,
		secrets[3],
		managedboot.Breadcrumb(managedboot.CodeJoining),
		"enrol_failed " + secrets[1],
	}, "\n")
	// The adapter returns bare codes only; a provider that returned other
	// text still yields only the lines that are exactly a known code.
	g.cloud.console = func() (string, error) { return noisy, nil }
	var logs strings.Builder
	logOut(t, &logs)
	for i := 0; i < 10; i++ {
		e2ePass(t, g.s, g.now.Add(time.Duration(i)*time.Minute))
	}
	if n := g.cloud.outputs.Load(); n != 0 {
		t.Fatalf("console output read while healthy: %d", n)
	}
	deadline := b.LaunchStartedAt.Add(20 * time.Minute)
	e2ePass(t, g.s, deadline)
	for i := 1; i <= 5; i++ {
		g.s.wakeManagedFleets()
		e2ePass(t, g.s, deadline.Add(time.Duration(i)*time.Hour))
	}
	if n := g.cloud.outputs.Load(); n != 1 {
		t.Fatalf("console output reads: %d", n)
	}
	b = g.box()
	if b.BootBreadcrumbs != "seed_verified\nenrol_pending\nenrol_failed" || !b.BootDiagnosed {
		t.Fatalf("breadcrumbs %q", b.BootBreadcrumbs)
	}
	shown := managedAPICall(g.s, "show", "abc", "production", "")
	out := managedAPIReply(t, shown)
	if out.Boxes[0].Boot != managedBootText[managedboot.CodeEnrolFailed] {
		t.Fatalf("boot %q", out.Boxes[0].Boot)
	}
	var rows strings.Builder
	r, err := g.s.store.db.Query(`SELECT launch FROM managed_boxes`)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var raw []byte
		if err := r.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		rows.Write(raw)
	}
	r.Close()
	for _, where := range []struct{ name, text string }{{"show", shown.Body.String()}, {"logs", logs.String()}, {"rows", rows.String()}} {
		for _, secret := range secrets {
			if strings.Contains(where.text, secret) {
				t.Fatalf("%s carries console text %q", where.name, secret)
			}
		}
		if strings.Contains(where.text, "cloud-init:") {
			t.Fatalf("%s carries console text", where.name)
		}
	}
	// A failed read records nothing and is never repeated, even while
	// cleanup itself keeps retrying (every Find fails, so nothing is
	// terminated and the box stays failed for hours).
	g2 := newOneBox(t)
	g2.launch(func(script string) []byte { return []byte(managedTestHeredoc(t, script, "BOOTINPUT")) })
	g2.cloud.console = func() (string, error) { return "", errors.New("uncertain") }
	g2.cloud.findErr.Store(true)
	b2 := g2.box()
	for i := 0; i < 4; i++ {
		g2.s.wakeManagedFleets()
		e2ePass(t, g2.s, b2.LaunchStartedAt.Add(20*time.Minute+time.Duration(i)*time.Hour))
	}
	b2 = g2.box()
	if g2.cloud.outputs.Load() != 1 || !b2.BootDiagnosed || b2.BootBreadcrumbs != "" || b2.State != "failed" || g2.cloud.Calls()["Terminate"] != 0 {
		t.Fatalf("failed read: %d %+v", g2.cloud.outputs.Load(), b2)
	}
	// Not shown as an empty console: the read itself failed, and is logged
	// by class with nothing from the box.
	if out := managedAPIReply(t, managedAPICall(g2.s, "show", "abc", "production", "")); out.Boxes[0].Boot != managedBootUnread {
		t.Fatalf("boot %q", out.Boxes[0].Boot)
	}
	if b2.BootRead || !strings.Contains(logs.String(), "boot progress could not be read (provider error)") {
		t.Fatalf("failed read not logged or marked read: %v %q", b2.BootRead, logs.String())
	}
	// A successful read of an empty console is "no progress".
	g3 := newOneBox(t)
	g3.launch(func(script string) []byte { return []byte(managedTestHeredoc(t, script, "BOOTINPUT")) })
	g3.cloud.console = func() (string, error) { return "", nil }
	b3 := g3.box()
	e2ePass(t, g3.s, b3.LaunchStartedAt.Add(20*time.Minute))
	g3.s.wakeManagedFleets()
	e2ePass(t, g3.s, b3.LaunchStartedAt.Add(21*time.Minute))
	if b3 = g3.box(); !b3.BootRead || g3.cloud.outputs.Load() != 1 {
		t.Fatalf("empty read: %d %+v", g3.cloud.outputs.Load(), b3)
	}
	if out := managedAPIReply(t, managedAPICall(g3.s, "show", "abc", "production", "")); out.Boxes[0].Boot != managedBootNoProgress {
		t.Fatalf("boot %q", out.Boxes[0].Boot)
	}
}

// TestManaged2B2DiagnosticsDiscoveredAtCleanup (fix round 1, Astra P2-1):
// the launch reply was lost and nothing found the instance before the
// deadline. Cleanup discovers it, records its identity-checked ID, reads
// its console once, and only then records termination intent.
func TestManaged2B2DiagnosticsDiscoveredAtCleanup(t *testing.T) {
	s, p, _, now := managedWorkerFixture(t)
	p.LoseLaunchResponse = true
	findFails := true
	readsAtTerminate := -1
	spy := &managedComputeScript{Fake: p,
		find: func(ctx context.Context, region string, id compute.Identity) ([]compute.Instance, error) {
			if findFails {
				return nil, errors.New("describe failed")
			}
			return p.Find(ctx, region, id)
		},
		terminate: func(ctx context.Context, region, id string, want compute.Identity) error {
			readsAtTerminate = p.Calls()["ConsoleOutput"]
			return p.Terminate(ctx, region, id, want)
		}}
	s.cfg.ManagedCompute = spy
	b := workerStep(t, s, now)
	if b.State != "launching" || b.CloudID != "" {
		t.Fatalf("lost reply: %+v", b)
	}
	workerStep(t, s, now.Add(5*time.Minute))
	b = workerStep(t, s, b.LaunchStartedAt.Add(20*time.Minute))
	if b.State != "failed" || b.LastError != "managed_readiness_timeout" || b.CloudID != "" {
		t.Fatalf("deadline: %+v", b)
	}
	findFails = false
	b = workerStep(t, s, b.LaunchStartedAt.Add(20*time.Minute+time.Second))
	if b.State != "terminating" || b.CloudID == "" || !b.BootDiagnosed || !b.BootRead {
		t.Fatalf("cleanup: %+v", b)
	}
	if p.Calls()["ConsoleOutput"] != 1 || readsAtTerminate != 1 || p.Calls()["Terminate"] != 1 {
		t.Fatalf("reads %d (at terminate %d), terminates %d", p.Calls()["ConsoleOutput"], readsAtTerminate, p.Calls()["Terminate"])
	}
	for i := 1; i <= 3; i++ {
		workerStep(t, s, b.LaunchStartedAt.Add(20*time.Minute+time.Duration(i)*time.Hour))
	}
	if p.Calls()["ConsoleOutput"] != 1 {
		t.Fatal("read again", p.Calls())
	}
}

// TestManaged2B2DiagnosticsEnrolmentIncomplete (fix round 1, Fable P3-3):
// a box that used its token without finishing enrolment gets the same one
// read before termination.
func TestManaged2B2DiagnosticsEnrolmentIncomplete(t *testing.T) {
	s, p, _, now := managedWorkerFixture(t)
	b := workerStep(t, s, now)
	if b.CloudID == "" {
		t.Fatalf("launch: %+v", b)
	}
	workerAdvance(t, s, b, func(b *managedBox) { b.EnrolUsedAt = now.Add(time.Minute) })
	b = workerStep(t, s, now.Add(2*time.Minute))
	if b.State != "failed" || b.LastError != "managed_enrolment_incomplete" {
		t.Fatalf("incomplete: %+v", b)
	}
	b = workerStep(t, s, now.Add(3*time.Minute))
	if p.Calls()["ConsoleOutput"] != 1 || !b.BootDiagnosed || b.State != "terminating" {
		t.Fatalf("reads %d: %+v", p.Calls()["ConsoleOutput"], b)
	}
}

// logOut captures the standard logger for the test.
func logOut(t *testing.T, w *strings.Builder) {
	t.Helper()
	var mu sync.Mutex
	prev := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return w.Write(p) }))
	t.Cleanup(func() { log.SetOutput(prev) })
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestManaged2B2Budget: settled boxes cost nothing through the production
// bridge, and an enrolled box costs at most one heartbeat GET and one probe
// a minute, with no fleet-wide listing or console-output timer.
func TestManaged2B2Budget(t *testing.T) {
	for _, n := range []int{1, 10, 100} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, p, now := managedE2E(t, n)
			h := &fakeProbeHub{t: t}
			h.srv = httptest.NewServer(h)
			t.Cleanup(h.srv.Close)
			s.cfg.TunnelHost = "tunnel.example.com"
			bridge := managedExtraFor(s).(*managedProbeChecks)
			bridge.url = h.srv.URL + edge.FleetProbePath
			s.managedExtra = bridge
			e2ePass(t, s, now)
			for _, b := range e2eBoxes(t, s) {
				next := b
				next.State = "ready"
				next.ReadyAt = now
				next.DrainClearCompleted = true
				if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			e2ePass(t, s, now.Add(time.Minute))
			st := &opCountStore{Store: s.cfg.Releases}
			s.cfg.Releases = st
			db := &managedSQLCounter{sqlHandle: s.store.db}
			s.store.db = db
			before := p.Calls()
			for i := 0; i < 100; i++ {
				e2ePass(t, s, now.Add(time.Duration(i+1)*time.Hour))
			}
			if st.total() != 0 || db.calls != 0 || !reflect.DeepEqual(before, p.Calls()) || h.calls.Load() != 0 {
				t.Fatal("settled calls", db.calls, st.snapshot(), p.Calls(), h.calls.Load())
			}
		})
	}
	t.Run("enrolled", func(t *testing.T) {
		g := newOneBox(t)
		g.launch(func(script string) []byte { return []byte(managedTestHeredoc(t, script, "BOOTINPUT")) })
		g.seedAndTrade()
		g.hub.set(func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		b := g.box()
		st := countReadiness(g.s)
		beat := "fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json"
		// Ten minutes of passes every ten seconds, the box never ready.
		for i := 0; i < 60; i++ {
			at := g.now.Add(time.Duration(i) * 10 * time.Second)
			readyBeatIn(t, st.Store, b, status.Box{Label: b.Label, GeneratedAt: at, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
			g.s.wakeManagedFleets()
			e2ePass(t, g.s, at)
		}
		if probes, gets := g.hub.calls.Load(), st.gets[beat]; probes > 10 || gets > 10 || probes == 0 {
			t.Fatalf("enrolled box over 10 minutes: %d probes, %d heartbeat GETs", probes, gets)
		}
		if c := g.cloud.Calls(); c["ListDeployment"] != 0 || g.cloud.outputs.Load() != 0 {
			t.Fatal("timers", c, g.cloud.outputs.Load())
		}
	})
}

// TestManaged2B2HostClaim: a host-claim console refuses every managed door
// added for the box side and runs no worker pass or probe.
func TestManaged2B2HostClaim(t *testing.T) {
	g := newOneBox(t)
	g.launch(func(script string) []byte { return []byte(managedTestHeredoc(t, script, "BOOTINPUT")) })
	g.s.cfg.HostClaim = true
	if w := seedHTTP(g.s, seedBody(g.in.Token), "192.0.2.11"); w.Code != http.StatusConflict {
		t.Fatalf("seed door: %d", w.Code)
	}
	if w := enrolHTTP(g.s, enrolBody(g.in.Token)); w.Code != http.StatusConflict {
		t.Fatalf("enrol door: %d", w.Code)
	}
	b := g.box()
	if w := keyDoorHTTP(g.s, strings.Repeat("a", 64), keyDoorBody(b, "x")); w.Code != http.StatusConflict {
		t.Fatalf("key door: %d", w.Code)
	}
	if err := g.s.RunManagedFleetsPass(context.Background(), g.now.Add(time.Minute)); !errors.Is(err, errManagedHostClaim) {
		t.Fatal("worker pass on a host-claim console", err)
	}
	if err := g.s.stepManagedBox(context.Background(), b, g.now.Add(time.Minute)); !errors.Is(err, errManagedHostClaim) {
		t.Fatal("worker step on a host-claim console", err)
	}
	enrolled := b
	enrolled.State = "enrolled"
	storage, router, err := g.s.managedExtra.Checks(context.Background(), enrolled)
	if err != nil || storage.State != "pending" || router.State != "pending" || g.hub.calls.Load() != 0 {
		t.Fatalf("probe on a host-claim console: %+v %+v %v %d", storage, router, err, g.hub.calls.Load())
	}
	if after := g.box(); after.State != b.State || !after.EnrolUsedAt.IsZero() {
		t.Fatalf("host-claim refusal changed the box: %+v", after)
	}
}

// managedTestRoot is a scratch directory for a fake box root, removed by
// the test.
func managedTestRoot(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "root")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// keepKeyFleet is a ready one-box fleet whose seal is then lost twice: the
// first box got k1, a second box (after the first loss) got k2, which is
// now the key boxes use; k1 stays delivered and live. It returns the
// server, its storage, the compute fake, k1, k2 and an add helper.
func keepKeyFleet(t *testing.T) (*Server, *keepKeyStorage, *compute.Fake, string, string, func(string) *httptest.ResponseRecorder) {
	t.Helper()
	s, p, _ := managedE2E(t, 1)
	storage := &keepKeyStorage{Fake: s.cfg.ManagedStorage.(*fleetstore.Fake)}
	s.cfg.ManagedStorage = storage
	clock := func() time.Time { return time.Now().UTC() }
	e2ePass(t, s, clock())
	k1 := e2eEnrol(t, s, e2eBoxes(t, s)[0]).Credentials.ID
	e2eReady(t, s, clock())
	loseSeal := func() {
		if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_sealed=X'00'`); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id string) *httptest.ResponseRecorder {
		return managedAPICall(s, "add", "abc", "production", fmt.Sprintf(`{"boxes":1,"request_id":%q}`, strings.Repeat(id, 22)))
	}
	loseSeal()
	managedAPIReply(t, add("b"))
	e2ePass(t, s, clock())
	var k2 string
	for _, b := range e2eBoxes(t, s) {
		if b.State != "ready" {
			k2 = e2eEnrol(t, s, b).Credentials.ID
		}
	}
	if k2 == "" || k2 == k1 || !storage.KeyLive("production", k1) {
		t.Fatal("fixture", k1, k2)
	}
	e2eReady(t, s, clock())
	loseSeal()
	return s, storage, p, k1, k2, add
}

// TestManaged2B2KeepKeyWithOlderDelivered (fix round 1, Astra P1-1): the
// key boxes use (k2) is deleted while an older delivered key (k1) is still
// live. The fleet reports the missing key, never the delivered-key reason
// whose remedy is deleting k1, the last working key; nothing is reaped,
// minted or launched, and k1 stays.
func TestManaged2B2KeepKeyWithOlderDelivered(t *testing.T) {
	s, storage, p, k1, k2, add := keepKeyFleet(t)
	storage.DeleteKey("production", k2)
	launches, mints := p.Calls()["Launch"], storage.mints
	managedAPIReply(t, add("c"))
	e2ePass(t, s, time.Now().UTC())
	out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.Operation == nil || out.Operation.State != "failed" || out.Operation.Error != managedReasonKeepKeyMissing {
		t.Fatalf("operation: %+v", out.Operation)
	}
	w := add("e")
	if w.Code != 409 || !strings.Contains(w.Body.String(), msgManagedKeepKeyMissing) || strings.Contains(w.Body.String(), "delete") {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.CredentialState != managedNeedsOperator || out.CredentialReason != managedReasonKeepKeyMissing {
		t.Fatalf("show: %+v", out)
	}
	if p.Calls()["Launch"] != launches || storage.mints != mints || !storage.KeyLive("production", k1) {
		t.Fatal("reaped, minted or launched", p.Calls(), storage.mints)
	}
}

// TestManaged2B2KeepKeyInactive (fix round 1, Fable P2-2): the key boxes
// use is deactivated, not deleted. The fleet records needs-operator with
// its own reason; nothing reactivates, replaces, reaps or launches. Once an
// operator makes the key active again, the next add's rotation clears it.
func TestManaged2B2KeepKeyInactive(t *testing.T) {
	s, storage, p, k1, k2, add := keepKeyFleet(t)
	storage.DeleteKey("production", k1) // only the inactive keep is in the way
	storage.DeactivateKey("production", k2)
	launches, mints := p.Calls()["Launch"], storage.mints
	managedAPIReply(t, add("c"))
	e2ePass(t, s, time.Now().UTC())
	out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.Operation == nil || out.Operation.State != "failed" || out.Operation.Error != managedReasonKeepKeyInactive {
		t.Fatalf("operation: %+v", out.Operation)
	}
	w := add("e")
	if w.Code != 409 || !strings.Contains(w.Body.String(), msgManagedKeepKeyInactive) {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.CredentialState != managedNeedsOperator || out.CredentialReason != managedReasonKeepKeyInactive {
		t.Fatalf("show: %+v", out)
	}
	if p.Calls()["Launch"] != launches || storage.mints != mints || !storage.KeyLive("production", k2) {
		t.Fatal("reaped, minted or launched", p.Calls(), storage.mints)
	}
	storage.ActivateKey("production", k2)
	if w = add("f"); w.Code != 202 {
		t.Fatalf("add after reactivation: %d %s", w.Code, w.Body)
	}
	if out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", "")); out.CredentialState != "" {
		t.Fatalf("not cleared: %+v", out)
	}
}

// TestManaged2B2LaunchPreparationAfterCommit (final wave, Astra P1-1): the
// launching commit is durable, then the enrolment key changes before the
// first dispatch can build its request. Nothing was ever dispatched, so
// the box ends terminated with its reason and the quota is released; no
// cleanup polls for it. On a recovery call the same failure keeps the
// conservative hold.
func TestManaged2B2LaunchPreparationAfterCommit(t *testing.T) {
	for _, first := range []bool{true, false} {
		t.Run(fmt.Sprint("first=", first), func(t *testing.T) {
			s, p, b, now := managedWorkerFixture(t)
			b = workerAdvance(t, s, b, func(b *managedBox) {
				b.State = "launching"
				b.LaunchStartedAt = now
				b.EnrolExpires = now.Add(30 * time.Minute)
				b.Boot = managedExpectedBoot(s, "v0.34.0", managedTestSeed)
			})
			if _, err := s.managedLaunchRequest(b); err != nil {
				t.Fatal("request did not validate at the commit:", err)
			}
			// The key changes between the commit and the dispatch.
			if err := os.Remove(s.cfg.AlertSealKeyPath); err != nil {
				t.Fatal(err)
			}
			unlock := s.lockFleet(b.Fleet)
			err := s.launchManagedBox(context.Background(), b, now, first)
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			b = workerBox(t, s)
			if p.Calls()["Launch"] != 0 {
				t.Fatal("dispatched", p.Calls())
			}
			if !first {
				if b.State != "failed" || managedHeld(t, s) != 1 {
					t.Fatalf("recovery released quota: %+v", b)
				}
				return
			}
			if b.State != "terminated" || b.LastError != errManagedEnrolKeyChanged.Error() || managedHeld(t, s) != 0 {
				t.Fatalf("first dispatch: %s %q held %d", b.State, b.LastError, managedHeld(t, s))
			}
			for i := 1; i <= 3; i++ {
				workerStep(t, s, now.Add(time.Duration(i)*time.Hour))
			}
			if c := p.Calls(); c["Find"] != 0 || c["Launch"] != 0 || c["Terminate"] != 0 {
				t.Fatal("terminated box polled", c)
			}
		})
	}
}
