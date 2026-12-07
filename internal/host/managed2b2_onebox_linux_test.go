//go:build linux

package host

// Managed fleets 2b-2 Task 6: one managed box end to end. A real console
// (built through its exported API, served over TLS) creates the fleet,
// launches into a fake cloud and serves its real doors; the box is this
// package's production managed boot over a fake root, its real prober and
// managed join, a root door running root's real admission code against
// that fake root, and provision.Reconcile. External dependencies are fakes:
// the cloud (compute.Fake), IAM/S3 provisioning (fleetstore.Fake), the
// fleet bucket (a DirStore, and a fake S3 endpoint for the probe), systemd
// and exec (the boot fixture's recorder). (2b-2's fleet hub was an
// in-process stand-in; 2c-lite Task 2 replaced it with the production
// hub, below.) Steps that need real root and real systemd are cited to
// their root-runner witnesses in the Task 6 report.
//
// Managed fleets 2c-lite Task 2 makes it an n-box world (newManagedFleetWorld):
// every box has its own fake root, root door, registry, edge and join; the
// fleet bucket is one store all of them share, so the key race is real;
// the fleet hub is the production edge (startHub), which every box dials
// with the production tunnel client. newOneBoxWorld is the world with one
// box.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/boottest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// obCloud is the fake cloud: it records each launch's frozen request, each
// launched box's cloud ID and each Terminate's, and counts console-output
// reads.
type obCloud struct {
	*compute.Fake
	mu         sync.Mutex
	specs      []compute.LaunchSpec
	ids        map[string]string  // label -> the cloud ID its launch returned
	terminated []string           // every Terminate call's cloud ID, in order
	identities []compute.Identity // every Terminate call's identity, in order
	// running keeps a machine reporting running after a Terminate call
	// lands, by cloud ID, as one slow to shut down does.
	running map[string]bool
}

func (c *obCloud) Launch(ctx context.Context, s compute.LaunchSpec) (compute.Instance, error) {
	c.mu.Lock()
	c.specs = append(c.specs, s)
	c.mu.Unlock()
	got, err := c.Fake.Launch(ctx, s)
	if err == nil {
		c.mu.Lock()
		c.ids[s.Label] = got.CloudID
		c.mu.Unlock()
	}
	return got, err
}

func (c *obCloud) Terminate(ctx context.Context, region, cloudID string, want compute.Identity) error {
	c.mu.Lock()
	c.terminated = append(c.terminated, cloudID)
	c.identities = append(c.identities, want)
	keep := c.running[cloudID]
	c.mu.Unlock()
	err := c.Fake.Terminate(ctx, region, cloudID, want)
	if err == nil && keep {
		c.Fake.SetState(cloudID, compute.StateRunning)
	}
	return err
}

// keepRunning makes label's machine report running after each Terminate
// (on) or terminated as the fake does (off).
func (c *obCloud) keepRunning(label string, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running[c.ids[label]] = on
}

// cloudID is the cloud ID label's launch returned, "" before it launched.
func (c *obCloud) cloudID(label string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[label]
}

// terminations is every Terminate call's cloud ID so far, in order.
func (c *obCloud) terminations() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.terminated...)
}

// obStorage is fleetstore.Fake with AWS-shaped answers, so the box's own
// reply checks accept what the console delivers.
type obStorage struct {
	*fleetstore.Fake
	mu sync.Mutex
	n  int
}

func (p *obStorage) EnsureFleetStorage(ctx context.Context, fleet, region string) (fleetstore.FleetStorage, error) {
	got, err := p.Fake.EnsureFleetStorage(ctx, fleet, region)
	if err != nil {
		return got, err
	}
	sum := sha256.Sum256([]byte(fleet))
	return fleetstore.FleetStorage{Bucket: "carlos-fleet-" + hex.EncodeToString(sum[:])[:24], Region: got.Region}, nil
}
func (p *obStorage) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	if _, err := p.Fake.RotateFleetCredentials(ctx, fleet, "", nil); err != nil {
		return fleetstore.Credentials{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	return fleetstore.Credentials{ID: fmt.Sprintf("AKIAEXAMPLE%09d", p.n), Secret: []byte(fmt.Sprintf("examplesecret%027d", p.n))}, nil
}

// obRootDoor is the instance-control root door over one box's fake root:
// root's real CommitAdmission, RootAdmission, CommitHold and RootHold
// code, with the test's uid and the admission directory's gid standing in
// for root, and units standing in for root's systemd view of the box's
// workload units.
type obRootDoor struct {
	root  string
	owner managedboot.RootOwner
	units *obUnits
}

func (d obRootDoor) ManagedAdmit(_ context.Context, wire []byte) error {
	return managedboot.CommitAdmissionAs(d.root, wire, d.owner)
}
func (d obRootDoor) ManagedAdmission(context.Context) (bool, bool, error) {
	return managedboot.RootAdmissionAs(d.root, d.owner)
}

// ManagedHold is root's POST /managed-hold: the hold committed with
// CommitHoldAs on the fake root, the first hold's id returned. Root's
// coverage check and daemon-reload are Task 1's root witness's.
func (d obRootDoor) ManagedHold(_ context.Context, wire []byte) (string, error) {
	return managedboot.CommitHoldAs(d.root, wire, d.owner)
}

// ManagedHoldState is root's GET /managed-admission?hold=1: the hold id
// RootHoldAs reports and, on a held box, held_active, the count of the
// box's workload units started and not yet exited (root's systemd read,
// which Task 1's root witness proves). ("", 0, nil) when not held.
func (d obRootDoor) ManagedHoldState(context.Context) (string, int, error) {
	holdID, held, err := managedboot.RootHoldAs(d.root, d.owner)
	if err != nil {
		return "", 0, err
	}
	if !held || holdID == "" {
		return "", 0, nil
	}
	return holdID, d.units.active(), nil
}

// errObJoining and errObHeld are root's 409 refusals of a workload start
// (instancectl's managedGate texts).
var (
	errObJoining = errors.New("box is joining its fleet")
	errObHeld    = errors.New("box is leaving its fleet")
)

// startUnit is root's start of host's workload unit, gated as managedGate
// gates it and as the drop-in's two conditions make systemd refuse it: not
// while root has not admitted the box, not while RootHoldAs reports it
// held (or cannot tell). A start that passes runs until exitUnits stops it.
func (d obRootDoor) startUnit(host string) error {
	managed, admitted, err := d.ManagedAdmission(context.Background())
	if err == nil && managed && !admitted {
		err = errObJoining
	}
	if err == nil {
		if _, held, herr := managedboot.RootHoldAs(d.root, d.owner); herr != nil || held {
			err = errors.Join(errObHeld, herr)
		}
	}
	d.units.mu.Lock()
	defer d.units.mu.Unlock()
	if err != nil {
		d.units.refused++
		return err
	}
	d.units.starts++
	d.units.running[host] = true
	return nil
}

// obUnits is one box's fake systemd: the hosts whose workload unit runs,
// and how many starts root made and refused.
type obUnits struct {
	mu      sync.Mutex
	running map[string]bool
	starts  int
	refused int
}

func (u *obUnits) active() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.running)
}

// counts is the starts root made and refused so far.
func (u *obUnits) counts() (starts, refused int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.starts, u.refused
}

// exitUnits stops every running unit keep does not keep and returns their
// hosts.
func (u *obUnits) exitUnits(keep func(host string) bool) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var exited []string
	for host := range u.running {
		if !keep(host) {
			delete(u.running, host)
			exited = append(exited, host)
		}
	}
	return exited
}

// obHubHost is the world hub's tunnel host: the name its TunnelHub answers
// as, which is also the address the boxes dial (tunnelclient.Dial sends the
// URL's host as Host), the console's mbtTunnelHost resolved.
const obHubHost = "127.0.0.1"

// obS3 is the fleet bucket's S3 endpoint: fakeS3 (which logs and keeps
// every object) with S3's conditional writes, so the instance lease's
// create-only and compare-and-swap PUTs (If-None-Match "*", If-Match) are
// refused 412 as S3 refuses them and two boxes contend for one lease as
// they do in production. Every write gets its own ETag.
type obS3 struct {
	f     *fakeS3
	mu    sync.Mutex
	etags map[string]string
	n     int
}

func (s *obS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := r.URL.Path
	s.f.mu.Lock()
	_, exists := s.f.objects[key]
	s.f.mu.Unlock()
	cur := s.etags[key]
	if r.Method == http.MethodPut || r.Method == http.MethodDelete {
		match := r.Header.Get("If-Match")
		if (r.Header.Get("If-None-Match") == "*" && exists) || (match != "" && (!exists || match != cur)) {
			s.f.mu.Lock()
			s.f.log = append(s.f.log, r.Method+" refused")
			s.f.mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusPreconditionFailed)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>PreconditionFailed</Code><Message>precondition failed</Message></Error>`)
			return
		}
	}
	etag := cur
	if r.Method == http.MethodPut {
		s.n++
		etag = fmt.Sprintf(`"e%d"`, s.n)
	}
	tw := &obETagWriter{ResponseWriter: w, etag: etag}
	s.f.ServeHTTP(tw, r)
	switch r.Method {
	case http.MethodPut:
		s.etags[key] = etag
	case http.MethodDelete:
		delete(s.etags, key)
	}
	if !tw.wrote && etag != "" {
		w.Header().Set("ETag", etag)
	}
}

// obETagWriter puts obS3's ETag on the response fakeS3 writes.
type obETagWriter struct {
	http.ResponseWriter
	etag  string
	wrote bool
}

func (t *obETagWriter) stamp() {
	if !t.wrote {
		t.wrote = true
		if t.etag != "" && t.Header().Get("ETag") != "" {
			t.Header().Set("ETag", t.etag)
		}
	}
}
func (t *obETagWriter) WriteHeader(code int) { t.stamp(); t.ResponseWriter.WriteHeader(code) }
func (t *obETagWriter) Write(b []byte) (int, error) {
	t.stamp()
	return t.ResponseWriter.Write(b)
}

// hubTransport is the console's road to the fleet hub: a request for host
// (the console's tunnel host) goes, unchanged but for its address, to the
// world hub's listener, as DNS would send it; everything else goes through
// the default transport.
type hubTransport struct {
	host  string
	addr  string // the hub's listener
	count func()
	// hold sees every hold the console posts to the hub, before it is sent.
	hold func(wire []byte)
	next http.RoundTripper
}

func (h hubTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != h.host {
		return h.next.RoundTrip(r)
	}
	h.count()
	if r.URL.Path == edge.FleetHoldPath && r.Body != nil && h.hold != nil {
		wire, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			return nil, err
		}
		h.hold(wire)
		r.Body = io.NopCloser(bytes.NewReader(wire))
	}
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host = "http", h.addr, obHubHost
	return h.next.RoundTrip(out)
}

// obBox is one box of the world: its boot fixture over its own fake root,
// root's door over that root, its managed join, its own registry, and the
// edge, activator and exec backend the agent wires; keys is its view of
// the shared fleet bucket, counting its key reads and writes.
type obBox struct {
	label string
	pools []string // the pools the box serves
	f     *mbFixture
	join  *managedJoin
	door  obRootDoor
	reg   *registry.Registry
	edge  *edge.Edge
	svc   *activator.Service
	eb    *activator.ExecBackend
	keys  *mbKeyBucket
	// keyDoor records the console key door's answers to the box's boot.
	keyDoor *obKeyDoorLog
	// stop ends the box's channel to the hub (dial), as a machine that is
	// gone drops it; idempotent.
	stop func()

	// mu guards leases and served: the box's tunnel handler runs on the
	// tunnel's goroutines.
	mu sync.Mutex
	// leases is each running workload's single-writer lease, held from its
	// start until its unit exits (startOn, reconcileFor).
	leases map[string]activator.Lease
	// served is every tenant request the hub sent down this box's channel,
	// by host, in order.
	served []string
}

// servedHosts is every tenant request host the box's channel carried.
func (b *obBox) servedHosts() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.served...)
}

// obKeyDoorLog is a box's client transport to the console: it passes every
// request on and records each answer of the managed key door.
type obKeyDoorLog struct {
	next    http.RoundTripper
	mu      sync.Mutex
	answers []obKeyAnswer
}

// obKeyAnswer is one key door answer: its status and its reply body.
type obKeyAnswer struct {
	code  int
	reply managedboot.FleetKeyReply
}

func (l *obKeyDoorLog) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := l.next.RoundTrip(r)
	if err != nil || r.URL.Path != managedboot.FleetKeyPath {
		return resp, err
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	a := obKeyAnswer{code: resp.StatusCode}
	_ = json.Unmarshal(raw, &a.reply)
	l.mu.Lock()
	l.answers = append(l.answers, a)
	l.mu.Unlock()
	return resp, nil
}

// log is every key door answer so far.
func (l *obKeyDoorLog) log() []obKeyAnswer {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]obKeyAnswer(nil), l.answers...)
}

type oneBoxWorld struct {
	t       *testing.T
	ctx     context.Context
	srv     *console.Server
	ts      *httptest.Server
	store   *release.DirStore
	cloud   *obCloud
	token   string
	bucket  *release.DirStore // the fleet bucket every box shares
	s3      *fakeS3
	regPath string // the console's registry
	now     time.Time
	at      time.Time // the latest worker pass
	hubHits atomic.Int64
	stable  string
	n       int // boxes the create asks for
	// pools overrides the pools every box serves; nil is what the box's
	// host.env configures (CARLOS_POOLS, which a managed box leaves unset:
	// the shared pool).
	pools []string
	// releaseKey is the console's release key, which signs ready objects
	// and holds.
	releaseKey ed25519.PrivateKey

	boxes    map[string]*obBox
	userData map[string]string // label -> its launch's user data
	// keyBucket shapes a box's view of the fleet bucket before it boots
	// (nil: the shared bucket as it is).
	keyBucket func(label string, b *mbKeyBucket)
	// unitStuck keeps a box's units running after their rows are gone, as
	// a slow stop does; stuckHosts does so for one unit ("<label>/<host>").
	unitStuck  map[string]bool
	stuckHosts map[string]bool
	// gates holds a tenant request on a box's channel, after the hub bound
	// it there and before the box starts anything ("<label>/<host>"; read
	// on the tunnel's goroutines under holdMu).
	gates map[string]*obGate
	// holdSends is every hold the console posted to the hub, in order
	// (under holdMu).
	holdSends []managedboot.HoldRecord
	// The console's configuration, database file and config watch, so a
	// restart (restartConsole) opens a fresh server on the same database;
	// live is the server the TLS listener serves.
	cfg console.Config
	// consoleStore is the deployment store as the console reaches it.
	consoleStore *obStore
	dbPath       string
	db           *console.Store
	watch        *release.ChangeWatch
	live         atomic.Pointer[console.Server]
	// noHoldBranch makes a box answer the hold path 404, as a box on an
	// older release does (setNoHoldBranch; read on the tunnel's goroutines).
	holdMu       sync.Mutex
	noHoldBranch map[string]bool

	// The fleet hub: the production edge on the console's registry file,
	// armed as enableTunnelsFromEnv arms it, with its listener. Its held
	// set and routes change only in hubReload, which fails and keeps them
	// while hubReloadErr is set.
	hubReg       *registry.Registry
	hubEdge      *edge.Edge
	hubTunnels   *edge.TunnelHub
	hubSrv       *httptest.Server
	hubEnv       map[string]string
	hubReloadErr error

	// *obBox is box-1 once it has booted: the one-box tests' w.f, w.join,
	// w.door, w.reg, w.edge, w.svc and w.eb.
	*obBox
}

// obAccount is account 42's sqid (domains.Sqid(42)), as the record
// reconciler checks it.
const obAccount = "bbw"

// newOneBoxWorld is 2b-2's world: one box, serving pool shop, which
// 2b-2's shop record names.
func newOneBoxWorld(t *testing.T) *oneBoxWorld {
	w := newManagedFleetWorld(t, 1)
	w.pools = []string{"shop"}
	return w
}

// newManagedFleetWorld is the world whose create asks for n boxes (the
// plan's newFleetWorld; that name is the BYO two-box harness's,
// fleettwobox_e2e_test.go).
func newManagedFleetWorld(t *testing.T, n int) *oneBoxWorld {
	t.Helper()
	ctx := context.Background()
	w := &oneBoxWorld{t: t, ctx: ctx, store: release.NewDirStore(t.TempDir()), now: time.Now().UTC(), stable: "v0.35.1", n: n,
		boxes: map[string]*obBox{}, userData: map[string]string{}, unitStuck: map[string]bool{}, noHoldBranch: map[string]bool{},
		stuckHosts: map[string]bool{}, gates: map[string]*obGate{}}
	w.at = w.now
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w.releaseKey = priv
	// The console, over TLS: whichever server is live (restartConsole).
	w.ts = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { w.live.Load().ServeHTTP(rw, r) }))
	t.Cleanup(w.ts.Close)
	dir := t.TempDir()
	w.dbPath = filepath.Join(dir, "console.db")
	st, err := console.Open(w.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	w.cloud = &obCloud{Fake: compute.NewFake(), ids: map[string]string{}, running: map[string]bool{}}
	w.regPath = filepath.Join(dir, "registry.db")
	w.consoleStore = &obStore{DirStore: w.store, after: map[string]func(){}}
	cfg := console.Config{Origin: w.ts.URL, Keymail: "https://keymail.example", Releases: w.consoleStore, Registry: w.regPath,
		AlertSealKeyPath: filepath.Join(dir, "seal"), Key: priv, ReleasePub: pub, TunnelHost: mbtTunnelHost,
		ManagedCompute: w.cloud, ManagedStorage: &obStorage{Fake: fleetstore.NewFake()}, ManagedDeployment: "test",
		SecretsPub: obSecretsPub(t)}
	if _, err = provision.WriteHostsState(ctx, w.store, provision.HostsState{Mode: provision.HostsModeIncomplete}, ""); err != nil {
		t.Fatal(err)
	}
	if err = edge.MintMeshKey(ctx, w.store); err != nil {
		t.Fatal(err)
	}
	// The stable release: its linux-arm64 artifact is both the seed the
	// console freezes and the binary the box installs.
	body := []byte("#!/bin/true stable release " + w.stable + "\n")
	sum := sha256.Sum256(body)
	art := release.SystemArtifact{Key: release.SystemArtifactKey(w.stable, managedboot.SeedArtifactPlatform), SHA256: hex.EncodeToString(sum[:])}
	if _, err = w.store.Put(ctx, art.Key, body, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = release.PromoteSystem(ctx, w.store, release.RootSigner(priv), "router", "stable", release.SystemRelease{Version: w.stable, ReleaseTag: w.stable,
		Artifacts: map[string]release.SystemArtifact{managedboot.SeedArtifactPlatform: art}}, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err = w.store.Put(ctx, release.ManagedFleetsConfigKey, obManagedConfig(0), ""); err != nil {
		t.Fatal(err)
	}
	w.cfg, w.db = cfg, st
	if w.srv, err = console.NewServer(cfg, st); err != nil {
		t.Fatal(err)
	}
	w.live.Store(w.srv)
	w.watch = release.NewChangeWatch(w.store)
	if _, err = w.watch.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if err = w.srv.SetManagedConfigWatch(ctx, w.watch); err != nil {
		t.Fatal(err)
	}
	if err = st.CreateAccount(42, obAccount, "shop", "owner@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	if err = st.AddMember(42, "member@example.com", console.RoleMember, w.now); err != nil {
		t.Fatal(err)
	}
	user, device, err := st.NewCLIAuth("test", "192.0.2.1", w.now)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.ApproveCLIAuth(user, "member@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	if _, w.token, _, err = st.PollCLIAuth(device, w.now); err != nil || w.token == "" {
		t.Fatal("cli token", err)
	}
	// The fleet hub the console probes and holds through.
	w.startHub(pub)
	prev := http.DefaultTransport
	http.DefaultTransport = hubTransport{host: mbtTunnelHost, addr: strings.TrimPrefix(w.hubSrv.URL, "http://"), count: func() { w.hubHits.Add(1) },
		hold: func(wire []byte) {
			rec, err := managedboot.PeekHold(wire)
			if err != nil {
				rec = managedboot.HoldRecord{HoldID: "unreadable"}
			}
			w.holdMu.Lock()
			w.holdSends = append(w.holdSends, rec)
			w.holdMu.Unlock()
		}, next: prev}
	t.Cleanup(func() { http.DefaultTransport = prev })
	// The fleet bucket's S3 endpoint, for the probe's static-key client.
	w.s3 = &fakeS3{objects: map[string][]byte{}, fail: map[string]int{}}
	s3srv := httptest.NewServer(&obS3{f: w.s3, etags: map[string]string{}})
	t.Cleanup(s3srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", s3srv.URL)
	// The instance lease's default-chain client: dummy keys, no files, no
	// metadata service; every request goes to the fake S3 above.
	none := filepath.Join(t.TempDir(), "none")
	for k, v := range map[string]string{"AWS_ACCESS_KEY_ID": "AKIDEXAMPLE", "AWS_SECRET_ACCESS_KEY": "example-secret", "AWS_SESSION_TOKEN": "",
		"AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "", "AWS_CONFIG_FILE": none, "AWS_SHARED_CREDENTIALS_FILE": none, "AWS_EC2_METADATA_DISABLED": "true"} {
		t.Setenv(k, v)
	}
	w.bucket = release.NewDirStore(t.TempDir())
	return w
}

// obStore is the deployment store as the console reaches it: the world's
// DirStore with every method and optional interface it has, and a one-shot
// hook run after a named key's Put succeeds (afterPut), where a test cuts
// the console off as a crash right after that write would.
type obStore struct {
	*release.DirStore
	mu    sync.Mutex
	after map[string]func()
}

func (s *obStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := s.DirStore.Put(ctx, key, body, ifMatch)
	if err == nil {
		s.mu.Lock()
		hook := s.after[key]
		delete(s.after, key)
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
	}
	return etag, err
}

// afterPut runs hook once, after the console's next successful Put of key.
func (s *obStore) afterPut(key string, hook func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.after[key] = hook
}

// obManagedConfig is the world's system/managed-fleets.json: one region,
// a ceiling of 10 and accountLimit boxes per account (0: the ceiling).
func obManagedConfig(accountLimit int) []byte {
	conf, _ := json.Marshal(map[string]any{"enabled": true, "ceiling": 10, "account_limit": accountLimit, "regions": map[string]any{
		"eu-west-1": map[string]any{"image": "image", "subnets": []string{"subnet-a"}, "security_groups": []string{"sg"}, "root_gb": 20, "sizes": map[string]string{"large": "m7g.large"}}}})
	return conf
}

// obSecretsPub is a deployment secrets public key (CARLOS_SECRETS_PUBKEY).
func obSecretsPub(t *testing.T) string {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
}

// api calls a console CLI route as the member.
func (w *oneBoxWorld) api(method, path, body string) (int, []byte) {
	w.t.Helper()
	r, err := http.NewRequest(method, w.ts.URL+path, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+w.token)
	r.Header.Set("Content-Type", "application/json")
	resp, err := w.ts.Client().Do(r)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

type obShow struct {
	Boxes []struct {
		Label, State, Boot string
		LastError          string `json:"last_error"`
		Checks             map[string]struct{ State, Reason string }
	}
	Operation *struct{ State, Outcome, Error string }
}

func (w *oneBoxWorld) show() obShow {
	w.t.Helper()
	code, body := w.api("GET", "/api/cli/fleets/"+obAccount+"/shop", "")
	var out obShow
	if code != 200 || json.Unmarshal(body, &out) != nil {
		w.t.Fatalf("show: %d %s", code, body)
	}
	return out
}

func (w *oneBoxWorld) pass(at time.Time) {
	w.t.Helper()
	if at.After(w.at) {
		w.at = at
	}
	if err := w.srv.RunManagedFleetsPass(w.ctx, at); err != nil {
		w.t.Fatalf("worker pass: %v", err)
	}
}

// createAndLaunch creates the fleet through the CLI door with the world's
// box count and runs the worker until every box is launched; it returns
// the first launch's user data (box-1's on a one-box world).
func (w *oneBoxWorld) createAndLaunch() string {
	w.t.Helper()
	body := fmt.Sprintf(`{"name":"shop","managed":true,"region":"eu-west-1","size":"large","boxes":%d,"request_id":%q}`, w.n, strings.Repeat("a", 22))
	if code, out := w.api("POST", "/api/cli/fleets/"+obAccount+"/new", body); code != 202 && code != 200 {
		w.t.Fatalf("create: %d %s", code, out)
	}
	launched := w.launchAll()
	if len(launched) != w.n {
		w.t.Fatalf("launches: %d, want %d", len(launched), w.n)
	}
	return launched[0]
}

// launchAll runs one worker pass and returns the user data of every box
// launched since the last call, in launch order; w.userData keeps each by
// label. The pass is at the latest pass's time, or at the wall clock when
// the latest pass is ahead of it: the seed and enrolment doors judge a
// launch by the wall clock, so a box launched in the world's future could
// not boot.
func (w *oneBoxWorld) launchAll() []string {
	w.t.Helper()
	w.pass(earliest(w.at, time.Now().UTC()))
	w.cloud.mu.Lock()
	defer w.cloud.mu.Unlock()
	var out []string
	for _, s := range w.cloud.specs {
		if _, seen := w.userData[s.Label]; seen {
			continue
		}
		w.userData[s.Label] = s.UserData
		out = append(out, s.UserData)
	}
	return out
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// bootBox is box-1's boot (bootOnly).
func (w *oneBoxWorld) bootBox(userData string) { w.bootOnly("box-1", userData) }

// bootLabel boots label from its launch's user data (bootOnly) and starts
// its agent (agentFor).
func (w *oneBoxWorld) bootLabel(label, userData string) {
	w.t.Helper()
	w.bootOnly(label, userData)
	w.agentFor(label)
}

// bootOnly lays label's disk out as cloud-init and the seed script leave
// it (the seed fetched through the console's seed door and checked against
// the frozen digest), then runs the production managed boot once, with the
// shared fleet bucket behind the box's counting view.
func (w *oneBoxWorld) bootOnly(label, userData string) {
	t := w.t
	t.Helper()
	in, err := managedboot.DecodeLaunchInput([]byte(boottest.Heredoc(userData, "BOOTINPUT")))
	if err != nil {
		t.Fatal("boot input:", err)
	}
	if in.Label != label {
		t.Fatalf("user data is %s's, not %s's", in.Label, label)
	}
	seedReq := strings.TrimSpace(boottest.Heredoc(userData, "SEEDREQUEST"))
	code, seed := w.post("/api/fleet/enrol/seed", seedReq)
	sum := sha256.Sum256(seed)
	if code != 200 || hex.EncodeToString(sum[:]) != in.Frozen.SeedSHA256 {
		t.Fatalf("seed door: %d", code)
	}
	f := newMBFixture(t)
	f.in = in
	input, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	f.write(managedboot.BootInputPath, append(input, '\n'), 0o600)
	f.write(managedboot.SeedRequestPath, []byte(seedReq+"\n"), 0o600)
	f.write("/var/lib/carlos-managed-boot/seed", seed, 0o700)
	for _, p := range []string{"user-data.txt", "user-data.txt.i", "scripts/part-001", "obj.pkl"} {
		f.write("/var/lib/cloud/instances/i-0abc/"+p, []byte(userData), 0o600)
	}
	keyDoor := &obKeyDoorLog{next: w.ts.Client().Transport}
	client := *w.ts.Client()
	client.Transport = keyDoor
	f.client = &client
	f.dir = w.store
	f.store.Store = w.store
	f.openStoreFn = func(env map[string]string) (release.Store, error) {
		if env["CARLOS_TUNNEL_URL"] != "https://"+mbtTunnelHost || len(env["CARLOS_TUNNEL_TOKEN"]) != 64 {
			return nil, errors.New("store door opened without the committed tunnel")
		}
		return w.store, nil
	}
	b := &obBox{label: label, f: f, keys: &mbKeyBucket{Store: w.bucket}, keyDoor: keyDoor}
	if w.keyBucket != nil {
		w.keyBucket(label, b.keys)
	}
	f.fleetStore = func(context.Context, map[string]string) (release.Store, error) { return b.keys, nil }
	w.boxes[label] = b
	if label == "box-1" {
		w.obBox = b
	}
	if err = f.boot(""); err != nil {
		t.Fatalf("managed boot %s: %v (crumbs %v, logs %v)", label, err, f.crumbs, f.logs)
	}
}

func (w *oneBoxWorld) post(path, body string) (int, []byte) {
	w.t.Helper()
	resp, err := w.ts.Client().Post(w.ts.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// box is label's box; fatal before it booted.
func (w *oneBoxWorld) box(label string) *obBox {
	w.t.Helper()
	b := w.boxes[label]
	if b == nil {
		w.t.Fatalf("%s has not booted", label)
	}
	return b
}

// hostEnv is box-1's committed host.env.
func (w *oneBoxWorld) hostEnv() map[string]string { return w.hostEnvFor("box-1") }

// hostEnvFor is label's committed host.env.
func (w *oneBoxWorld) hostEnvFor(label string) map[string]string {
	w.t.Helper()
	raw, err := os.ReadFile(w.box(label).f.path(managedboot.HostEnvPath))
	if err != nil {
		w.t.Fatal(err)
	}
	env := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			env[k] = v
		}
	}
	return env
}

// agent is box-1's agent (agentFor).
func (w *oneBoxWorld) agent() { w.agentFor("box-1") }

// agentFor is label's agent after the boot queued its edge: the managed
// join against the root door, the prober and the box edge with the join's
// admission hooks, as runAgent wires them, and its channel to the hub.
func (w *oneBoxWorld) agentFor(label string) {
	t := w.t
	t.Helper()
	b := w.box(label)
	st, err := os.Stat(b.f.path(managedboot.RootAdmissionDir))
	if err != nil {
		t.Fatal("root admission directory:", err)
	}
	b.door = obRootDoor{root: b.f.root, owner: managedboot.RootOwner{UID: os.Getuid(), GID: int(st.Sys().(*syscall.Stat_t).Gid)}, units: &obUnits{running: map[string]bool{}}}
	b.join = newManagedJoinAt(context.Background(), b.f.root, b.door, func(string, ...any) {})
	if b.join == nil || b.join.refused || !b.join.Joining() {
		t.Fatalf("join %s: %+v", label, b.join)
	}
	env := w.hostEnvFor(label)
	p := managedProberFor(b.join)
	p.getenv = func(k string) string { return env[k] }
	p.readCreds = func() ([]byte, error) { return os.ReadFile(b.f.path(managedboot.CredentialsPath)) }
	b.reg = openTestRegistry(t)
	// The production start path's backend as the agent configures it on a
	// fleet box: the pools this box serves and the fleet bucket the
	// instance lease lives in (host.env), reached through the fake S3.
	// Each box takes leases as itself, as each box's process does.
	self := hafresh.Self{Ref: label, IID: "i-" + label, Account: "123456789012", Region: "eu-west-1", Boot: "boot-" + label}
	b.pools = w.pools
	if b.pools == nil {
		b.pools = provision.ParseBoxPools(env["CARLOS_POOLS"])
	}
	served := provision.ReconcileConfig{Pools: b.pools}.ServedPools()
	b.eb = &activator.ExecBackend{
		ServedPools:   func() edgesfile.PoolEvidence { return served },
		Cfg:           activator.Config{Bucket: env["CARLOS_HIBERNATE_BUCKET"], Region: env["CARLOS_HIBERNATE_REGION"], Prefix: env["CARLOS_HIBERNATE_PREFIX"]},
		LeaseIdentity: &self,
	}
	b.leases = map[string]activator.Lease{}
	// A unit still running when the test ends keeps its lease, whose
	// renewer would outlive the test: release them all at cleanup (before
	// the fake S3 closes, which was registered first).
	t.Cleanup(func() {
		b.mu.Lock()
		held := b.leases
		b.leases = map[string]activator.Lease{}
		b.mu.Unlock()
		for _, l := range held {
			_ = l.Release(context.Background())
		}
	})
	b.svc = activator.New(activator.Config{}, b.eb, b.reg)
	if b.edge, err = edge.New(b.reg, b.svc); err != nil {
		t.Fatal(err)
	}
	b.join.bind(b.svc, b.eb)(b.edge)
	edge.WithManagedProbe(p)(b.edge)
	w.dial(label)
}

// heartbeat is box-1's status tick (heartbeatFor).
func (w *oneBoxWorld) heartbeat(at time.Time) string { return w.heartbeatFor("box-1", at) }

// heartbeatFor is label's status tick, published to the console's store
// under its own label: managedStatusRoutes as statusTick calls it, so
// root's hold id and held_active (from the box's door) are read before
// the box's registry counts, and the box's own key status file is read
// by managedKeyHeartbeat. It returns the managed_key code.
func (w *oneBoxWorld) heartbeatFor(label string, at time.Time) string {
	w.t.Helper()
	b := w.box(label)
	prevRoot, prevOwner, prevHold := managedKeyStatusRoot, managedKeyStatusOwner, managedHoldHeartbeat
	managedKeyStatusRoot, managedKeyStatusOwner = b.f.root, os.Getuid()
	managedHoldHeartbeat = func(ctx context.Context) (string, *int) { return managedHoldHeartbeatFrom(ctx, b.door) }
	routes, stamp, err := managedStatusRoutes(w.ctx, b.reg)
	beat := status.Box{Label: label, GeneratedAt: at, Routes: status.CollectBox(routes, status.Probes{}, at).Routes,
		Metrics: &status.BoxMetrics{Release: w.stable, RootfsReady: true, Tunnel: "connected"}}
	stamp(&beat) // reads the key status file
	managedKeyStatusRoot, managedKeyStatusOwner, managedHoldHeartbeat = prevRoot, prevOwner, prevHold
	if err != nil {
		w.t.Fatal(err)
	}
	raw, _ := json.Marshal(beat)
	k := "fleets/shop/status/boxes/" + label + ".json"
	_, etag, _ := w.store.Get(w.ctx, k)
	if _, err := w.store.Put(w.ctx, k, raw, etag); err != nil {
		w.t.Fatal(err)
	}
	return beat.ManagedKey
}

// startHub is the fleet hub: edge.New on the console's own registry
// file, its static store the deployment store (whose mesh key ArmHomeMap
// loads, the key the hub checks the console's probe and hold MACs with),
// its TunnelHub answering as obHubHost, one reload, and a plain listener
// the boxes dial and the console reaches.
func (w *oneBoxWorld) startHub(pub ed25519.PublicKey) {
	t := w.t
	t.Helper()
	var err error
	if w.hubReg, err = registry.Open(w.regPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.hubReg.Close() })
	if w.hubEdge, err = edge.New(w.hubReg, nil); err != nil {
		t.Fatal(err)
	}
	w.hubEdge.EnableStatic(w.store, pub, t.TempDir())
	w.hubTunnels = edge.NewTunnelHub(obHubHost, nil)
	w.hubEdge.EnableTunnels(w.hubTunnels)
	if w.hubEdge.ArmHomeMap() == nil {
		t.Fatal("the hub has no home map")
	}
	w.hubEnv = map[string]string{"CARLOS_TUNNEL_HOST": obHubHost, "CARLOS_DATA_DIR": t.TempDir()}
	// The edge's Reload asks the process environment whether it is the hub
	// (HubArmed); the boxes' edges have no TunnelHub, so it is the hub's
	// answer only.
	t.Setenv("CARLOS_TUNNEL_HOST", obHubHost)
	if err = w.hubReload(); err != nil {
		t.Fatal(err)
	}
	w.hubSrv = httptest.NewServer(w.hubEdge)
	t.Cleanup(w.hubSrv.Close)
}

// hubReload is the hub's pass and reload, as its agent runs them: its
// provisioning pass (provision.Reconcile with BoxProvisionConfig, which
// mints the fleet's forward rows from the records), then edge.Reload,
// which reads the fleet channel credentials and FleetChannelsHeld and
// installs both with SetFleetAuth. The hub's held set and routes change
// nowhere else. While w.hubReloadErr is set it fails and changes nothing,
// as a hub whose reload fails keeps serving its last state.
func (w *oneBoxWorld) hubReload() error {
	if w.hubReloadErr != nil {
		return w.hubReloadErr
	}
	cfg := BoxProvisionConfig(w.hubReg, func(k string) string { return w.hubEnv[k] }, nil, nil)
	if err := provision.Reconcile(w.ctx, w.store, w.hubReg, cfg); err != nil {
		return err
	}
	return w.hubEdge.Reload()
}

// dial connects label's channel to the hub as the agent's tunnel loop
// does (tunnelclient.Loop with the box's committed name and token, the
// handler fleetChannelHandler-wrapped) and waits until the hub serves it.
// The hub reloads first, so it knows the box's credentials.
func (w *oneBoxWorld) dial(label string) {
	t := w.t
	t.Helper()
	b := w.box(label)
	if err := w.hubReload(); err != nil && w.hubReloadErr == nil {
		t.Fatalf("hub reload: %v", err)
	}
	env := w.hostEnvFor(label)
	name := "shop/" + label
	if env["CARLOS_TUNNEL_NAME"] != "" && env["CARLOS_TUNNEL_NAME"] != name {
		t.Fatalf("%s tunnel name %q", label, env["CARLOS_TUNNEL_NAME"])
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tunnelclient.Loop(ctx, tunnelclient.Config{URL: w.hubSrv.URL, Name: name, Token: env["CARLOS_TUNNEL_TOKEN"],
			Handler: fleetChannelHandler(name, w.boxHandler(b)), Logf: func(string, ...any) {}})
	}()
	b.stop = func() { cancel(); <-done }
	t.Cleanup(b.stop)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(10 * time.Second)
	for w.hubTunnels.State(name) != "connected" {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("%s never connected to the hub", label)
		}
	}
}

// setNoHoldBranch makes label answer the hold path 404 (on) or serve it.
func (w *oneBoxWorld) setNoHoldBranch(label string, on bool) {
	w.holdMu.Lock()
	defer w.holdMu.Unlock()
	w.noHoldBranch[label] = on
}

// boxHandler is what label serves down its channel. The probe and the hold
// (the managed-probe marker) go to the box's own edge, whose branches the
// production prober and root door answer; with w.noHoldBranch the hold
// path is a 404 instead. A tenant request stands in for the box's edge and
// activator: it is recorded, and starts the box's row for its host through
// the box's start path (startOn): 200 with X-Carlos-Test-Box naming the
// box, 503 when the start is refused, 404 with no row.
func (w *oneBoxWorld) boxHandler(b *obBox) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get(tunnelclient.ManagedProbeHeader) == "1" {
			w.holdMu.Lock()
			off := w.noHoldBranch[b.label]
			w.holdMu.Unlock()
			if off && r.URL.Path == "/__carlos/managed-hold" {
				rw.WriteHeader(http.StatusNotFound)
				return
			}
			b.edge.ServeHTTP(rw, r)
			return
		}
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		b.mu.Lock()
		b.served = append(b.served, host)
		b.mu.Unlock()
		// A gated request (w.gates) waits here, already on this box's
		// channel, until the test releases it: a request an old bound proxy
		// delivers late. Each gate holds one request.
		w.holdMu.Lock()
		g := w.gates[b.label+"/"+host]
		delete(w.gates, b.label+"/"+host)
		w.holdMu.Unlock()
		if g != nil {
			close(g.arrived)
			select {
			case <-g.release:
			case <-r.Context().Done():
				return
			}
		}
		rw.Header().Set("X-Carlos-Test-Box", b.label)
		rt, err := b.reg.Get(host)
		if err != nil || rt == nil {
			rw.WriteHeader(http.StatusNotFound)
			return
		}
		if err = w.startOn(b.label, *rt); err != nil {
			http.Error(rw, err.Error(), http.StatusServiceUnavailable)
			return
		}
		rw.WriteHeader(http.StatusOK)
	})
}

// startOn is one start of rt on label through the box's start path, as an
// activation runs it: the exec backend's start boundary (tenant admission,
// then the instance's single-writer lease in the fleet bucket, under the
// box's own lease identity), then root's unit start
// (obRootDoor.startUnit). nil means the unit runs and the box holds the
// lease until the unit exits (reconcileFor); a refused root start releases
// the lease at once. A host already running on this box is not started
// again. Safe on the tunnel's goroutines.
func (w *oneBoxWorld) startOn(label string, rt registry.Route) error {
	b := w.boxes[label]
	if b == nil {
		return fmt.Errorf("%s has not booted", label)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.leases[rt.Host] != nil {
		return nil
	}
	l, err := b.eb.Acquire(w.ctx, rt)
	if err != nil {
		return err
	}
	if err = b.door.startUnit(rt.Host); err != nil {
		return errors.Join(err, l.Release(w.ctx))
	}
	b.leases[rt.Host] = l
	return nil
}

// releaseExited releases the lease of every host whose unit exited.
func (w *oneBoxWorld) releaseExited(b *obBox, exited []string) {
	w.t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, host := range exited {
		if l := b.leases[host]; l != nil {
			delete(b.leases, host)
			if err := l.Release(w.ctx); err != nil {
				w.t.Fatalf("%s: release %s: %v", b.label, host, err)
			}
		}
	}
}

// shopRecord is the native app placed on the fleet, unlabelled, in the
// deployment store the box reads through its store door: 2b-2's record,
// in pool shop, which the box serves (the hub forwards no record that
// names a pool, so the n-box tests use shopInstance).
func (w *oneBoxWorld) shopRecord() provision.Record {
	return w.shopRecordIn("shop.example.com", "", "shop")
}

// shopRecordFor is shop.example.com labelled for box label ("" unlabelled),
// as the hub forwards it (shopInstance).
func (w *oneBoxWorld) shopRecordFor(label string) provision.Record {
	return w.shopInstance("shop.example.com", label)
}

// shopInstance is an instance of shop at host, labelled for box label (""
// unlabelled), in no pool: a fleet-placed record the hub forwards.
func (w *oneBoxWorld) shopInstance(host, label string) provision.Record {
	return w.shopRecordIn(host, label, "")
}

// shopRecordIn is shop's record at host, labelled for label, in pool.
func (w *oneBoxWorld) shopRecordIn(host, label, pool string) provision.Record {
	w.t.Helper()
	if _, _, err := w.store.Get(w.ctx, "accounts/"+obAccount+"/account.json"); errors.Is(err, os.ErrNotExist) {
		if _, err = w.store.Put(w.ctx, "accounts/"+obAccount+"/account.json", []byte(`{"id":42,"sqid":"`+obAccount+`","name":"shop","created_at":"2026-11-09T00:00:00Z"}`), ""); err != nil {
			w.t.Fatal(err)
		}
	}
	if err := provision.PutManifest(w.ctx, w.store, obAccount, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.com", Pool: pool}); err != nil {
		w.t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Host: host, Slug: "shop", App: "shop", Account: obAccount, Pool: pool, Region: "fleet/shop", Channel: "stable", CreatedAt: time.Now().UTC()}
	if label != "" {
		rec.FleetBox, rec.FleetBoxAt = label, time.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := provision.CreateRecord(w.ctx, w.store, rec); err != nil {
		w.t.Fatal(err)
	}
	return rec
}

// reconcile is box-1's reconcile (reconcileFor).
func (w *oneBoxWorld) reconcile() { w.reconcileFor("box-1") }

// reconcileFor is provision.Reconcile on label, as its agent runs it; then
// root's view of the box's units follows: a unit whose row is gone stops
// and its lease is released, unless w.unitStuck[label] keeps it running.
func (w *oneBoxWorld) reconcileFor(label string) {
	w.t.Helper()
	b := w.box(label)
	cfg := provision.ReconcileConfig{Region: "fleet/shop", FleetBox: label, Pools: b.pools, DataDir: "/data", Joining: b.join.Joining, Now: time.Now}
	if err := provision.Reconcile(w.ctx, w.store, b.reg, cfg); err != nil {
		w.t.Fatalf("reconcile %s: %v", label, err)
	}
	if w.unitStuck[label] {
		return
	}
	w.releaseExited(b, b.door.units.exitUnits(func(host string) bool {
		rt, _ := b.reg.Get(host)
		return rt != nil || w.stuckHosts[label+"/"+host]
	}))
}

// TestManaged2B2OneBox: create → frozen boot → seed → trade → staged →
// key minted and registered → stable installed → edge queued → joining
// heartbeat and probe → six checks → signed ready.json → agent relays →
// root commits → the native shop record reconciles and may start. Nothing
// is placed or allowed to start before root's record.
func TestManaged2B2OneBox(t *testing.T) {
	w := newOneBoxWorld(t)
	userData := w.createAndLaunch()
	w.bootBox(userData)
	f := w.f
	f.assertSucceeded()
	// Staged and installed: credentials, host.env, identity, the stable
	// binary, the fleet key in host.env, its status ok; the edge queued.
	for _, p := range []string{managedboot.CredentialsPath, managedboot.HostEnvPath, managedboot.IdentityPath, mbStableBinary} {
		if !f.exists(p) {
			t.Fatalf("%s not installed", p)
		}
	}
	if bin, _ := os.ReadFile(f.path(mbStableBinary)); !strings.Contains(string(bin), "stable release "+w.stable) {
		t.Fatalf("stable binary %q", bin)
	}
	env := w.hostEnv()
	if env["CARLOS_SECRETS_KEY"] == "" {
		t.Fatal("no fleet key installed")
	}
	if raw, _, err := w.bucket.Get(w.ctx, managedboot.FleetKeyObject); err != nil || len(raw) == 0 {
		t.Fatal("fleet key object not minted", err)
	}
	if n := f.count("systemctl start --no-block carlos-edge.service"); n != 1 {
		t.Fatalf("edge queued %d times", n)
	}
	if out := w.show(); len(out.Boxes) != 1 || out.Boxes[0].State != "joining" {
		t.Fatalf("after trade: %+v", out.Boxes)
	}

	w.agent()
	rec := w.shopRecord()
	// The route Reconcile mints for the record (provision.RouteFor, its one
	// definition): the start attempt made before and after admission.
	rt := provision.RouteFor(rec, "/data", "", false, nil)
	// Joining: nothing placed, nothing may start.
	w.reconcile()
	if got, _ := w.reg.Get(rec.Host); got != nil {
		t.Fatal("placed before root's record")
	}
	w.startRefused(rt)

	// A minute of joining: heartbeat and probe from the box itself.
	at := w.now.Add(time.Minute)
	if key := w.heartbeat(at); key != managedboot.KeyStatusOK {
		t.Fatalf("heartbeat managed_key %q", key)
	}
	w.pass(at)
	w.pass(at.Add(10 * time.Second))
	out := w.show()
	if out.Boxes[0].State != "ready" || out.Operation == nil || out.Operation.State != "done" || out.Operation.Outcome != "success" {
		t.Fatalf("console: %+v %+v", out.Boxes, out.Operation)
	}
	for name, c := range out.Boxes[0].Checks {
		if c.State != "pass" {
			t.Fatalf("check %s: %+v", name, c)
		}
	}
	if w.hubHits.Load() == 0 || len(w.s3.objects) != 0 {
		t.Fatalf("probe: %d hub requests, %d objects left", w.hubHits.Load(), len(w.s3.objects))
	}
	// Still joining until the agent relays and root commits.
	w.reconcile()
	if got, _ := w.reg.Get(rec.Host); got != nil || !w.join.Joining() {
		t.Fatal("placed before root's record")
	}
	w.startRefused(rt)

	// The agent's ready leg: one read through the store door, relayed to
	// root, which verifies and commits.
	if !w.join.readyLeg(w.ctx, w.store, time.Now(), 1, true) {
		t.Fatal("ready leg did not admit")
	}
	if managed, admitted, err := w.door.ManagedAdmission(w.ctx); !managed || !admitted || err != nil {
		t.Fatalf("root admission: %v %v %v", managed, admitted, err)
	}
	if !f.exists(managedboot.AdmittedMarker) {
		t.Fatal("no admitted marker")
	}
	w.reconcile()
	got, err := w.reg.Get(rec.Host)
	if err != nil || got == nil || !got.Provisioned {
		t.Fatalf("shop not placed after admission: %+v %v", got, err)
	}
	if !w.svc.TenantAdmitted() || !w.eb.TenantStartAllowed(*got) {
		t.Fatal("start still refused after admission")
	}
	if got.Host != rt.Host || got.Pool != rt.Pool || got.Provisioned != rt.Provisioned || got.Kind != rt.Kind {
		t.Fatalf("minted route %+v differs from the attempted one %+v", got, rt)
	}
	// The same start attempt now reaches the start boundary and succeeds:
	// the instance's single-writer lease is taken in the fleet bucket.
	w.s3.take()
	l, err := w.eb.Acquire(w.ctx, *got)
	if err != nil || l == nil {
		t.Fatalf("start after admission: %v", err)
	}
	if calls := w.s3.take(); len(calls) == 0 {
		t.Fatal("the start path never reached the lease")
	}
	if err = l.Release(w.ctx); err != nil {
		t.Fatal(err)
	}
}

// startRefused is the workload-start invariant on a joining box: the start
// attempt is refused with ErrTenantAdmission and never reaches the lease
// (no fleet-bucket request), so no instance can start before root's record.
func (w *oneBoxWorld) startRefused(rt registry.Route) {
	w.t.Helper()
	w.s3.take()
	if l, err := w.eb.Acquire(w.ctx, rt); l != nil || !errors.Is(err, activator.ErrTenantAdmission) {
		w.t.Fatalf("start allowed while joining: %v", err)
	}
	if calls := w.s3.take(); len(calls) != 0 {
		w.t.Fatalf("a joining box reached the start boundary: %v", calls)
	}
}

// TestManaged2B2KeyFailureStatus: the fleet bucket already holds a malformed
// key object. The box's real key step loads it, installs no key and records
// object_invalid; the agent's heartbeat carries it; the console fails
// storage with the key reason, writes no ready object, and the deadline
// cleans the box up with its one console-output read.
func TestManaged2B2KeyFailureStatus(t *testing.T) {
	w := newOneBoxWorld(t)
	userData := w.createAndLaunch()
	if _, err := w.bucket.Put(w.ctx, managedboot.FleetKeyObject, []byte(`{"schema":1,"fleet":"shop","public":"not a key"}`), ""); err != nil {
		t.Fatal(err)
	}
	w.bootBox(userData)
	if env := w.hostEnv(); env["CARLOS_SECRETS_KEY"] != "" {
		t.Fatal("a key was installed from a malformed object")
	}
	w.agent()
	at := w.now.Add(time.Minute)
	if key := w.heartbeat(at); key != managedboot.KeyStatusObjectInvalid {
		t.Fatalf("heartbeat managed_key %q", key)
	}
	w.pass(at)
	out := w.show()
	if out.Boxes[0].State != "joining" || out.Boxes[0].Checks["storage"].State != "fail" || !strings.Contains(out.Boxes[0].Checks["storage"].Reason, "is not valid") {
		t.Fatalf("show: %+v", out.Boxes)
	}
	if _, _, err := w.store.Get(w.ctx, "fleets/shop/boxes/box-1/ready.json"); err == nil {
		t.Fatal("ready object written for a box whose key failed")
	}
	if !w.join.Joining() {
		t.Fatal("admitted")
	}
	deadline := w.now.Add(20 * time.Minute)
	w.pass(deadline)
	w.pass(deadline.Add(15 * time.Second))
	out = w.show()
	if out.Boxes[0].LastError != "managed_readiness_timeout" || w.cloud.Calls()["ConsoleOutput"] != 1 || w.cloud.Calls()["Terminate"] != 1 || out.Boxes[0].Boot == "" {
		t.Fatalf("deadline: %+v %v", out.Boxes, w.cloud.Calls())
	}
}
