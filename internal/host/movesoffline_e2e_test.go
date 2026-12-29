//go:build linux

package host

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/moves/offlinerun"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/schedule"
	"github.com/carlosframework/platform/internal/status"
)

// The offline operator move end to end (Task 8 of docs/superpowers/plans/
// 2026-10-20-offline-operator-move.md): the console's real doors, in
// process, driven in the operator's order (start, seal, flip, open, finish),
// and two boxes in two regions, each ticked between the door calls in the
// agent's order (reconcileSerializedWith, the edges-file write, movesPass).
//
// Production wiring throughout: console.NewServer over the deployment store
// with an operator's CLI token; per box newMovesWorker armed by armOffline,
// a real registry and data directory, a real activator.Service, the
// production edges-file writer fed the identity edgesFileLoop builds from
// the box's own environment, the production build-state carry
// (moveCarry(newBuildStates)), a real litestream replica in data-ie written
// through lease.ReplicateWithLease, leasetest's S3 server for data-ie and
// data-uk, and the exec backend's real launch composition, restore and
// lease take.
//
// The fakes, and why:
//   - the activator's wake backend (fakeWakeBackend), which only the fence
//     needs, as the plan allows; the real ExecBackend does every lease take
//     and the restore;
//   - the operator page (sealWorld.arm's Page records instead of writing
//     the outbox), so the test can say no page fired;
//   - the box status snapshots, written before the move as each box's
//     status loop would (CollectBox with the box's offline move facts, then
//     status.WriteBox), because the console's fleet read joins them and no
//     status loop runs in a test;
//   - the reconcile Layout intent (offBox.reconcile names flat or nested)
//     instead of mintLayoutIntentWith, as T3 to T5's worlds do;
//   - the source's config.env is rendered once by RenderHeld before the
//     seal, standing in for config sync's render at rest;
//   - the agent process environment: both boxes live in one test process,
//     and the launch composer (childEnv) reads os.Environ(), so each box's
//     LaunchLayers runs with that box's own agent variables swapped into
//     the process environment for the call (withAgentEnv). That is what a
//     separate carlos-edge process per box gives production.
//   - for the nested source only, T5's raw-directory stand-in for the bind
//     mount (the fixture's mount is a symlink the nested reader refuses).

const e2eAddr = "ops@example.com"

// The agent environments of the two boxes: the variables measured on dev
// and flagship that differ from box to box (97f541f2). Each box's launch
// composer sees its own.
var (
	e2eIEAgentEnv = map[string]string{
		"SYSTEMD_EXEC_PID":      "1101",
		"MEMORY_PRESSURE_WATCH": "/sys/fs/cgroup/system.slice/carlos-edge.service/memory.pressure",
		"INVOCATION_ID":         "0f0e0d0c0b0a09080706050403020100",
		"AWS_REGION":            sealIERegion,
		"STATUS_BOX_REGION":     sealIERegion,
		"PLATFORM_EDGE_IPS":     "192.0.2.10",
	}
	e2eUKAgentEnv = map[string]string{
		"SYSTEMD_EXEC_PID":      "2202",
		"MEMORY_PRESSURE_WATCH": "/sys/fs/cgroup/system.slice/carlos-edge.service/memory.pressure.uk",
		"INVOCATION_ID":         "00010203040506070809",
		"AWS_REGION":            sealUKRegion,
		"STATUS_BOX_REGION":     sealUKRegion,
		"PLATFORM_EDGE_IPS":     "198.51.100.20,198.51.100.21",
	}
)

// envSwapMu serializes the agent-environment swap: the composer is called
// from one goroutine at a time in this test, and the lock keeps it so.
var envSwapMu sync.Mutex

// withAgentEnv runs compose with env as the process's agent environment,
// restored after the call.
func withAgentEnv(env map[string]string, compose func(registry.Route) (map[string]string, map[string]bool, []string, error)) func(registry.Route) (map[string]string, map[string]bool, []string, error) {
	return func(rt registry.Route) (map[string]string, map[string]bool, []string, error) {
		envSwapMu.Lock()
		defer envSwapMu.Unlock()
		type prev struct {
			v  string
			ok bool
		}
		old := map[string]prev{}
		for k, v := range env {
			pv, ok := os.LookupEnv(k)
			old[k] = prev{pv, ok}
			os.Setenv(k, v)
		}
		defer func() {
			for k, p := range old {
				if p.ok {
					os.Setenv(k, p.v)
				} else {
					os.Unsetenv(k)
				}
			}
		}()
		return compose(rt)
	}
}

// recordingStore is the deployment store every party uses (the console and
// both boxes), logging each write in order.
type recordingStore struct {
	*release.DirStore
	mu     sync.Mutex
	writes []string // "put <key>" or "delete <key>"
}

func (r *recordingStore) note(op, key string) {
	r.mu.Lock()
	r.writes = append(r.writes, op+" "+key)
	r.mu.Unlock()
}

func (r *recordingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	r.note("put", key)
	return r.DirStore.Put(ctx, key, body, ifMatch)
}

func (r *recordingStore) PutFrom(ctx context.Context, key string, body io.ReadSeeker, size int64, ifMatch string) (string, error) {
	r.note("put", key)
	return r.DirStore.PutFrom(ctx, key, body, size, ifMatch)
}

func (r *recordingStore) Delete(ctx context.Context, key string) error {
	r.note("delete", key)
	return r.DirStore.Delete(ctx, key)
}

func (r *recordingStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	r.note("delete", key)
	return r.DirStore.DeleteIfMatch(ctx, key, etag)
}

func (r *recordingStore) mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.writes)
}

func (r *recordingStore) since(m int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.writes[m:]...)
}

// e2eView is the part of the console's status view the test drives by.
type e2eView struct {
	State   string                 `json:"state"`
	ID      string                 `json:"id"`
	Next    string                 `json:"next"`
	Waiting string                 `json:"waiting"`
	Failed  bool                   `json:"failed"`
	Last    *provision.MoveOutcome `json:"last"`
}

// e2eWorld is shop.example.com at home on ie-box (data-ie) with uk-box
// (data-uk) in uk, the console's doors over the same store.
type e2eWorld struct {
	*landWorld
	t     *testing.T
	srv   *console.Server
	rs    *recordingStore
	base  string // the doors' base URL
	token string
	// mint is one more CLI token for the operator, as another login.
	mint func() string
	ieEB *activator.ExecBackend // ie-box's real lease take and restore

	id        string
	recBefore map[string]any
	storeMark int
	bucketsAt map[string]map[string]bool // bucket -> key@version seen before the move
	// The source's files tree and env/config bytes, before the move.
	srcTree               map[string]string
	srcEnvRaw, srcCfgRaw  []byte
	srcFiles, srcEnv, cfg string
	srcTimers             map[string]registry.Timer
	rows                  int
	// pool is uk-pool when the world has one (landOpts.poolBox): a box in
	// uk that serves only cohort1, ticked beside the others.
	pool *offBox
	// deaths are the agents armed to stop at a crash point (dieWhen), and
	// stops the points agents stopped at.
	deaths map[*offBox]*e2eDeath
	stops  []string
	// recordByHand: the scene writes the record without running every box, so
	// a box's row may be older than the record, and tickAt does not check for
	// one writer.
	recordByHand bool
}

// boxes are the world's boxes in the order they tick.
func (w *e2eWorld) boxes() []*offBox {
	out := []*offBox{w.ie, w.uk}
	if w.pool != nil {
		out = append(out, w.pool)
	}
	return out
}

func newE2EWorld(t *testing.T, opts landOpts) *e2eWorld {
	t.Helper()
	ctx := context.Background()
	t.Setenv("CARLOS_HOST_CLAIM", "")
	// The test process's own values of the agent variables, so each box's
	// swap is visibly its own and the process value is restored after.
	for k := range e2eIEAgentEnv {
		t.Setenv(k, "test-process")
	}

	// The data buckets over the S3 wire protocol, on loopback.
	fake := leasetest.NewVersionedBucket()
	fake.AddBucket(sealIE)
	fake.AddBucket(sealUK)
	h, _ := leasetest.NewS3Server(fake)
	s3srv := httptest.NewServer(h)
	t.Cleanup(s3srv.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", s3srv.URL)

	// One deployment store for everyone, recording every write.
	rs := &recordingStore{DirStore: release.NewDirStore(t.TempDir())}

	// The keys: the deployment's secrets key (the console's public half,
	// each box's private half) and the release key.
	keyB64, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(keyB64, "test key")
	if err != nil {
		t.Fatal(err)
	}
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	relPriv, err := release.ParseSigningKey(seed, "test")
	if err != nil {
		t.Fatal(err)
	}
	relPub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}

	// The console: an operator, its CLI token, the ops account owning app.
	dir := t.TempDir()
	cst, err := console.Open(filepath.Join(dir, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	if srv, err = console.NewServer(console.Config{Origin: ts.URL, Keymail: "http://keymail.invalid",
		Registry: filepath.Join(dir, "registry.db"), Releases: rs, ReleasePub: relPub, Key: relPriv, AppScheme: "http",
		HomeRegion: "ie", SecretsPub: base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())}, cst); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := cst.AddMember(console.OpsAccountID, e2eAddr, console.RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	if err := cst.SetOperator(e2eAddr, true); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "app", e2eAddr, now); err != nil {
		t.Fatal(err)
	}
	userCode, deviceCode, err := cst.NewCLIAuth("ops@laptop", "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.ApproveCLIAuth(userCode, e2eAddr, now); err != nil {
		t.Fatal(err)
	}
	_, token, _, err := cst.PollCLIAuth(deviceCode, now)
	if err != nil || token == "" {
		t.Fatalf("no CLI token: %v", err)
	}

	// The deployment: the ops account, app's manifest and the instance's
	// record at home.
	wd := &offWorld{t: t, s: rs, acct: release.OpsAccount, now: now}
	if opts.judged || opts.lifetime {
		wd.judge = provision.NewLifetimeJudge()
	}
	if _, _, err := rs.Get(ctx, domains.AccountManifestKey(wd.acct)); errors.Is(err, os.ErrNotExist) {
		manifest, _ := json.Marshal(map[string]any{"id": console.OpsAccountID, "sqid": wd.acct, "name": "ops", "created_at": now})
		if _, err := rs.Put(ctx, domains.AccountManifestKey(wd.acct), manifest, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := provision.PutManifest(ctx, rs, wd.acct, "app", provision.Manifest{Schema: 1, App: "app", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	switch {
	case opts.lifetime:
		wd.createLifetime(offHost, 1)
	case opts.incarnation > 0:
		wd.createAt(offHost, opts.incarnation)
	default:
		wd.create(offHost)
	}

	// The boxes. ie-box is the home's one box; uk-box is uk's.
	sw := &sealWorld{offWorld: wd, fake: fake, keyB64: keyB64, priv: priv}
	sw.ie = sw.sourceBox("ie-box")
	sw.ie.env["CARLOS_HIBERNATE_REGION"] = sealIERegion
	sw.uk = sw.box("uk-box", "uk", map[string]string{"CARLOS_HIBERNATE_BUCKET": sealUK, "CARLOS_SECRETS_KEY": keyB64,
		"CARLOS_HIBERNATE_REGION": sealUKRegion, "CARLOS_RELEASE_PUBKEY": pubB64})
	lw := &landWorld{t: t, sw: sw, wd: wd, s3: &landS3{f: fake}, ie: sw.ie, uk: sw.uk, opts: opts, relPriv: relPriv}
	shipVersion(t, rs, wd.acct, "app", sealVersion)
	shipVersion(t, rs, wd.acct, "app", "v2")
	lw.promote(sealVersion)
	lw.bundle(landStore)
	lw.ukEB = &activator.ExecBackend{ServedPools: testSharedPoolEvidence, DataDir: lw.uk.dd, OptDir: lw.uk.opt, Region: "uk"}
	lw.arm(lw.uk)
	w := &e2eWorld{landWorld: lw, t: t, srv: srv, rs: rs, base: ts.URL + "/api/cli/apps/" + wd.acct + "/app/instances/" + offHost + "/move/offline", token: token}
	w.mint = func() string {
		t.Helper()
		at := time.Now()
		userCode, deviceCode, err := cst.NewCLIAuth("ops@laptop", "127.0.0.1", at)
		if err != nil {
			t.Fatal(err)
		}
		if err := cst.ApproveCLIAuth(userCode, e2eAddr, at); err != nil {
			t.Fatal(err)
		}
		_, token, _, err := cst.PollCLIAuth(deviceCode, at)
		if err != nil || token == "" {
			t.Fatalf("no CLI token: %v", err)
		}
		return token
	}
	if opts.poolBox {
		w.pool = sw.box("uk-pool", "uk", map[string]string{"CARLOS_HIBERNATE_BUCKET": sealUK, "CARLOS_SECRETS_KEY": keyB64,
			"CARLOS_HIBERNATE_REGION": sealUKRegion, "CARLOS_RELEASE_PUBKEY": pubB64, "CARLOS_POOLS": "cohort1"})
	}

	// The source box's production build-state carry, and each box's launch
	// composer under its own agent environment.
	ie := lw.ie
	bs, bsErr := newBuildStates(&activator.Config{Bucket: sealIE, Region: sealIERegion, Prefix: sealPrefix}, ie.reg, ie.opt)
	ie.w.cfg.CarryRequest = moveCarry(bs, bsErr)
	ie.w.cfg.LaunchLayers = withAgentEnv(e2eIEAgentEnv, ie.w.cfg.LaunchLayers)
	lw.uk.w.cfg.LaunchLayers = withAgentEnv(e2eUKAgentEnv, lw.ukEB.LaunchLayers)
	w.ieEB = &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: activator.Config{Bucket: sealIE, Region: sealIERegion, Prefix: sealPrefix}, DataDir: ie.dd, OptDir: ie.opt}

	// The source at rest, as a box that has served it: rows replicated in
	// two sessions, then a tail the stop never checkpointed.
	sw.instance(ie) // rows 0..19, replicated
	db := sw.dbPath(ie)
	sw.writeRows(ie, db, 20, 25, true)
	sw.writeRows(ie, db, 25, 30, false)
	w.rows = 30
	w.srcFiles, w.srcEnv, w.cfg = filepath.Join(ie.dd, offHost), filepath.Join(ie.dd, offHost+".env"), filepath.Join(ie.dd, offHost+".config.env")
	if opts.nested {
		raw := sw.nest(ie)
		w.srcFiles, w.srcEnv, w.cfg = filepath.Join(raw, offHost), filepath.Join(raw, offHost+".env"), filepath.Join(raw, offHost+".config.env")
		for _, name := range []string{"launch.run.json", "launch.seed.json", "launch.gen.7.json"} {
			writeFile(t, filepath.Join(raw, name), "{}")
		}
		// T5's stand-in for the bind mount: the same two files, composed by
		// the same code, from the raw instance directory.
		ie.w.cfg.LaunchLayers = withAgentEnv(e2eIEAgentEnv, func(rt registry.Route) (map[string]string, map[string]bool, []string, error) {
			rt.DBPath, rt.Socket = provision.DefaultDBPath(raw, rt.Host), filepath.Join(provision.SocketDir, rt.Host+".sock")
			return (&activator.ExecBackend{ServedPools: testSharedPoolEvidence, DataDir: raw}).LaunchLayers(rt)
		})
	}
	if opts.noFiles {
		if err := os.RemoveAll(w.srcFiles); err != nil {
			t.Fatal(err)
		}
	}
	lw.srcFiles, lw.srcEnv, lw.srcConfig = w.srcFiles, w.srcEnv, w.cfg

	// Both boxes published as their loops publish them, and their status
	// snapshots.
	w.tickAll()
	w.reportStatus()
	if !ie.lists(offHost) || lw.uk.lists(offHost) {
		t.Fatal("fixture: ie-box must serve the host and uk-box must not")
	}
	return w
}

// reportStatus writes each box's status snapshot as its status loop does:
// CollectBox over the box's rows with p.OfflineMove from the loop's own
// probe (offlineMoveFactsProbe, #339), with the box's worker armed for the
// call, under the box's name. The loop's assignment is checked first
// (requireStatusLoopReportsOfflineFacts), so the snapshots are the loop's.
// Every box reports, the pool box among them (#413), since the console's
// fleet read sees all of them.
func (w *e2eWorld) reportStatus() {
	w.t.Helper()
	requireStatusLoopReportsOfflineFacts(w.t)
	if os.Geteuid() == 0 {
		w.t.Skip("the offline move facts are never read as root")
	}
	prev := armedMovesWorker.Load()
	defer armedMovesWorker.Store(prev)
	for _, b := range w.boxes() {
		routes, err := b.reg.List()
		if err != nil {
			w.t.Fatal(err)
		}
		armedMovesWorker.Store(b.w)
		var p status.Probes
		p.OfflineMove = offlineMoveFactsProbe(routes)
		box := status.CollectBox(routes, p, time.Now())
		box.Label = b.name
		if err := status.WriteBox(context.Background(), w.rs, box); err != nil {
			w.t.Fatal(err)
		}
	}
}

// requireStatusLoopReportsOfflineFacts: statusLoop sets p.OfflineMove from
// offlineMoveFactsProbe over the tick's routes. No test can run the loop
// itself, so the E2E reads it: without the assignment no box would report
// a live link and the doors would refuse nothing.
func requireStatusLoopReportsOfflineFacts(t *testing.T) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "statusLoop" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
				return true
			}
			sel, ok := as.Lhs[0].(*ast.SelectorExpr)
			call, isCall := as.Rhs[0].(*ast.CallExpr)
			if !ok || !isCall || sel.Sel.Name != "OfflineMove" || len(call.Args) != 1 {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "offlineMoveFactsProbe" {
				if arg, ok := call.Args[0].(*ast.Ident); ok && arg.Name == "routes" {
					found = true
				}
			}
			return true
		})
	}
	if !found {
		t.Fatal("statusLoop does not set p.OfflineMove = offlineMoveFactsProbe(routes): no box reports its live links")
	}
}

// publish is one pass of edgesFileLoop on b: the identity it builds at arm
// from the box's own environment, the capability from the box's armed
// worker, through the production writer, with the box's lifetimes switch
// read as runAgent reads it (lifetimes := boxJudge != nil): a box judging
// lifetimes publishes each row's (incarnation, serving_seq).
func (w *e2eWorld) publish(b *offBox) {
	w.t.Helper()
	sharedPool, inbound, namedPools := edgesFileEligibility(b.getenv)
	aws := sealIERegion
	if b.region == "uk" {
		aws = sealUKRegion
	}
	ident := edgesFile{
		Box: b.name, BoxID: b.name, Region: aws, Placement: b.region,
		DataBucket:            strings.TrimSpace(b.getenv("CARLOS_HIBERNATE_BUCKET")),
		DataBucketRegion:      strings.TrimSpace(b.getenv("CARLOS_HIBERNATE_REGION")),
		HibernationConfigured: strings.TrimSpace(b.getenv("CARLOS_HIBERNATE_BUCKET")) != "",
		ServesSharedPool:      sharedPool,
		AcceptsInbound:        inbound,
		NamedPools:            namedPools,
		SecretsKeyFP:          edgesFileSecretsFP(b.getenv),
		Capabilities:          withOfflineCapability(edgesFileCapabilities(b.getenv), b.w.cfg.OfflineCapable && b.w.cfg.Offline != nil),
	}
	if err := edgesFileWriteClaims(context.Background(), w.wd.s, b.reg, ident, "192.0.2.1", &b.last, false, nil, b.w.cfg.Judge != nil, nil, nil); err != nil {
		w.t.Fatal(err)
	}
}

// tick is the agent's order on one box: reconcile, the edges file, the
// moves pass. The boxes' clock is the wall clock, which the doors judge
// report freshness by.
func (w *e2eWorld) tick(b *offBox) {
	w.t.Helper()
	w.tickAt(b, time.Now())
}

// tickAt is tick with the boxes' clock reading at. An agent that stopped in it
// (dieWhen) is started again. Whatever happened, the instance has one writer
// at most (not checked in a recordByHand scene).
func (w *e2eWorld) tickAt(b *offBox, at time.Time) {
	w.t.Helper()
	w.setBoxClock(at)
	b.reconcile()
	w.publish(b)
	b.pass()
	if d := w.deaths[b]; d != nil && d.at != "" {
		w.stops = append(w.stops, d.at)
		w.startAgent(b)
	}
	if !w.recordByHand {
		w.requireOneWriter()
	}
}

func (w *e2eWorld) setBoxClock(at time.Time) {
	w.wd.mu.Lock()
	w.wd.now = at
	w.wd.mu.Unlock()
}

func (w *e2eWorld) tickAll() {
	w.t.Helper()
	for _, b := range w.boxes() {
		w.tick(b)
	}
}

// door posts to one of the doors (verb "" is start).
func (w *e2eWorld) door(verb, body string) (int, string) {
	w.t.Helper()
	u := w.base
	if verb != "" {
		u += "/" + verb
	}
	return w.do(http.MethodPost, u, body)
}

func (w *e2eWorld) do(method, u, body string) (int, string) {
	w.t.Helper()
	return w.doAs(w.token, method, u, body)
}

// doAs is do with the CLI token given.
func (w *e2eWorld) doAs(token, method, u, body string) (int, string) {
	w.t.Helper()
	req, err := http.NewRequest(method, u, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func (w *e2eWorld) decode(out string) e2eView {
	w.t.Helper()
	var v e2eView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		w.t.Fatalf("%v in %s", err, out)
	}
	return v
}

// accept posts a verb and wants the door's 202 with the state.
func (w *e2eWorld) accept(verb, body, wantState string) e2eView {
	w.t.Helper()
	code, out := w.door(verb, body)
	if code != http.StatusAccepted {
		w.t.Fatalf("%s = %d %s", verbName(verb), code, out)
	}
	v := w.decode(out)
	if v.State != wantState {
		w.t.Fatalf("%s: state %q, want %q (%s)", verbName(verb), v.State, wantState, out)
	}
	return v
}

func verbName(v string) string {
	if v == "" {
		return "start"
	}
	return v
}

func (w *e2eWorld) status() e2eView {
	w.t.Helper()
	code, out := w.do(http.MethodGet, w.base, "")
	if code != http.StatusOK {
		w.t.Fatalf("status = %d %s", code, out)
	}
	return w.decode(out)
}

// until ticks both boxes, then reads the status view, until ok says the
// step has reported.
func (w *e2eWorld) until(what string, ok func(e2eView) bool) e2eView {
	w.t.Helper()
	var v e2eView
	for range 6 {
		w.tickAll()
		if v = w.status(); ok(v) {
			return v
		}
	}
	w.t.Fatalf("%s: never reported; the view is %+v", what, v)
	return v
}

func nextIs(verb string) func(e2eView) bool {
	return func(v e2eView) bool { return v.Next == verb }
}

func (w *e2eWorld) recordRaw() []byte {
	w.t.Helper()
	raw, _, err := w.rs.Get(context.Background(), provision.RecordKey(w.wd.acct, "app", offHost))
	if err != nil {
		w.t.Fatal(err)
	}
	return raw
}

func asJSONMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// requireRecordDiff: the record differs from the one read before start in
// region, move, last_move and record_seq only (move.updated_at lives in
// move).
func (w *e2eWorld) requireRecordDiff(when string) map[string]any {
	w.t.Helper()
	after := asJSONMap(w.t, w.recordRaw())
	allowed := map[string]bool{"region": true, "move": true, "last_move": true, "record_seq": true, "move_seq": true}
	keys := map[string]bool{}
	for k := range w.recBefore {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	for k := range keys {
		if !allowed[k] && !reflect.DeepEqual(w.recBefore[k], after[k]) {
			w.t.Errorf("%s: record field %q changed: %v -> %v", when, k, w.recBefore[k], after[k])
		}
	}
	return after
}

// bucketVersions is every key@version in bucket.
func (w *e2eWorld) bucketVersions(bucket string) map[string]bool {
	w.t.Helper()
	vers, err := w.sw.fake.ListVersions(context.Background(), bucket, "")
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]bool{}
	for _, v := range vers {
		out[v.Key+"@"+v.VersionID] = true
	}
	return out
}

// newBucketKeys is the keys written or deleted in bucket since snap.
func (w *e2eWorld) newBucketKeys(bucket string, snap map[string]bool) []string {
	w.t.Helper()
	var out []string
	seen := map[string]bool{}
	for kv := range w.bucketVersions(bucket) {
		if snap[kv] {
			continue
		}
		k := kv[:strings.LastIndex(kv, "@")]
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (w *e2eWorld) snapBuckets() {
	w.bucketsAt = map[string]map[string]bool{sealIE: w.bucketVersions(sealIE), sealUK: w.bucketVersions(sealUK)}
}

// requireClosedWriteSet: since start, the deployment store saw writes only
// in the plan's closed write set, and the data buckets only under the
// move's own data keys. control/hosts/, control/host-census/,
// control/host-actors.json, the app's admission and the domains claim are
// named, so a write there reads as what it is.
func (w *e2eWorld) requireClosedWriteSet(when string) {
	t := w.t
	t.Helper()
	recKey := provision.RecordKey(w.wd.acct, "app", offHost)
	admission, err := hostops.AdmissionKey(w.wd.acct, "app")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"control/hosts/", "control/host-census/", "control/host-actors.json", admission, domains.ClaimsPrefix, domains.ClaimKey(offHost)}
	allowed := func(key string) bool {
		switch {
		case key == recKey, key == release.SerialKey,
			strings.HasPrefix(key, "control/offline-moves/"),
			strings.HasPrefix(key, "control/config-ack/"),
			strings.HasPrefix(key, edgesFilePrefix):
			return true
		}
		return false
	}
	ops := w.rs.since(w.storeMark)
	if !slices.ContainsFunc(ops, func(op string) bool { return strings.HasPrefix(op, "put control/offline-moves/") }) {
		t.Fatalf("%s: the recording saw no report written: %v", when, ops)
	}
	for _, op := range ops {
		key := op[strings.IndexByte(op, ' ')+1:]
		for _, f := range forbidden {
			if strings.HasPrefix(key, f) {
				t.Errorf("%s: the move wrote the claim's key %s (%s)", when, key, op)
			}
		}
		if !allowed(key) {
			t.Errorf("%s: a write outside the closed write set: %s", when, op)
		}
	}
	loc := activator.HibernatePrefix(sealPrefix, offHost) + "/"
	for _, k := range w.newBucketKeys(sealIE, w.bucketsAt[sealIE]) {
		if !strings.HasPrefix(k, loc) && k != "move-receipts/"+offHost+".json" {
			t.Errorf("%s: data-ie written outside the move's keys: %s", when, k)
		}
	}
	// The instance's own location is written from open on, and never by a
	// move that went back.
	_, _, err = w.wd.s.Get(context.Background(), moves.OfflinePromotedKey(offHost, w.id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	promoted := err == nil
	for _, k := range w.newBucketKeys(sealUK, w.bucketsAt[sealUK]) {
		if !strings.HasPrefix(k, moves.OfflineArchivePrefix(offHost, w.id)) && !(promoted && strings.HasPrefix(k, loc)) {
			t.Errorf("%s: data-uk written outside the move's keys: %s", when, k)
		}
	}
}

// begin captures the state the move is judged against, then stages and
// starts it through the doors and ticks until the seal door would accept.
func (w *e2eWorld) begin() {
	t := w.t
	t.Helper()
	w.recBefore = asJSONMap(t, w.recordRaw())
	timers, err := w.ie.reg.TimersFor(offHost)
	if err != nil {
		t.Fatal(err)
	}
	w.srcTimers = map[string]registry.Timer{}
	for _, tm := range timers {
		w.srcTimers[tm.Name] = tm
	}
	w.storeMark = w.rs.mark()
	w.snapBuckets()

	w.id = w.accept("stage", `{"region":"uk"}`, provision.OfflineStaging).ID
	if !strings.HasPrefix(w.id, "mv_") {
		t.Fatalf("move id %q", w.id)
	}
	w.until("a good stage", nextIs("start"))
	w.accept("", `{"region":"uk"}`, provision.OfflineStopping)
	w.until("the source's stop", nextIs("seal"))
	w.requireRecordDiff("after start")
	if w.ie.lists(offHost) {
		t.Fatal("ie-box still lists the host after its stop")
	}

	w.renderSourceConfig()
}

// renderSourceConfig stands in for config sync's render at rest: the
// source's config.env from the bundle (store binding and secret), and the
// source's bytes the move is judged against.
func (w *e2eWorld) renderSourceConfig() {
	t := w.t
	t.Helper()
	hr, err := w.ie.w.cfg.RenderHeld(context.Background(), w.wd.s, *w.ie.row(offHost), w.id, nil, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if hr.Path != w.cfg {
		// The nested fixture's sockets are not production's, so the render
		// took the flat path (T5's note): production renders into the
		// instance directory.
		if err := os.Rename(hr.Path, w.cfg); err != nil {
			t.Fatal(err)
		}
	}
	if isDir(w.srcFiles) {
		w.srcTree = tree(t, w.srcFiles)
	}
	w.srcEnvRaw, w.srcCfgRaw = mustRead(t, w.srcEnv), mustRead(t, w.cfg)
	if !bytes.Contains(w.srcCfgRaw, []byte("STORE_BUCKET")) {
		t.Fatalf("fixture: the source's config carries no store binding: %q", w.srcCfgRaw)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sealAndFlip drives seal, the sealer's passes and flip, and asserts the
// stop between them: the tombstone holds data-ie against every wake.
func (w *e2eWorld) seal() {
	t := w.t
	t.Helper()
	w.accept("seal", "", provision.OfflineSealing)
	w.until("the seal", nextIs("flip"))
	if st := w.wd.record().Move.State; st != provision.OfflineSealed {
		t.Fatalf("state %s after the seal", st)
	}
	w.requireStopped("after the seal")
}

// requireStopped: a wake's lease take on data-ie meets this move's
// tombstone, through lease.Acquire and through ie-box's ExecBackend (the one
// lease take for every wake source), and the row stays held. Until open,
// the activator also refuses a request for the held row at its fence (the
// source lifts the fence once it has parked, at open).
func (w *e2eWorld) requireStopped(when string) {
	t := w.t
	t.Helper()
	rt := w.requireTombstoned(when)
	if !w.ie.svc.Fenced(offHost) {
		t.Fatalf("%s: ie-box's activator is not fenced", when)
	}
	proxied := false
	rec := httptest.NewRecorder()
	w.ie.svc.ServeHTTP(rec, httptest.NewRequest("GET", "http://"+offHost+"/", nil), rt,
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied = true }))
	if proxied || rec.Code < 500 {
		t.Fatalf("%s: a request on ie-box was answered %d (proxied %v)", when, rec.Code, proxied)
	}
}

// requireTombstoned is requireStopped's lease half, and the held row.
func (w *e2eWorld) requireTombstoned(when string) registry.Route {
	t := w.t
	t.Helper()
	ctx := context.Background()
	_, err := acquireAsAWake(ctx)
	var he *lease.HeldError
	if !errors.As(err, &he) || he.Owner != moves.TombstoneOwner(w.id) {
		t.Fatalf("%s: lease.Acquire on data-ie = %v, want a HeldError naming %s", when, err, moves.TombstoneOwner(w.id))
	}
	rt := w.ie.row(offHost)
	if rt == nil || rt.HoldOp != w.id || rt.Status == "ready" {
		t.Fatalf("%s: ie-box's row %+v is not held by the move", when, rt)
	}
	if l, err := w.ieEB.Acquire(ctx, *rt); err == nil || !strings.Contains(err.Error(), moves.TombstoneOwner(w.id)) {
		if l != nil {
			l.Release(ctx)
		}
		t.Fatalf("%s: ie-box's exec backend took the lease: %v", when, err)
	}
	return *rt
}

func (w *e2eWorld) flipAndLand() {
	w.t.Helper()
	w.accept("flip", "", provision.OfflineLanding)
	w.requireRecordDiff("after flip")
	w.until("the landing", nextIs("open"))
}

// open drives open and ticks until the console would take finish: the
// target opened and every source box parked.
func (w *e2eWorld) open() {
	w.t.Helper()
	w.accept("open", "", provision.OfflineOpen)
	w.until("the open", nextIs("finish"))
	w.requireRecordDiff("after open")
}

// finish drives both finish calls and the passes between.
func (w *e2eWorld) finish(wantOutcome string) {
	t := w.t
	t.Helper()
	code, out := w.door("finish", "")
	if code != http.StatusAccepted {
		t.Fatalf("finish = %d %s", code, out)
	}
	if v := w.decode(out); v.State != "none" {
		if v.State != provision.OfflineFinishing {
			t.Fatalf("finish: state %q", v.State)
		}
		w.until("the finishing", nextIs("finish"))
		w.accept("finish", "", "none")
	}
	v := w.status()
	if v.State != "none" || v.Last == nil || v.Last.ID != w.id || v.Last.Outcome != wantOutcome {
		t.Fatalf("after finish: %+v (last %+v)", v, v.Last)
	}
}

// requireTombstoneLifted: data-ie's lock is absent or a lifted tombstone.
func (w *e2eWorld) requireTombstoneLifted() {
	w.t.Helper()
	_, owner, expires, err := lease.LockState(context.Background(), sealIE, activator.HibernatePrefix(sealPrefix, offHost), sealIERegion)
	if err != nil || !(owner == "" || lease.IsLiftedTombstone(owner, expires)) {
		w.t.Fatalf("data-ie's lock is %q until %v (%v), want it lifted", owner, expires, err)
	}
}

// requireTarget: what uk-box holds after open, against the source as it
// was before the move.
func (w *e2eWorld) requireTarget() {
	t := w.t
	t.Helper()
	uk := w.uk
	if w.opts.noFiles {
		if got := tree(t, filepath.Join(uk.dd, offHost)); len(got) != 1 {
			t.Fatalf("a source with no files directory landed %v", got)
		}
	} else if got := tree(t, filepath.Join(uk.dd, offHost)); !reflect.DeepEqual(got, w.srcTree) {
		t.Fatalf("files differ:\nsource %v\ntarget %v", w.srcTree, got)
	}
	if got := mustRead(t, filepath.Join(uk.dd, offHost+".env")); !bytes.Equal(got, w.srcEnvRaw) {
		t.Fatalf("<host>.env differs:\nsource %q\ntarget %q", w.srcEnvRaw, got)
	}
	ukCfg := mustRead(t, filepath.Join(uk.dd, offHost+".config.env"))
	if !bytes.Equal(ukCfg, w.srcCfgRaw) {
		t.Fatalf("<host>.config.env differs:\nsource %q\ntarget %q", w.srcCfgRaw, ukCfg)
	}
	// The instance key the app is handed: byte for byte the source's.
	srcKey, _ := instancekey.Effective(instancekey.ParseEnv(w.srcCfgRaw), instancekey.ParseEnv(w.srcEnvRaw))
	dstKey, _ := instancekey.Effective(instancekey.ParseEnv(ukCfg), instancekey.ParseEnv(mustRead(t, filepath.Join(uk.dd, offHost+".env"))))
	if srcKey == "" || dstKey != srcKey {
		t.Fatalf("instance key: source %q, target %q", srcKey, dstKey)
	}
	rt := uk.row(offHost)
	if rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("uk-box's row after open: %+v", rt)
	}
	// The launch the target composes, under its own agent environment: the
	// store binding, its secret, the key; and the agent's own variables
	// are uk-box's, not ie-box's (the pin matched across them).
	env, _, _, err := uk.w.cfg.LaunchLayers(*rt)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"STORE_BUCKET": landStore, "STORE_SECRET_KEY": landSecret, "CARLOS_INSTANCE_KEY": srcKey,
		"SYSTEMD_EXEC_PID": e2eUKAgentEnv["SYSTEMD_EXEC_PID"], "PLATFORM_EDGE_IPS": e2eUKAgentEnv["PLATFORM_EDGE_IPS"]} {
		if env[k] != want {
			t.Fatalf("the target launches with %s=%q, want %q", k, env[k], want)
		}
	}
	// Timers, NextDue and replication arrived.
	rows, err := uk.reg.TimersFor(offHost)
	if err != nil || len(rows) != 2 || moves.TimersDigest(rows) != w.sealDigest() {
		t.Fatalf("timers on the target %+v %v", rows, err)
	}
	for _, tm := range rows {
		want, ok := w.srcTimers[tm.Name]
		if !ok || tm.Kind != want.Kind || tm.Spec != want.Spec || tm.Path != want.Path || tm.NextAt != want.NextAt {
			t.Fatalf("timer %+v on the target, the source had %+v", tm, want)
		}
	}
	if rt.NextDue != 1_800_000_000 || rt.Replication != registry.ReplicationBatched {
		t.Fatalf("row columns %+v", rt)
	}
	// The edges loop's pass on the registry change the release made.
	w.publish(uk)
	w.publish(w.ie)
	if !uk.lists(offHost) {
		t.Fatal("uk-box's edges file does not list the opened host")
	}
	if w.ie.lists(offHost) {
		t.Fatal("ie-box's edges file lists the moved host")
	}
}

func (w *e2eWorld) sealDigest() string {
	w.t.Helper()
	raw, _, err := w.wd.s.Get(context.Background(), moves.OfflineSealKey(offHost, w.id))
	if err != nil {
		w.t.Fatal(err)
	}
	var r moves.OfflineReport
	if err := json.Unmarshal(raw, &r); err != nil {
		w.t.Fatal(err)
	}
	return r.TimersDigest
}

// firstWake is the target's first wake: the real exec backend finds the
// database open put in place, and it passes the integrity check holding
// every row written before the stop.
func (w *e2eWorld) firstWake() {
	t := w.t
	t.Helper()
	ctx := context.Background()
	m, err := lease.NewS3Mirror(ctx, sealUKRegion, sealUKRegion)
	if err != nil {
		t.Fatal(err)
	}
	rt := w.uk.row(offHost)
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: activator.Config{Bucket: sealUK, Region: sealUKRegion, Prefix: sealPrefix}, DataDir: w.uk.dd, OptDir: w.uk.opt, Mirror: m}
	l, err := eb.Acquire(ctx, *rt)
	if err != nil {
		t.Fatalf("the first wake's lease on data-uk: %v", err)
	}
	defer l.Release(ctx)
	fresh, err := eb.Restore(ctx, *rt)
	if err != nil || fresh {
		t.Fatalf("restore: fresh %v, %v", fresh, err)
	}
	if err := lease.CheckDB(rt.DBPath); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, rt.DBPath); n != w.rows {
		t.Fatalf("the target restored %d rows, want %d", n, w.rows)
	}
}

// requireRetired: ie-box's parked report lists every source-retire path
// as parked, absent or left with a reason; what it parked is in the park
// directory and not in place; nothing it had is gone.
func (w *e2eWorld) requireRetired() moves.OfflineReport {
	t := w.t
	t.Helper()
	ie := w.ie
	r := w.wd.reportFor(w.id, moves.OfflineRoleSource, "ie-box")
	if r.Phase != moves.OfflinePhaseParked {
		t.Fatalf("ie-box reports %s, want parked", r.Phase)
	}
	for _, rp := range r.Retired {
		switch rp.Action {
		case moves.RetiredParked:
			if lexists(rp.Path) {
				t.Errorf("%s is reported parked but is still in place", rp.Path)
			}
		case moves.RetiredAbsent:
			if lexists(rp.Path) && !w.opts.nested {
				t.Errorf("%s is reported absent but exists", rp.Path)
			}
		case moves.RetiredLeft:
			if rp.Reason == "" {
				t.Errorf("%s left with no reason", rp.Path)
			}
		default:
			t.Errorf("%s: action %q", rp.Path, rp.Action)
		}
	}
	if !w.opts.nested {
		// Every path of the manifest's source-retire row, each with the
		// action this source must get ("" is parked or absent, as the
		// database's companions are whatever litestream left).
		db := provision.DefaultDBPath(ie.dd, offHost)
		files := moves.RetiredParked
		if w.opts.noFiles {
			files = moves.RetiredAbsent
		}
		want := map[string]string{
			db: moves.RetiredParked, db + "-wal": "", db + "-shm": "",
			db + "-litestream": moves.RetiredAbsent, activatorMetaDir(db): moves.RetiredParked,
			filepath.Join(ie.dd, offHost):                     files,
			filepath.Join(ie.dd, offHost+".env"):              moves.RetiredParked,
			filepath.Join(ie.dd, offHost+".config.env"):       moves.RetiredParked,
			filepath.Join(ie.dd, "programs", offHost+".json"): moves.RetiredAbsent,
			filepath.Join(ie.opt, "live", offHost):            moves.RetiredLeft,
		}
		got := map[string]string{}
		for _, rp := range r.Retired {
			got[rp.Path] = rp.Action
		}
		for p, action := range want {
			a, ok := got[p]
			if !ok || (action != "" && a != action) || (action == "" && a != moves.RetiredParked && a != moves.RetiredAbsent) {
				t.Errorf("source-retire %s: %q (listed %v), want %q", p, a, ok, action)
			}
		}
		if len(got) != len(want) {
			t.Errorf("the inventory lists %d paths, want %d: %+v", len(got), len(want), r.Retired)
		}
	} else {
		// Nested: the raw directory's contents, each listed, the platform's
		// launch descriptors included; the directory and its view are left.
		raw := layout.RawInstanceDir(ie.dd, offHost)
		listed := map[string]string{}
		for _, rp := range r.Retired {
			listed[rp.Path] = rp.Action
		}
		for _, name := range []string{offHost, offHost + ".env", offHost + ".config.env", offHost + ".db", "launch.run.json", "launch.gen.7.json"} {
			if listed[filepath.Join(raw, name)] != moves.RetiredParked {
				t.Errorf("the nested source's %s: %q, want parked", name, listed[filepath.Join(raw, name)])
			}
		}
		if listed[raw] != moves.RetiredLeft {
			t.Errorf("the raw instance directory: %q, want left", listed[raw])
		}
	}
	w.requireParkedBytes()
	return r
}

// requireParkedBytes: nothing the source had is gone. The app's files, env
// and config are in the park directory byte for byte, and the database with
// every row.
func (w *e2eWorld) requireParkedBytes() {
	t := w.t
	t.Helper()
	park := moves.OfflineParkDir(w.ie.dd, offHost, w.id, moves.OfflineRoleSource)
	if w.opts.nested {
		park = filepath.Join(park, "instance")
		for _, name := range []string{"launch.run.json", "launch.gen.7.json"} {
			if !lexists(filepath.Join(park, name)) {
				t.Errorf("the nested source's %s was not parked", name)
			}
		}
	}
	if !w.opts.noFiles {
		if got := tree(t, filepath.Join(park, offHost)); !reflect.DeepEqual(got, w.srcTree) {
			t.Fatalf("the parked files differ:\nsource %v\nparked %v", w.srcTree, got)
		}
	}
	if got := mustRead(t, filepath.Join(park, offHost+".env")); !bytes.Equal(got, w.srcEnvRaw) {
		t.Fatal("the parked env differs")
	}
	if got := mustRead(t, filepath.Join(park, offHost+".config.env")); !bytes.Equal(got, w.srcCfgRaw) {
		t.Fatal("the parked config differs")
	}
	if n := countRows(t, filepath.Join(park, offHost+".db")); n != w.rows {
		t.Fatalf("the parked database holds %d rows, want %d", n, w.rows)
	}
}

// reportFor reads one box's report for op.
func (wd *offWorld) reportFor(op, role, box string) moves.OfflineReport {
	wd.t.Helper()
	body, _, err := wd.s.Get(context.Background(), moves.OfflineReportKey(offHost, op, role, box))
	if err != nil {
		wd.t.Fatalf("no %s report from %s: %v", role, box, err)
	}
	var r moves.OfflineReport
	if err := json.Unmarshal(body, &r); err != nil {
		wd.t.Fatal(err)
	}
	if err := moves.ValidateOfflineReport(r); err != nil {
		wd.t.Fatal(err)
	}
	return r
}

// TestOfflineMoveE2E is the two-box witness: the whole offline move through
// the console's doors and both boxes' production passes.
func TestOfflineMoveE2E(t *testing.T) {
	t.Run("done", func(t *testing.T) { offlineMoveDone(t, landOpts{}) })
	// The same move with every box judging lifetimes, as a claims-off agent
	// does (newBoxJudge): a record with no slot is valid, so every step and
	// every finishing assertion is the unjudged run's.
	t.Run("done, judged", func(t *testing.T) { offlineMoveDone(t, landOpts{judged: true}) })
	t.Run("nested source with launch files", func(t *testing.T) { offlineMoveDone(t, landOpts{nested: true}) })
	t.Run("no files directory", func(t *testing.T) { offlineMoveDone(t, landOpts{noFiles: true}) })
	t.Run("rollback after a tampered archive", offlineMoveRollback)
	// Self-serve moves plan 1 Task 7: the records are created through
	// their lifetime with the judge on, and every row the move holds or
	// opens carries (incarnation, serving_seq) from the transition that
	// produced it.
	t.Run("done, through a lifetime", func(t *testing.T) { offlineMoveDone(t, landOpts{lifetime: true}) })
	t.Run("aborted from landed, through a lifetime", offlineMoveAbortedFromLanded)
	t.Run("a release skips a record that moved on", offlineReleaseSkipsAMovedRecord)
	// Task 7 fix round 1: a claims-on box (no judge) releases through
	// today's ReleaseHold, whatever incarnation its held rows carry.
	t.Run("claims on, open over a row of an older incarnation", func(t *testing.T) { offlineClaimsOnOlderRow(t, false) })
	t.Run("claims on, revert over a row of an older incarnation", func(t *testing.T) { offlineClaimsOnOlderRow(t, true) })
	t.Run("armOffline's releaser", offlineArmedReleaser)
	// Harness Run 9, finding 7: the doors driven with nothing between them
	// but what production runs (each door's serial bump, the boxes' own
	// nudges and the offline re-assert loop), first back to back, then with
	// the operator three minutes behind at every step, past the doors' two
	// minutes of belief in a report.
	t.Run("doors back to back", func(t *testing.T) { offlineMoveDoorsApart(t, 0) })
	t.Run("doors three minutes apart", func(t *testing.T) { offlineMoveDoorsApart(t, 3*time.Minute) })
	// amadan #413, seen on dev 2026-10-26: uk also holds a box that serves
	// only a named pool. Reconcile never gives it the row, so it must not
	// report as the target, and no step may wait on it.
	t.Run("a pool box beside the target", func(t *testing.T) { offlineMoveDone(t, landOpts{poolBox: true}) })
	// #339: a stale live link that failed a move only after the instance
	// was offline is refused by stage and start, from the target box's own
	// status report.
	t.Run("stage and start refuse a stale live link on the target", offlineRefusesAStaleLiveLink)
	// K6 round 10: the open door wants the target's admission record, not
	// only an all-OK report that a blocked pass left standing.
	t.Run("open waits for the target's admission record", offlineOpenWaitsForTheAdmissionRecord)
}

// A move landed before admission records, with the archive gone, whose
// target cannot write its admission record (a store refusing that one
// key) while the channel moves to another build: the target's pass stops
// before anything, so its all-OK landed report stands, and the open door
// refuses, from the status view and from a post, with the step's own
// wording, because the record is not there. Once the record can be written,
// a pass that writes it, says what it lands and crashes before its report
// still leaves open refused (what it said names no admission); the next pass reports the
// release item, and once the channel is back the move is ready to open,
// with no step from anyone.
func offlineOpenWaitsForTheAdmissionRecord(t *testing.T) {
	w := newE2EWorld(t, landOpts{})
	w.begin()
	w.seal()
	w.flipAndLand()
	ctx := context.Background()
	admitted := moves.OfflineAdmissionKey(offHost, w.id, w.uk.name)
	if err := w.rs.Delete(ctx, admitted); err != nil {
		t.Fatal(err)
	}
	for _, key := range archiveKeys(w.s3.current(t, sealUK, moves.OfflineArchivePrefix(offHost, w.id))) {
		w.s3.f.BareDelete(sealUK, key)
	}
	w.uk.w.landAdmitted.Delete(offHost)
	// The report as a pre-record agent wrote it: no admission and no paths named.
	old := w.wd.reportFor(w.id, moves.OfflineRoleTarget, w.uk.name)
	old.Admission, old.Lands = "", nil
	if err := moves.PutReplace(ctx, w.rs, moves.OfflineReportKey(offHost, w.id, moves.OfflineRoleTarget, w.uk.name), mustJSON(t, old)); err != nil {
		t.Fatal(err)
	}
	fs := w.faultStore()
	fs.putFails = func(key string) bool { return key == admitted }
	w.promote("v2")
	w.tickAll()
	if r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, w.uk.name); r.Phase != moves.OfflinePhaseLanded || !r.Items["release"].OK || !r.Items["files"].OK {
		t.Fatalf("fixture: the target's report is not the all-OK one left standing: %s %+v", r.Phase, r.Items)
	}
	waiting := "this move is " + provision.OfflineLanded + ". run carlos move offline status --host " + offHost + " to see what it waits for"
	if v := w.status(); v.Next == "open" || v.Waiting != waiting {
		t.Fatalf("status: next %q, waiting %q", v.Next, v.Waiting)
	}
	w.requireRefused("open", waiting)
	fs.putFails = nil
	// Astra round 10: the pass that can write the record writes it before
	// any item runs, sees the channel moved, and crashes before its own
	// report. What replaced the old all-OK one is only its word on what it
	// lands (#2197), which names no admission, so open is still refused.
	crashed := w.crashAt("offline-release")
	w.tickAll()
	if *crashed != 1 {
		t.Fatal("fixture: the pass did not crash at offline-release")
	}
	if _, _, err := w.rs.Get(ctx, admitted); err != nil {
		t.Fatalf("no admission record after the crashed pass: %v", err)
	}
	if r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, w.uk.name); r.Items["release"].OK || r.Admission != "" || len(r.Lands) == 0 {
		t.Fatalf("fixture: not the pass's word on what it lands: release %+v, admission %q, lands %v", r.Items["release"], r.Admission, r.Lands)
	}
	if v := w.status(); v.Next == "open" || v.Waiting != waiting {
		t.Fatalf("after the crash: status next %q, waiting %q", v.Next, v.Waiting)
	}
	w.requireRefused("open", waiting)
	w.tickAll()
	if r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, w.uk.name); r.Items["release"].OK {
		t.Fatalf("the release item is OK on another build: %+v", r.Items["release"])
	}
	w.requireRefused("open", waiting)
	w.promote(sealVersion)
	w.until("the landing", nextIs("open"))
}

// requireRefused posts verb and wants a 409 with msg, no write to the
// deployment store and the record byte for byte as it was.
func (w *e2eWorld) requireRefused(verb, msg string) {
	w.t.Helper()
	mark, rec := w.rs.mark(), w.recordRaw()
	code, out := w.door(verb, `{"region":"uk"}`)
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(out), &e)
	if code != http.StatusConflict || e.Error != msg {
		w.t.Fatalf("%s = %d %s\nwant 409 %q", verbName(verb), code, out, msg)
	}
	if writes := w.rs.since(mark); len(writes) != 0 {
		w.t.Fatalf("a refused %s wrote %v", verbName(verb), writes)
	}
	if !bytes.Equal(w.recordRaw(), rec) {
		w.t.Fatalf("a refused %s changed the record", verbName(verb))
	}
}

// A return move to a box that still keeps the host's live link from the
// last time it ran there (2026-10-21, #339 item 1): uk-box reports the link
// in its status report, and stage and start refuse before anything is
// written. Without the link stage goes ahead; a link that appears after the
// stage refuses the start, with the instance still serving from ie-box.
func offlineRefusesAStaleLiveLink(t *testing.T) {
	w := newE2EWorld(t, landOpts{})
	old := w.stageLive("v0")
	w.reportStatus()
	msg := "uk-box still holds a live link for " + offHost + " from when it last ran there. stage and start refuse until it is cleared, since a mismatched link fails the move only after " + offHost + " is offline. see the offline move runbook"
	w.requireRefused("stage", msg)
	w.requireRefused("", msg)
	if got, err := os.Readlink(release.LiveLink(w.uk.opt, offHost)); err != nil || got != old {
		t.Fatalf("the live link is %q (%v), want it left at %q", got, err, old)
	}

	if err := os.Remove(release.LiveLink(w.uk.opt, offHost)); err != nil {
		t.Fatal(err)
	}
	w.reportStatus()
	w.accept("stage", `{"region":"uk"}`, provision.OfflineStaging)
	w.stageLive("v0")
	w.reportStatus()
	w.requireRefused("", msg)
	if !w.ie.lists(offHost) {
		t.Fatal("ie-box stopped serving the host over a refused start")
	}
}

// e2eLoops are what acts on the two boxes between door calls in production,
// and nothing else: each box's fast-converge tick (fastTick, the real serial
// rule: a moved serial runs the pass set once per clamp, and a nudge made
// during the pass runs it again), whose pass set is the agent's order
// (reconcile, the edges file, the moves pass); and each box's offline
// re-assert tick (offlineReassert). Nothing else ticks a box.
type e2eLoops struct {
	w      *e2eWorld
	fast   map[*offBox]*fastDeps
	tickAt time.Time // fastTick's own clock, stepped past the clamp each round
	boxAt  time.Time // what the boxes' clock reads during a serial pass
	passes int       // serial passes run
	again  int       // re-assert ticks run
}

func (w *e2eWorld) loops() *e2eLoops {
	l := &e2eLoops{w: w, fast: map[*offBox]*fastDeps{}, tickAt: time.Now()}
	for _, b := range w.boxes() {
		// The sweep's registry is empty: the sweep stages releases and is
		// not what this test is about. The serial leg is.
		l.fast[b] = &fastDeps{reg: restartTestRegistry(w.t), store: w.rs, fullPass: func(context.Context) {
			l.passes++
			w.tickAt(b, l.boxAt)
		}}
	}
	l.round() // the boot read seeds each box's serial
	return l
}

// round is one fastTick on each box; it reports whether either ran its pass.
func (l *e2eLoops) round() bool {
	before := l.passes
	l.tickAt = l.tickAt.Add(fastFullClamp + time.Second)
	for _, b := range l.w.boxes() {
		fastTick(context.Background(), l.fast[b], l.tickAt)
	}
	return l.passes > before
}

// after is what the boxes do once a door has bumped the serial, when the
// operator runs the next door gap later: the serial passes at the time of
// the bump, then the re-assert loop's ticks through the gap, up to now.
func (l *e2eLoops) after(gap time.Duration) {
	t := l.w.t
	t.Helper()
	l.boxAt = time.Now().Add(-gap)
	rounds := 0
	for l.round() {
		if rounds++; rounds > 4 {
			t.Fatal("the serial kept moving after four rounds of passes")
		}
	}
	if gap > 0 {
		// Without the re-assert, a door would read the reports as the bump's
		// passes left them: older than it believes. The status view says
		// so, and never as a process (MV-O31). A stage round's report has no
		// age: it answers the request the record still carries.
		if v := l.w.status(); v.State != provision.OfflineStaging && (v.Next != "" || !strings.Contains(v.Waiting, "is not current")) {
			t.Fatalf("%s behind the bump, the view read %+v; want a report that is not current", gap, v)
		}
	}
	for at := l.boxAt.Add(offlineReassertEvery); !at.After(time.Now()); at = at.Add(offlineReassertEvery) {
		l.reassert(at)
	}
}

func (l *e2eLoops) reassert(at time.Time) {
	l.w.setBoxClock(at)
	for _, b := range l.w.boxes() {
		b.w.offlineReassert(context.Background(), l.w.rs)
	}
	l.again++
}

// offlineMoveDoorsApart drives start to open with the operator gap behind
// each door's bump, and wants every door accepted on its first or second try,
// the second after one more re-assert tick. It logs the time each door took
// to its answer and from start to open.
func offlineMoveDoorsApart(t *testing.T, gap time.Duration) {
	w := newE2EWorld(t, landOpts{})
	l := w.loops()
	tries := map[string]int{}
	door := func(verb, body, want string) e2eView {
		t.Helper()
		for try := 1; ; try++ {
			code, out := w.door(verb, body)
			if code == http.StatusAccepted {
				tries[verbName(verb)] = try
				v := w.decode(out)
				if v.State != want {
					t.Fatalf("%s: state %q, want %q", verbName(verb), v.State, want)
				}
				return v
			}
			if try == 2 {
				t.Fatalf("%s refused twice, %s behind the previous step: %d %s", verbName(verb), gap, code, out)
			}
			l.reassert(time.Now())
		}
	}
	next := func(step, verb string) {
		t.Helper()
		if v := w.status(); v.Next != verb {
			t.Fatalf("after %s, %s behind: next %q, want %q (waiting %q)", step, gap, v.Next, verb, v.Waiting)
		}
	}
	timers, err := w.ie.reg.TimersFor(offHost)
	if err != nil {
		t.Fatal(err)
	}
	w.srcTimers = map[string]registry.Timer{}
	for _, tm := range timers {
		w.srcTimers[tm.Name] = tm
	}
	var took []string
	timed := func(name string, f func()) {
		at := time.Now()
		f()
		took = append(took, fmt.Sprintf("%s %s", name, time.Since(at).Round(time.Millisecond)))
	}

	timed("stage", func() {
		w.id = door("stage", `{"region":"uk"}`, provision.OfflineStaging).ID
		l.after(gap)
	})
	next("stage", "start")
	began := time.Now()
	timed("start", func() {
		door("", `{"region":"uk"}`, provision.OfflineStopping)
		l.after(gap)
	})
	next("start", "seal")
	w.renderSourceConfig()
	timed("seal", func() {
		door("seal", "", provision.OfflineSealing)
		l.after(gap)
	})
	if st := w.wd.record().Move.State; st != provision.OfflineSealed {
		t.Fatalf("state %s after the seal's passes", st)
	}
	next("seal", "flip")
	timed("flip", func() {
		door("flip", "", provision.OfflineLanding)
		l.after(gap)
	})
	if st := w.wd.record().Move.State; st != provision.OfflineLanded {
		t.Fatalf("state %s after the flip's passes", st)
	}
	next("flip", "open")
	timed("open", func() {
		door("open", "", provision.OfflineOpen)
		l.after(0)
	})
	next("open", "finish")
	total := time.Since(began).Round(time.Millisecond)
	t.Logf("operator gap %s: start to open in %s of test time (%s); %d serial passes, %d re-assert ticks; tries %v",
		gap, total, strings.Join(took, ", "), l.passes, l.again, tries)
	// The move is the real one: the target holds what the source had.
	w.requireTarget()
}

func offlineMoveDone(t *testing.T, opts landOpts) {
	w := newE2EWorld(t, opts)
	ctx := context.Background()

	// The env pin's premise: the two boxes compose under different agent
	// environments, each its own.
	for _, c := range []struct {
		b   *offBox
		env map[string]string
	}{{w.ie, e2eIEAgentEnv}, {w.uk, e2eUKAgentEnv}} {
		rt := registry.Route{Host: offHost, Kind: "instance", DBPath: provision.DefaultDBPath(c.b.dd, offHost), Socket: filepath.Join(provision.SocketDir, offHost+".sock")}
		env, _, _, err := c.b.w.cfg.LaunchLayers(rt)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range c.env {
			if env[k] != v {
				t.Fatalf("%s composes %s=%q, want its own %q", c.b.name, k, env[k], v)
			}
		}
	}
	if os.Getenv("SYSTEMD_EXEC_PID") != "test-process" {
		t.Fatal("the agent environment swap leaked into the process")
	}

	w.begin()
	if opts.lifetime {
		w.requirePair(w.ie, registry.Pair{Incarnation: 1, ServingSeq: 1}, w.id, "after start")
	}
	w.seal()
	w.flipAndLand()
	if opts.lifetime {
		w.requirePair(w.uk, registry.Pair{Incarnation: 1, ServingSeq: 1}, w.id, "after the landing")
	}
	if r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, "uk-box"); !r.Items["env-pin"].OK {
		t.Fatalf("env-pin across the two agent environments: %+v", r.Items["env-pin"])
	}
	if w.pool != nil {
		if rt := w.pool.row(offHost); rt != nil {
			t.Fatalf("uk-pool holds a row for the host: %+v", rt)
		}
		if _, _, err := w.wd.s.Get(ctx, moves.OfflineReportKey(offHost, w.id, moves.OfflineRoleTarget, "uk-pool")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("uk-pool reported as a target: %v", err)
		}
	}
	w.requireStopped("after the landing")
	w.open()
	if opts.lifetime {
		w.requirePair(w.uk, registry.Pair{Incarnation: 1, ServingSeq: 2}, "", "after open")
		w.requirePair(w.ie, registry.Pair{Incarnation: 1, ServingSeq: 1}, w.id, "after open")
	}

	w.requireTarget()
	retired := w.requireRetired()
	if rt := w.ie.row(offHost); rt == nil {
		t.Fatal("ie-box's row went before finishing")
	}
	w.requireTombstoned("after open")
	w.requireSourceSchedulerQuiet()
	// The writes so far, before the first wake (which is not the tool's).
	w.requireClosedWriteSet("through open")
	w.firstWake()
	w.storeMark = w.rs.mark()
	w.snapBuckets()

	w.finish("done")
	w.requireClosedWriteSet("from open to the end")
	w.requireTombstoneLifted()
	if rt := w.ie.row(offHost); rt != nil {
		t.Fatalf("ie-box still has a row after finish: %+v", rt)
	}
	w.tickAll()
	if w.ie.lists(offHost) || !w.uk.lists(offHost) {
		t.Fatalf("after finish: ie lists %v, uk lists %v", w.ie.lists(offHost), w.uk.lists(offHost))
	}
	w.requireRetiredAfterFinish(retired)
	if opts.lifetime {
		// The target's row keeps open's sequence through finish.
		w.requirePair(w.uk, registry.Pair{Incarnation: 1, ServingSeq: 2}, "", "after finish")
		if rec := w.wd.record(); rec.Incarnation != 1 || rec.MoveSeq != 3 {
			t.Fatalf("after finish the record is at (%d, %d), want (1, 3)", rec.Incarnation, rec.MoveSeq)
		}
	}

	after := w.requireRecordDiff("after finish")
	if after["region"] != "uk" {
		t.Fatalf("region %v", after["region"])
	}
	if _, ok := after["move"]; ok {
		t.Fatalf("a move is left on the record: %v", after["move"])
	}
	rec := w.wd.record()
	if rec.LastMove == nil || rec.LastMove.Outcome != "done" || rec.LastMove.ID != w.id {
		t.Fatalf("last_move %+v", rec.LastMove)
	}
	if len(w.sw.pages) != 0 {
		t.Fatalf("pages fired: %v", w.sw.pages)
	}
	// The source's lease is free once the move has finished.
	held, err := acquireAsAWake(ctx)
	if err != nil {
		t.Fatalf("data-ie after finish: %v", err)
	}
	held.Release(ctx)
	w.requireServes(w.uk)
}

// requireSourceSchedulerQuiet is harness Run 9's defect 8. After open the
// source keeps its row, held, until finishing, its timers with it, and open
// has lifted the fence. The source's own schedule runner, built as the agent
// builds it (newScheduleDeps over ie-box's registry, the deployment store,
// its activator and data directory), ticks with every timer due: it writes
// nothing for the host. No env file at either layout's path (the tick used
// to mint one, a fresh admin token, in the parked instance directory), no
// timer row moves, and no store write.
func (w *e2eWorld) requireSourceSchedulerQuiet() {
	t := w.t
	t.Helper()
	ie := w.ie
	if ie.svc.Fenced(offHost) {
		t.Fatal("fixture: ie-box is still fenced after open")
	}
	// Run 9's app declared a one-minute schedule; the row is the source's
	// as the converger writes it, due now. (The fixture's own timers are
	// the seal's, kept for the digest, and are not all ones the runner can
	// fire.)
	if err := ie.reg.UpsertTimer(registry.Timer{Host: offHost, Name: "every-minute", Kind: schedule.KindSchedule, Spec: "every 1m0s", Path: "/tick", NextAt: 1}); err != nil {
		t.Fatal(err)
	}
	before, err := ie.reg.TimersFor(offHost)
	if err != nil || len(before) == 0 {
		t.Fatalf("fixture: ie-box keeps no timers for the host after open (%v)", err)
	}
	mark := w.rs.mark()
	sd := newScheduleDeps(ie.reg, w.rs, ie.svc, nil, ie.dd)
	sd.runner.Tick(context.Background())
	// A delivery the tick started holds the host's claim until it ends.
	for deadline := time.Now().Add(10 * time.Second); sd.runner.Busy(offHost); {
		if time.Now().After(deadline) {
			t.Fatal("the source's tick did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, p := range []string{
		filepath.Join(ie.dd, offHost+".env"),
		filepath.Join(provision.InstanceDir(ie.dd, offHost), offHost+".env"),
		filepath.Join(layout.RawInstanceDir(ie.dd, offHost), offHost+".env"),
	} {
		if lexists(p) {
			t.Fatalf("the source's scheduler wrote %s after open", p)
		}
	}
	after, err := ie.reg.TimersFor(offHost)
	// The runner's daily sweep of finished once-rows is box-wide and is not
	// a tick of the host (the timers digest leaves that history out, joint
	// N14): only the live rows are compared.
	live := func(ts []registry.Timer) []registry.Timer {
		return slices.DeleteFunc(slices.Clone(ts), func(tm registry.Timer) bool { return tm.Kind == "once" && tm.NextAt == 0 })
	}
	before, after = live(before), live(after)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("the source's tick moved the host's timers (%v):\nbefore %+v\nafter  %+v", err, before, after)
	}
	if ops := w.rs.since(mark); len(ops) != 0 {
		t.Fatalf("the source's tick wrote to the store: %v", ops)
	}
}

// requireRetiredAfterFinish: finishing removed the row and nothing parked
// came back or went.
func (w *e2eWorld) requireRetiredAfterFinish(at moves.OfflineReport) {
	t := w.t
	t.Helper()
	park := moves.OfflineParkDir(w.ie.dd, offHost, w.id, moves.OfflineRoleSource)
	if !isDir(park) {
		t.Fatal("the park directory is gone after finish")
	}
	for _, rp := range at.Retired {
		if rp.Action == moves.RetiredParked && lexists(rp.Path) {
			t.Fatalf("%s came back after finish", rp.Path)
		}
	}
	r := w.wd.reportFor(w.id, moves.OfflineRoleSource, "ie-box")
	if r.Phase != moves.OfflinePhaseGone {
		t.Fatalf("ie-box reports %s after finish, want gone", r.Phase)
	}
	w.requireParkedBytes()
}

// A tampered archive fails the landing; open refuses; abort lifts the stop
// and unfences; the source serves again with every row.
func offlineMoveRollback(t *testing.T) {
	w := newE2EWorld(t, landOpts{})
	ctx := context.Background()
	w.begin()
	w.seal()

	// Tamper with the sealed archive in data-uk.
	key := moves.OfflineArchivePrefix(offHost, w.id) + offlineArchiveSealed
	body, ok := w.sw.fake.Current(sealUK, key)
	if !ok || len(body) < 64 {
		t.Fatal("fixture: no sealed archive")
	}
	tampered := bytes.Clone(body)
	tampered[len(tampered)/2] ^= 0xff
	w.sw.fake.Put(sealUK, key, tampered)

	w.accept("flip", "", provision.OfflineLanding)
	var v e2eView
	for range 4 {
		w.tickAll()
		if v = w.status(); v.Failed {
			break
		}
	}
	r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, "uk-box")
	if !v.Failed || r.Phase != moves.OfflinePhaseFailed || r.Items["files"].OK {
		t.Fatalf("the landing of a tampered archive: view %+v, report %s %+v", v, r.Phase, r.Items["files"])
	}
	if code, out := w.door("open", ""); code != http.StatusConflict {
		t.Fatalf("open on a failed landing = %d %s", code, out)
	}
	if rt := w.uk.row(offHost); rt == nil || rt.HoldOp != w.id {
		t.Fatalf("uk-box's row %+v, want held by the move", rt)
	}

	w.accept("abort", "", provision.OfflineReverting)
	w.until("the revert", nextIs("finish"))
	w.finish("aborted")
	w.requireClosedWriteSet("through the abort")
	after := w.requireRecordDiff("after the abort")
	if r, ok := after["region"]; ok && r != "" {
		t.Fatalf("region %v after the abort, want home", r)
	}
	if _, ok := after["move"]; ok {
		t.Fatalf("a move is left on the record: %v", after["move"])
	}

	// The source: the row ready and listed, unfenced, the tombstone gone.
	w.tickAll()
	rt := w.ie.row(offHost)
	if rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("ie-box's row after the abort: %+v", rt)
	}
	if !w.ie.lists(offHost) {
		t.Fatal("ie-box does not list the host after the abort")
	}
	if w.ie.svc.Fenced(offHost) {
		t.Fatal("ie-box is still fenced after the abort")
	}
	w.requireTombstoneLifted()

	// The target: no row, and nothing in place. The archive was refused at
	// admission, before any item ran, so the target rendered and extracted
	// nothing and parked nothing.
	if rt := w.uk.row(offHost); rt != nil {
		t.Fatalf("uk-box has a row after the abort: %+v", rt)
	}
	for _, name := range []string{offHost, offHost + ".env", offHost + ".config.env"} {
		if lexists(filepath.Join(w.uk.dd, name)) {
			t.Errorf("uk-box keeps %s in place after the abort", name)
		}
	}
	if parked := w.parkedTarget(); len(parked) != 0 {
		t.Errorf("uk-box parked %v, want nothing: it rendered nothing", parked)
	}
	if w.uk.lists(offHost) {
		t.Fatal("uk-box lists the host after the abort")
	}
	// The staged replica is gone and the archive kept, and data-uk's own
	// prefix untouched.
	if got := archiveKeys(w.s3.current(t, sealUK, moves.OfflineArchivePrefix(offHost, w.id))); len(got) != 4 {
		t.Fatalf("the abort left %v of the archive, want its four objects", got)
	}
	for _, p := range []string{activator.MovesPrefix(offHost), moves.OfflineReplicaPrefix(offHost, w.id), activator.HibernatePrefix(sealPrefix, offHost) + "/"} {
		if got := w.s3.current(t, sealUK, p); len(got) != 0 {
			t.Fatalf("data-uk %s holds %v after the abort", p, keysOf(got))
		}
	}

	w.requireServes(w.ie, keptArchive(w.id)...)

	// The source serves again with no write lost: the wake takes the
	// lease, the warm cache is the database, and it holds every row; so
	// does the replica.
	l, err := w.ieEB.Acquire(ctx, *rt)
	if err != nil {
		t.Fatalf("a wake on ie-box after the abort: %v", err)
	}
	defer l.Release(ctx)
	if fresh, err := w.ieEB.Restore(ctx, *rt); err != nil || fresh {
		t.Fatalf("restore on ie-box: fresh %v, %v", fresh, err)
	}
	if err := lease.CheckDB(rt.DBPath); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, rt.DBPath); n != w.rows {
		t.Fatalf("ie-box's database holds %d rows, want %d", n, w.rows)
	}
	scratch := filepath.Join(t.TempDir(), "replica.db")
	if ok, err := lease.Restore(ctx, scratch, sealIE, activator.HibernatePrefix(sealPrefix, offHost), sealIERegion); err != nil || !ok {
		t.Fatalf("restore data-ie's replica: %v %v", ok, err)
	}
	if n := countRows(t, scratch); n != w.rows {
		t.Fatalf("data-ie's replica holds %d rows, want %d", n, w.rows)
	}
	if len(w.sw.pages) != 0 {
		t.Fatalf("pages fired: %v", w.sw.pages)
	}
}

// parkedTarget is the base names uk-box parked for the move.
func (w *e2eWorld) parkedTarget() map[string]bool {
	out := map[string]bool{}
	for _, role := range []string{moves.OfflineRoleTarget, moves.OfflineParkTargetBefore} {
		ents, _ := os.ReadDir(moves.OfflineParkDir(w.uk.dd, offHost, w.id, role))
		for _, e := range ents {
			out[e.Name()] = true
		}
	}
	return out
}

// createLifetime creates host's record through its lifetime, in the create
// protocol's order: the host incarnation slot at inc, live, then the record
// carrying incarnation inc.
func (wd *offWorld) createLifetime(host string, inc uint64) {
	wd.t.Helper()
	ctx := context.Background()
	if _, err := provision.WriteHostIncarnation(ctx, wd.s, host,
		provision.HostIncarnation{Account: wd.acct, App: "app", Incarnation: inc, State: provision.SlotLive, Intent: "create-e2e"}, ""); err != nil {
		wd.t.Fatal(err)
	}
	wd.createAt(host, inc)
}

// createAt creates host's record carrying incarnation inc, with no slot.
func (wd *offWorld) createAt(host string, inc uint64) {
	wd.t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], Account: wd.acct, App: "app", Region: "", Channel: "stable", CreatedAt: wd.now, Incarnation: inc}
	if err := provision.CreateRecord(context.Background(), wd.s, rec); err != nil {
		wd.t.Fatal(err)
	}
}

// reincarnate rewrites the record at incarnation inc, the move and every
// other field kept, through the record writer: the record a claims-on box
// reads after its hostname was recreated under rows it already holds.
func (wd *offWorld) reincarnate(inc uint64) {
	wd.t.Helper()
	ctx := context.Background()
	rec, etag, err := provision.GetRecordETag(ctx, wd.s, wd.acct, "app", offHost)
	if err != nil {
		wd.t.Fatal(err)
	}
	rec.Incarnation = inc
	if err := provision.UpdateRecord(ctx, wd.s, *rec, etag); err != nil {
		wd.t.Fatal(err)
	}
}

// requirePair: b's row for the host is at want, held by op ("" is ready).
func (w *e2eWorld) requirePair(b *offBox, want registry.Pair, op, when string) {
	w.t.Helper()
	rt := b.row(offHost)
	if rt == nil {
		w.t.Fatalf("%s: %s has no row", when, b.name)
	}
	got := registry.Pair{Incarnation: rt.Incarnation, ServingSeq: rt.ServingSeq}
	held := op != ""
	if got != want || rt.HoldOp != op || registry.IsHold(rt.Status) != held || (!held && rt.Status != "ready") {
		w.t.Fatalf("%s: %s's row is %s %q at %+v, want %q at %+v", when, b.name, rt.Status, rt.HoldOp, got, op, want)
	}
}

// An abort from landed: the source reopens at the abort's sequence, the
// target's row is gone, and finish leaves the source's row where the abort
// put it.
func offlineMoveAbortedFromLanded(t *testing.T) {
	w := newE2EWorld(t, landOpts{lifetime: true})
	w.begin()
	w.requirePair(w.ie, registry.Pair{Incarnation: 1, ServingSeq: 1}, w.id, "after start")
	w.seal()
	w.flipAndLand()
	if st := w.wd.record().Move.State; st != provision.OfflineLanded {
		t.Fatalf("fixture: state %s, want landed", st)
	}
	w.requirePair(w.uk, registry.Pair{Incarnation: 1, ServingSeq: 1}, w.id, "after the landing")

	w.accept("abort", "", provision.OfflineReverting)
	w.until("the revert", nextIs("finish"))
	w.requirePair(w.ie, registry.Pair{Incarnation: 1, ServingSeq: 2}, "", "after the revert")
	w.finish("aborted")
	w.requireRecordDiff("after the abort")
	w.tickAll()
	w.requirePair(w.ie, registry.Pair{Incarnation: 1, ServingSeq: 2}, "", "after finish")
	if rt := w.uk.row(offHost); rt != nil {
		t.Fatalf("uk-box has a row after the abort: %+v", rt)
	}
	if !w.ie.lists(offHost) || w.uk.lists(offHost) {
		t.Fatalf("after the abort: ie lists %v, uk lists %v", w.ie.lists(offHost), w.uk.lists(offHost))
	}
	if rec := w.wd.record(); rec.MoveSeq != 3 || rec.Move != nil {
		t.Fatalf("after finish the record is at move_seq %d, move %+v", rec.MoveSeq, rec.Move)
	}
	w.requireServes(w.ie, keptArchive(w.id)...)
}

// The target's open releases from the record it observes under the locks,
// through armOffline's releaser: a record that moved on between the pass's
// listing and the release is not released for, and the row stays held.
func offlineReleaseSkipsAMovedRecord(t *testing.T) {
	w := newE2EWorld(t, landOpts{lifetime: true})
	probe := moveCfg{}
	armOffline(&probe, t.TempDir(), w.uk.reg, nil, nil, hostwrite.Config{}, w.uk.getenv)
	if probe.ReleaseHoldSeq == nil {
		t.Fatal("armOffline wires no ReleaseHoldSeq")
	}
	w.begin()
	w.seal()
	w.flipAndLand()
	w.accept("open", "", provision.OfflineOpen)
	moved := 0
	w.uk.w.cfg.beforeOfflineRelease = func(host string) {
		if moved > 0 {
			return
		}
		moved++
		w.wd.move(provision.OfflineFinishingTransition(w.id, nil))
	}
	w.tick(w.uk)
	if moved != 1 {
		t.Fatal("fixture: the target's open never reached its release")
	}
	w.requirePair(w.uk, registry.Pair{Incarnation: 1, ServingSeq: 1}, w.id, "after a release over a moved record")
	if st := w.wd.record().Move.State; st != provision.OfflineFinishing {
		t.Fatalf("fixture: state %s", st)
	}
}

// requireRowAt: b's row is held by op at incarnation inc ("" is ready).
func (w *e2eWorld) requireRowAt(b *offBox, inc uint64, op, when string) registry.Route {
	w.t.Helper()
	rt := b.row(offHost)
	if rt == nil || rt.Incarnation != inc || rt.HoldOp != op || (op != "" && !registry.IsHold(rt.Status)) || (op == "" && rt.Status != "ready") {
		w.t.Fatalf("%s: %s's row %+v, want %q at incarnation %d", when, b.name, rt, op, inc)
	}
	return *rt
}

// A claims-on box reads no slot and holds through SetHoldIf, so its rows
// can carry an incarnation the record has since left (a hostname recreated
// under rows the box still holds). The open and the revert release through
// today's ReleaseHold, so such a row is released, never wedged.
func offlineClaimsOnOlderRow(t *testing.T, revert bool) {
	w := newE2EWorld(t, landOpts{incarnation: 1})
	if w.ie.w.cfg.Judge != nil || w.uk.w.cfg.Judge != nil {
		t.Fatal("fixture: a box has a judge")
	}
	w.begin()
	w.requireRowAt(w.ie, 1, w.id, "after start")
	w.seal()
	w.flipAndLand()
	w.requireRowAt(w.uk, 1, w.id, "after the landing")
	w.wd.reincarnate(2)
	if !revert {
		w.accept("open", "", provision.OfflineOpen)
		w.until("the open", nextIs("finish"))
		w.requireRowAt(w.uk, 1, "", "after open")
		return
	}
	w.accept("abort", "", provision.OfflineReverting)
	w.until("the revert", nextIs("finish"))
	w.requireRowAt(w.ie, 1, "", "after the revert")
	if rt := w.uk.row(offHost); rt != nil {
		t.Fatalf("uk-box has a row after the revert: %+v", rt)
	}
}

// The releaser armOffline installs, not a test override: it opens a held
// row with the release's pair and touches the stage-requested marker.
func offlineArmedReleaser(t *testing.T) {
	dd := t.TempDir()
	reg, err := registry.Open(filepath.Join(dd, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	const op = "mv_abcdefghijklmnopqrstuvwxyz"
	if err := reg.Upsert(registry.Route{Host: offHost, Kind: "instance", Socket: "/s", Status: "landing", HoldOp: op, Incarnation: 1, ServingSeq: 1}); err != nil {
		t.Fatal(err)
	}
	cfg := moveCfg{}
	armOffline(&cfg, dd, reg, nil, nil, hostwrite.Config{}, func(string) string { return "" })
	if cfg.ReleaseHoldSeq == nil || cfg.ReleaseHold == nil {
		t.Fatal("armOffline wires no releaser")
	}
	marker := filepath.Join(dd, stageRequestMarker)
	if lexists(marker) {
		t.Fatal("fixture: the stage marker exists before the release")
	}
	ok, err := cfg.ReleaseHoldSeq(offHost, op, registry.Pair{Incarnation: 1, ServingSeq: 2})
	if err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	rt, err := reg.Get(offHost)
	if err != nil || rt == nil || rt.Status != "ready" || rt.HoldOp != "" || rt.Incarnation != 1 || rt.ServingSeq != 2 {
		t.Fatalf("after the release: %+v %v", rt, err)
	}
	if !lexists(marker) { // the first request writes at once (stageThrottle)
		t.Fatal("the release did not touch the stage-requested marker")
	}
	// A release that changes nothing touches nothing. The first release
	// advanced cfg's stage throttle, so a request through it now would be
	// deferred and the marker's absence would prove nothing: the second
	// release goes through a freshly armed releaser, whose first request
	// writes at once (final review F6).
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	fresh := moveCfg{}
	armOffline(&fresh, dd, reg, nil, nil, hostwrite.Config{}, func(string) string { return "" })
	if ok, err := fresh.ReleaseHoldSeq(offHost, op, registry.Pair{Incarnation: 1, ServingSeq: 2}); err != nil || ok {
		t.Fatalf("a second release: %v %v", ok, err)
	}
	if lexists(marker) {
		t.Fatal("a release that changed nothing touched the marker")
	}
}

// ---- carlos move offline run over the two boxes (plan 2026-11-15-offline-move-run, Task 7) ----

// e2eRunPost is one POST a run or a hand made, with the record either side
// of it.
type e2eRunPost struct {
	hand          bool
	pending       bool // a Ctrl-C was pending as the run dispatched it
	afterAbort    bool // the run had taken a pre-open Ctrl-C (InterruptAbort) before it
	verb, id      string
	code          int
	lost          bool // the reply was lost after the door answered
	limited       bool // the rate limit answered it: it reached no door
	stale         bool // the run had made no status read since its last POST
	before, after e2eRecSnap
}

// e2eRecSnap is the part of the record a POST is judged by.
type e2eRecSnap struct {
	id, state string
	opened    bool
	raw       string // the record's bytes: a write changes them
	last      *provision.MoveOutcome
}

func (s e2eRecSnap) String() string { return s.id + "@" + s.state }

func (w *e2eWorld) snap() e2eRecSnap {
	w.t.Helper()
	rec := w.wd.record()
	s := e2eRecSnap{state: "none", raw: string(w.recordRaw()), last: rec.LastMove}
	if rec.Move != nil {
		s.id, s.state, s.opened = rec.Move.ID, rec.Move.State, rec.Move.OpenedAt != nil
	}
	return s
}

// e2eRunDoors is the run's offlinerun.Transport over the console's real
// HTTP doors: the production doors (offlinerun.HTTPDoors) and their status
// classifier run over it, as they do over the CLI's wire, so what the run
// sends, how it reads an answer and what a status failure means are the
// production code's, not a model's. Each call is one request. The faults
// are the wire's: lose throws a reply away after the door answered it (the
// write, if any, has committed); limit answers a POST 429 before any door;
// statusFault answers a status read itself. Every POST is kept with the
// record either side of it.
type e2eRunDoors struct {
	w        *e2eWorld
	tokens   map[bool]*e2eToken // the run's and the hand's
	posts    []e2eRunPost
	lose     func(verb string) bool
	limit    func(verb string) bool
	accepted func(verb string) // called after a POST the door accepted
	// beforeRunPost, when set, runs as the run is about to send verb:
	// after its status read, before its POST (a second operator's hand in
	// between, Astra branch round 1, finding 1).
	beforeRunPost func(verb string)
	// ints is the run's Ctrl-Cs, aborted that it has taken a pre-open
	// one: each run POST is kept with both as it was dispatched.
	ints    *offlinerun.Interrupts
	aborted bool
	// onStatus, when set, runs inside each status read. A Ctrl-C it
	// presses ends the read, as it ends the CLI's: unanswered, unless
	// deliver says the answer got through first.
	onStatus func()
	deliver  func() bool
	// onLimit, when set, runs as the rate limit answers a POST.
	onLimit func()
	// statusFault, when set, may answer a status read itself.
	statusFault func() (offlinerun.Exchange, bool)
	// reads counts the run's status reads; sent every request it made.
	// lastView is the latest status view the run was answered with, and
	// mine the move its create-only stage made.
	reads, sent int
	lastView    offlinerun.View
	mine        string
	// fresh: the run has read status since its last POST. The loop does
	// at most one thing a read, so a POST with no read before it was not
	// decided by the loop: a door sent it again by itself.
	fresh bool
}

// e2eToken is a CLI login's token and the requests it has made. The
// console allows a token 60 instance requests a minute; the run makes at
// most two a tick, 2 s apart (one status read, one POST), but the test's
// ticks take no wall time, so a token is swapped for a fresh login's every
// 50 requests, as the minute passing would.
type e2eToken struct {
	token string
	n     int
}

func (d *e2eRunDoors) do(hand bool, method, u, body string) (int, string) {
	d.w.t.Helper()
	if d.tokens == nil {
		d.tokens = map[bool]*e2eToken{}
	}
	tk := d.tokens[hand]
	if tk == nil || tk.n >= 50 {
		tk = &e2eToken{token: d.w.mint()}
		d.tokens[hand] = tk
	}
	tk.n++
	return d.w.doAs(tk.token, method, u, body)
}

// Do is one request of the run's (offlinerun.Transport).
func (d *e2eRunDoors) Do(ctx context.Context, method, tail string, body any) offlinerun.Exchange {
	d.sent++
	if method == http.MethodGet {
		d.reads++
		d.fresh = true
		if d.statusFault != nil {
			if x, ok := d.statusFault(); ok {
				return x
			}
		}
		code, out := d.do(false, http.MethodGet, d.w.base, "")
		if d.onStatus != nil {
			d.onStatus()
		}
		if ctx.Err() != nil && (d.deliver == nil || !d.deliver()) {
			return offlinerun.Exchange{} // the Ctrl-C ended the read
		}
		if code == http.StatusOK {
			var v offlinerun.View
			if json.Unmarshal([]byte(out), &v) == nil {
				d.lastView = v
			}
		}
		return offlinerun.Exchange{Status: code, Body: []byte(out)}
	}
	verb := strings.TrimPrefix(tail, "/")
	if tail == "" {
		verb = offlinerun.VerbStart
	}
	sent, _ := body.(map[string]any)
	id, _ := sent["id"].(string)
	pending, aborted, stale := d.ints.Pending(), d.aborted, !d.fresh
	d.fresh = false
	if d.beforeRunPost != nil && verb != "nudge" {
		d.beforeRunPost(verb)
	}
	if d.limit != nil && d.limit(verb) {
		// The rate limit answers before any door: nothing is asked of it.
		snap := d.w.snap()
		d.posts = append(d.posts, e2eRunPost{verb: verb, id: id, code: http.StatusTooManyRequests, limited: true,
			pending: pending, afterAbort: aborted, stale: stale, before: snap, after: snap})
		if d.onLimit != nil {
			d.onLimit()
		}
		return offlinerun.Exchange{Status: http.StatusTooManyRequests}
	}
	raw, _ := json.Marshal(body)
	code, out := d.send(false, verb, id, d.w.base+tail, string(raw))
	last := &d.posts[len(d.posts)-1]
	last.pending, last.afterAbort, last.stale = pending, aborted, stale
	if d.mine == "" && verb == offlinerun.VerbStage && id == "" && code == http.StatusAccepted {
		d.mine = last.after.id
	}
	if last.lost {
		return offlinerun.Exchange{}
	}
	return offlinerun.Exchange{Status: code, Body: []byte(out)}
}

// post sends one door by a second operator's hand: no id and no "new", as
// the hand verbs send it.
func (d *e2eRunDoors) post(hand bool, verb, id string) (int, string) {
	body := map[string]any{}
	if id != "" {
		body["id"] = id
	}
	if verb == offlinerun.VerbStage || verb == offlinerun.VerbStart {
		body["region"] = "uk"
	}
	raw, _ := json.Marshal(body)
	u := d.w.base
	if verb != offlinerun.VerbStart {
		u += "/" + verb
	}
	return d.send(hand, verb, id, u, string(raw))
}

// send is one POST to the console, kept with the record either side.
func (d *e2eRunDoors) send(hand bool, verb, id, u, raw string) (int, string) {
	p := e2eRunPost{hand: hand, verb: verb, id: id, before: d.w.snap()}
	code, out := d.do(hand, http.MethodPost, u, raw)
	p.code, p.after = code, d.w.snap()
	p.lost = !hand && d.lose != nil && d.lose(verb)
	d.posts = append(d.posts, p)
	if p.code >= 200 && p.code <= 299 && d.accepted != nil {
		d.accepted(verb)
	}
	return code, out
}

// e2ePressWatch is the simulation's Watcher: it may press Ctrl-C while it
// "writes" (Saw, Acting), and keeps every Ctrl-C the run took.
type e2ePressWatch struct {
	press  func()
	doors  *e2eRunDoors
	kinds  []offlinerun.Interrupt
	takes  int
	pressN *int
	// unread counts the status reads that got no view; bad keeps each
	// abort the run promised (InterruptAbort) with the view it had read
	// last not its own move in a state abort applies to (invariant C).
	unread int
	bad    []string
}

func (w *e2ePressWatch) Unread(bool, time.Duration) { w.unread++ }

func (w *e2ePressWatch) Saw(offlinerun.View)                         { w.press() }
func (w *e2ePressWatch) Acting(offlinerun.Action, offlinerun.Memory) { w.press() }
func (w *e2ePressWatch) Withdrawn(offlinerun.Action)                 {}
func (w *e2ePressWatch) Acted(offlinerun.Action, offlinerun.Result, offlinerun.Memory) {
}
func (w *e2ePressWatch) Interrupted(i offlinerun.Interrupt, _ offlinerun.Memory) {
	w.kinds = append(w.kinds, i)
	if i == offlinerun.InterruptAbort {
		w.doors.aborted = true
		switch v := w.doors.lastView; {
		case v.ID == "" || v.ID != w.doors.mine:
			w.bad = append(w.bad, fmt.Sprintf("promised an abort on a view of %q in %s; the run's move is %q", v.ID, v.State, w.doors.mine))
		case v.State == provision.OfflineOpen || v.State == provision.OfflineFinishing || v.State == "none":
			w.bad = append(w.bad, "promised an abort on a view in "+v.State)
		}
	}
}

// runVerbs lists the run's POSTs that reached a door, as "<verb>" in order.
func (d *e2eRunDoors) runVerbs() []string {
	var out []string
	for _, p := range d.posts {
		if !p.hand && !p.limited {
			out = append(out, p.verb)
		}
	}
	return out
}

// e2eQuiet is a Watcher that watches nothing.
type e2eQuiet struct{}

func (e2eQuiet) Saw(offlinerun.View)                                           {}
func (e2eQuiet) Acting(offlinerun.Action, offlinerun.Memory)                   {}
func (e2eQuiet) Withdrawn(offlinerun.Action)                                   {}
func (e2eQuiet) Acted(offlinerun.Action, offlinerun.Result, offlinerun.Memory) {}
func (e2eQuiet) Interrupted(offlinerun.Interrupt, offlinerun.Memory)           {}
func (e2eQuiet) Unread(bool, time.Duration)                                    {}

// e2eSerialOnly is the boxes woken by the serial and by nothing else: each
// box's fastTick (the real serial rule) with the agent's pass set behind
// it, as e2eLoops; no re-assert loop and no timed pass. deaf, when set, is
// asked before each pass the serial earned: true and the box misses that
// wake (fastTick has taken the serial; the pass does not run), as a box
// whose read of the bump was lost.
type e2eSerialOnly struct {
	w      *e2eWorld
	fast   map[*offBox]*fastDeps
	clock  func() time.Time // the boxes' clock, which their reports are written by
	tickAt time.Time
	deaf   func(b *offBox) bool
	// stop, when set, may arm the agent to stop part way through the pass it
	// is about to run (simStops). An agent that starts again runs its passes.
	stop     func(b *offBox)
	passes   int
	missed   int
	rendered string // the move whose source config was rendered
}

func (w *e2eWorld) serialOnly(deaf func(b *offBox) bool, clock func() time.Time) *e2eSerialOnly {
	s := &e2eSerialOnly{w: w, fast: map[*offBox]*fastDeps{}, clock: clock, tickAt: clock(), deaf: deaf}
	for _, b := range w.boxes() {
		s.fast[b] = &fastDeps{reg: restartTestRegistry(w.t), store: w.rs, fullPass: func(context.Context) {
			if s.deaf != nil && s.deaf(b) {
				s.missed++
				return
			}
			s.passes++
			if s.stop != nil {
				s.stop(b)
			}
			before := len(w.stops)
			w.tickAt(b, s.clock())
			if len(w.stops) > before {
				w.tickAt(b, s.clock())
			}
		}}
	}
	s.round() // the boot read seeds each box's serial
	return s
}

// round is one fastTick on each box, past the clamp; it reports whether a
// box took a serial move (ran its pass or missed it).
func (s *e2eSerialOnly) round() bool {
	before := s.passes + s.missed
	s.tickAt = s.tickAt.Add(fastFullClamp + time.Second)
	for _, b := range s.w.boxes() {
		fastTick(context.Background(), s.fast[b], s.tickAt)
	}
	return s.passes+s.missed > before
}

// settle runs rounds until no box takes a serial move (a pass can bump the
// serial again), then renders the source's config once its row is held for
// a move, standing in for config sync's render at rest as begin does.
func (s *e2eSerialOnly) settle() {
	t := s.w.t
	t.Helper()
	for rounds := 0; s.round(); rounds++ {
		if rounds > 6 {
			t.Fatal("the serial kept moving after six rounds of passes")
		}
	}
	rec := s.w.wd.record()
	if mv := rec.Move; mv != nil && mv.ID != s.rendered && mv.State == provision.OfflineStopping {
		if rt := s.w.ie.row(offHost); rt != nil && rt.HoldOp == mv.ID {
			s.w.id, s.rendered = mv.ID, mv.ID
			s.w.renderSourceConfig()
		}
	}
}

// e2eRun drives one offlinerun.Runner over the world: the production loop
// (Runner.Run) over the production doors (offlinerun.HTTPDoors) over the
// console's real handlers. The world's time is the loop's waits: each one
// moves the virtual clock on by what the loop asked for (a poll's 2 s, or
// the back-off after a rate limit), wakes the boxes by the serial only,
// and runs between (a second operator, say). It answers how the run ended;
// err is the loop's own error, when its first status reads never answered.
type e2eRun struct {
	w       *e2eWorld
	doors   *e2eRunDoors
	boxes   *e2eSerialOnly
	policy  offlinerun.Policy
	now     time.Duration
	between func()
	ticks   int
	err     error
	// ints and watch, when set, are the run's Ctrl-Cs and its Watcher
	// (e2eQuiet when nil).
	ints  *offlinerun.Interrupts
	watch offlinerun.Watcher
}

func (r *e2eRun) probe(context.Context) int {
	// The edge serves the target from its registry: a ready row, not held.
	if rt := r.w.uk.row(offHost); rt != nil && rt.Status == "ready" && rt.HoldOp == "" {
		return http.StatusOK
	}
	return http.StatusServiceUnavailable
}

func (r *e2eRun) run(maxTicks int) offlinerun.Done {
	t := r.w.t
	t.Helper()
	var watch offlinerun.Watcher = e2eQuiet{}
	if r.watch != nil {
		watch = r.watch
	}
	doors := &offlinerun.HTTPDoors{Wire: r.doors, Region: "uk", Interrupts: r.ints}
	runner := &offlinerun.Runner{Doors: doors, Probe: r.probe, Policy: r.policy,
		Clock: func() time.Duration { return r.now }, Poll: offlinerun.DefaultPoll, Watch: watch, Interrupts: r.ints}
	runner.After = func(d time.Duration) <-chan time.Time {
		if r.ticks++; r.ticks > maxTicks {
			t.Fatalf("the run did not end in %d ticks; the record is %s; POSTs %v", maxTicks, r.w.snap(), r.doors.runVerbs())
		}
		r.now += d
		r.boxes.settle()
		if r.between != nil {
			r.between()
			r.boxes.settle()
		}
		fired := make(chan time.Time, 1)
		fired <- time.Time{}
		return fired
	}
	done, _, err := runner.Run(context.Background(), offlinerun.NewMemory(""))
	r.err = err
	return done
}

// newRun is a run over w, before anything is posted: the source's timers
// are kept for requireTarget.
func (w *e2eWorld) newRun(deaf func(b *offBox) bool) *e2eRun {
	w.t.Helper()
	timers, err := w.ie.reg.TimersFor(offHost)
	if err != nil {
		w.t.Fatal(err)
	}
	w.srcTimers = map[string]registry.Timer{}
	for _, tm := range timers {
		w.srcTimers[tm.Name] = tm
	}
	// One clock for the run, the boxes' reports and the doors' judgement
	// of their freshness: the run's virtual time from now. Without it the
	// boxes wrote reports on the wall clock while the run's budgets ran on
	// its own, and a seed's outcome could hang on how fast the machine was
	// (Astra branch round 1, finding 10).
	r := &e2eRun{w: w, doors: &e2eRunDoors{w: w}, policy: offlinerun.DefaultPolicy()}
	base := time.Now()
	clock := func() time.Time { return base.Add(r.now) }
	w.srv.UseOfflineClockForTest(clock)
	r.boxes = w.serialOnly(deaf, clock)
	return r
}

// e2eRunHappy is the run's POSTs on a move nothing goes wrong with. The
// nudge between the two finishes is not a fault: on the first finish's bump
// the source's pass reconciles before its moves pass reads the record at
// offline-finishing, so its row is still there and it reports gone only on
// its next pass (offlineSourceGone), which only the nudge's bump starts.
const e2eRunHappy = "stage,start,seal,flip,open,finish,nudge,finish"

// TestOfflineMoveRunE2E is the two-box witness for carlos move offline
// run's loop: offlinerun.Runner's Run over its production doors
// (offlinerun.HTTPDoors), over the console's real handlers, and both boxes'
// production passes woken only by the serial (the
// doors' bumps and the boxes' own), nothing else. The move goes from
// nothing through a stage round to done and the target holds the source's
// instance. Then a box that misses one wake: the move stands still until
// the run's nudge, whose bump alone gets it going, at every step a box
// does. Without the nudge the same miss stalls the stop until its budget
// aborts the move.
func TestOfflineMoveRunE2E(t *testing.T) {
	t.Run("done by the loop, woken by the serial", func(t *testing.T) {
		w := newE2EWorld(t, landOpts{})
		r := w.newRun(nil)
		done := r.run(200)
		if done.Exit != offlinerun.ExitDone || done.Reason != offlinerun.ReasonDone {
			t.Fatalf("the run ended %+v; POSTs %v", done, r.doors.runVerbs())
		}
		if got := strings.Join(r.doors.runVerbs(), ","); got != e2eRunHappy {
			t.Fatalf("POSTs %s, want %s", got, e2eRunHappy)
		}
		rec := w.wd.record()
		if rec.Move != nil || rec.LastMove == nil || rec.LastMove.Outcome != "done" || rec.LastMove.ID != w.id || rec.Region != "uk" {
			t.Fatalf("after the run: region %q, move %+v, last %+v", rec.Region, rec.Move, rec.LastMove)
		}
		for _, p := range r.doors.posts[1:] {
			if p.id != w.id {
				t.Fatalf("%s named %q, the move is %s", p.verb, p.id, w.id)
			}
		}
		if r.boxes.passes == 0 || r.boxes.missed != 0 {
			t.Fatalf("passes %d, missed %d", r.boxes.passes, r.boxes.missed)
		}
		w.requireTarget()
		w.requireTombstoneLifted()
		if rt := w.ie.row(offHost); rt != nil {
			t.Fatalf("ie-box still has a row after finish: %+v", rt)
		}
		w.requireServes(w.uk)
		t.Logf("%d ticks, %d serial passes", r.ticks, r.boxes.passes)
	})
	// The box that acts on each accepted door's bump, made to miss it.
	for _, c := range []struct {
		verb, box string
	}{
		{offlinerun.VerbStage, "ie-box"},  // the stager's round
		{offlinerun.VerbStart, "ie-box"},  // the source's stop
		{offlinerun.VerbSeal, "ie-box"},   // the sealer
		{offlinerun.VerbFlip, "uk-box"},   // the target's landing
		{offlinerun.VerbOpen, "uk-box"},   // the target's open
		{offlinerun.VerbFinish, "ie-box"}, // the source's park ends (the first finish)
	} {
		t.Run(c.box+" misses the "+c.verb+" bump, the nudge wakes it", func(t *testing.T) {
			w := newE2EWorld(t, landOpts{})
			armed := false
			r := w.newRun(func(b *offBox) bool {
				if armed && b.name == c.box {
					armed = false
					return true
				}
				return false
			})
			once := false
			r.doors.accepted = func(verb string) {
				if verb == c.verb && !once {
					armed, once = true, true
				}
			}
			done := r.run(300)
			if done.Exit != offlinerun.ExitDone {
				t.Fatalf("the run ended %+v; POSTs %v", done, r.doors.runVerbs())
			}
			if r.boxes.missed != 1 {
				t.Fatalf("%s missed %d wakes, want 1", c.box, r.boxes.missed)
			}
			// Between the missed wake and the nudge the record stood still:
			// every POST is the run's own, and the first after the missed
			// door is the nudge, with the record as the door left it.
			var door e2eRunPost
			var after []e2eRunPost
			for i, p := range r.doors.posts {
				if p.verb == c.verb && p.code == http.StatusAccepted {
					door, after = p, r.doors.posts[i+1:]
					break
				}
			}
			if len(after) == 0 || after[0].verb != "nudge" {
				t.Fatalf("after %s the run posted %v, want a nudge first", c.verb, r.doors.runVerbs())
			}
			if after[0].before.raw != door.after.raw {
				t.Fatalf("the record moved between %s and the nudge: %s, then %s", c.verb, door.after, after[0].before)
			}
			if after[0].before.raw != after[0].after.raw {
				t.Fatal("the nudge wrote the record")
			}
			got := strings.Join(r.doors.runVerbs(), ",")
			want := strings.Replace(e2eRunHappy, c.verb, c.verb+",nudge", 1)
			if got != want {
				t.Fatalf("POSTs %s, want %s", got, want)
			}
			w.requireTarget()
		})
	}
	// A second operator takes the host over between the run's stage and its
	// next read: aborts the run's move, finishes it once the boxes have
	// reverted, and stages their own. The run is bound to the move its
	// stage made, so it stops and sends nothing for theirs.
	t.Run("a second operator takes the host over before the run's first read", func(t *testing.T) {
		w := newE2EWorld(t, landOpts{})
		r := w.newRun(nil)
		taken := false
		r.between = func() {
			if taken {
				return
			}
			taken = true
			for _, verb := range []string{offlinerun.VerbAbort, offlinerun.VerbFinish, offlinerun.VerbStage} {
				if code, out := r.doors.post(true, verb, ""); code != http.StatusAccepted {
					t.Fatalf("hand %s = %d %s", verb, code, out)
				}
				r.boxes.settle()
			}
		}
		done := r.run(50)
		if done.Exit != offlinerun.ExitStopped || done.Reason != offlinerun.ReasonOtherMove {
			t.Fatalf("the run ended %+v; POSTs %v", done, r.doors.runVerbs())
		}
		if got := strings.Join(r.doors.runVerbs(), ","); got != "stage" {
			t.Fatalf("the run posted %s", got)
		}
		mine, theirs := r.doors.posts[0].after.id, w.snap().id
		if mine == "" || theirs == "" || mine == theirs {
			t.Fatalf("the run's move %q, the record's %q", mine, theirs)
		}
	})
	// A second operator stages between the run's first status read and its
	// stage. The run's stage is create-only: the door refuses it, their
	// move is left exactly as they wrote it, and the run ends with exit 5
	// having sent nothing else.
	t.Run("a second operator stages between the run's read and its stage", func(t *testing.T) {
		w := newE2EWorld(t, landOpts{})
		r := w.newRun(nil)
		r.doors.beforeRunPost = func(verb string) {
			if verb == offlinerun.VerbStage && w.snap().id == "" {
				if code, out := r.doors.post(true, offlinerun.VerbStage, ""); code != http.StatusAccepted {
					t.Fatalf("hand stage = %d %s", code, out)
				}
			}
		}
		done := r.run(20)
		if done.Exit != offlinerun.ExitRefused {
			t.Fatalf("the run ended %+v; POSTs %v", done, r.doors.runVerbs())
		}
		if got := strings.Join(r.doors.runVerbs(), ","); got != "stage" {
			t.Fatalf("the run posted %s", got)
		}
		hand, mine := r.doors.posts[0], r.doors.posts[1]
		if !hand.hand || mine.hand || mine.code != http.StatusConflict {
			t.Fatalf("POSTs %+v", r.doors.posts)
		}
		if mine.before.raw != mine.after.raw || mine.after.id != hand.after.id {
			t.Fatalf("the run's refused stage changed their move: %s -> %s", mine.before, mine.after)
		}
	})
	// The run's first stage commits and its reply is lost. The next read
	// shows a move the run cannot prove is its own: it stops with exit 4
	// and sends nothing more, for the operator to resume by id.
	t.Run("the run's first stage reply is lost", func(t *testing.T) {
		w := newE2EWorld(t, landOpts{})
		r := w.newRun(nil)
		lost := false
		r.doors.lose = func(verb string) bool {
			if verb == offlinerun.VerbStage && !lost {
				lost = true
				return true
			}
			return false
		}
		done := r.run(20)
		if done.Exit != offlinerun.ExitStopped || done.Reason != offlinerun.ReasonStageUncertain {
			t.Fatalf("the run ended %+v; POSTs %v", done, r.doors.runVerbs())
		}
		if got := strings.Join(r.doors.runVerbs(), ","); got != "stage" {
			t.Fatalf("the run posted %s", got)
		}
		if end := w.snap(); end.id == "" || end.id != r.doors.posts[0].after.id || end.state != provision.OfflineStaging {
			t.Fatalf("the record is %s", end)
		}
	})
	// Without the nudge (NudgeAfter past every budget) the same miss stalls
	// the stop: nothing moves until the stop's budget aborts the move, and
	// the abort's bump reverts it.
	t.Run("no nudge: the missed stop stalls until the budget aborts", func(t *testing.T) {
		w := newE2EWorld(t, landOpts{})
		armed := false
		r := w.newRun(func(b *offBox) bool {
			if armed && b.name == "ie-box" {
				armed = false
				return true
			}
			return false
		})
		r.policy.NudgeAfter, r.policy.NudgeEvery = time.Hour, time.Hour
		r.doors.accepted = func(verb string) {
			if verb == offlinerun.VerbStart {
				armed = true
			}
		}
		done := r.run(300)
		if done.Exit != offlinerun.ExitAborted {
			t.Fatalf("the run ended %+v; POSTs %v", done, r.doors.runVerbs())
		}
		if got := strings.Join(r.doors.runVerbs(), ","); got != "stage,start,abort,finish" {
			t.Fatalf("POSTs %s", got)
		}
		if r.now < offlinerun.DefaultStop {
			t.Fatalf("aborted after %s, before the stop budget", r.now)
		}
		rec := w.wd.record()
		if rec.Move != nil || rec.LastMove == nil || rec.LastMove.Outcome != "aborted" || rec.Region != "" && rec.Region != "ie" {
			t.Fatalf("after the run: region %q, move %+v, last %+v", rec.Region, rec.Move, rec.LastMove)
		}
		w.tickAll()
		if !w.ie.lists(offHost) {
			t.Fatal("ie-box does not serve the host after the abort")
		}
	})
}

// TestOfflineMoveRunSimulation is Task 7's seeded simulation: the run's
// production loop, gate, doors and status classifier (offlinerun.Runner.Run
// over offlinerun.HTTPDoors) over the two-box world as TestOfflineMoveRunE2E
// drives it, with, at points each seed picks, replies lost after the door
// answered (the write, if any, committed), POSTs and status reads the rate
// limit answers, status reads that fail in ways that pass (no answer, a
// 5xx, a body cut short) and, on some seeds, one that will not (a revoked
// token, a redirect to a login page, a 200 that is not a status view),
// Ctrl-Cs wherever one can land, serial wakes a box misses, agents that stop at
// a crash point and start again (simStops), and a second operator
// posting any door by hand between ticks (no id, as the hand verbs send) or
// taking the host over (abort, finish, a stage of their own). Half the seeds
// run on short budgets, so the run's own aborts land at random points too.
// Every seed must keep:
//   - the run's POSTs name its own move: the first is the stage that made
//     it, every later one carries its id, never another move's;
//   - one writer per step: no record transition is written twice;
//   - no abort from the run once the move was open, and a nudge never
//     writes the record;
//   - the run ends cleared, done or aborted as last says (exit 0 or 3), or
//     stopped (exit 4) with the record still carrying a move in a named
//     state;
//   - invariant A: no POST leaves with a Ctrl-C pending, and no forward
//     POST after a Ctrl-C before open, the rate limit's answers included
//     (each is one request, and the next is decided afresh);
//   - invariant B: a status read that won't pass ends the run at that
//     read, with nothing sent after it; one that may pass never does;
//   - invariant C: the run promises an abort only with its own move's
//     view in hand, in a state abort applies to;
//   - one writer after every pass, and once a move is done or aborted, every
//     row acknowledged before the stop and nothing left under moves/ but an
//     aborted move's archive (movesoffline_e2e_safety_test.go).
//
// CI runs offlineRunSimSeeds seeds; OFFLINE_RUN_SIM_SEEDS=<n> runs n.
func TestOfflineMoveRunSimulation(t *testing.T) {
	seeds := offlineRunSimSeeds
	if v := os.Getenv("OFFLINE_RUN_SIM_SEEDS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("OFFLINE_RUN_SIM_SEEDS=%q", v)
		}
		seeds = n
	}
	var all offlineRunSimTally
	for seed := 1; seed <= seeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			all.add(offlineRunSim(t, uint64(seed)))
		})
	}
	t.Logf("%d seeds: %+v", seeds, all)
	// The faults happened: a simulation that injected none proves nothing.
	if !t.Failed() && seeds >= offlineRunSimSeeds &&
		(all.done == 0 || all.aborted == 0 || all.stopped == 0 || all.refused == 0 || all.runAborts == 0 || all.lost == 0 || all.missed == 0 || all.handWrites == 0 ||
			all.pressAbort == 0 || all.pressOpen == 0 || all.pressStop == 0 ||
			all.limited == 0 || all.unread == 0 || all.gone == 0 || all.goneFirst == 0 ||
			all.stops == 0 || all.stopsOnce == 0) {
		t.Fatalf("the seeds did not exercise every fault and ending: %+v", all)
	}
}

// offlineRunSimSeeds is how many seeds CI runs.
const offlineRunSimSeeds = 50

// The simulation's odds: a reply lost, a serial wake missed, and a hand
// POST between two ticks.
const (
	simLoseReply = 0.15
	simMissWake  = 0.2
	simHandDoor  = 0.04
	simTakeOver  = 0.005
	// simHandBeforePost is a hand POST between the run's read and its POST;
	// simHandStagesFirst a hand stage before the run's first stage.
	simHandBeforePost  = 0.04
	simHandStagesFirst = 0.06
	simLoseFirstStage  = 0.03
	// simPress is a Ctrl-C at each point one can land on, on the seeds
	// that press.
	simPress = 0.015
	// simLimitPost is a POST the rate limit answers; simStatusPasses a
	// status read that fails in a way that may pass; simStatusGone, on the
	// seeds that have one, a status read that will not (the run ends).
	simLimitPost    = 0.06
	simStatusPasses = 0.06
	simStatusGone   = 0.06
)

type offlineRunSimTally struct {
	done, aborted, stopped int
	refused                int
	// Ctrl-Cs: pressed, taken by the run, and of those the first before
	// open (abort), after open (or an open with no answer), and the rest
	// (a second one, or before anything was sent).
	pressed, taken                   int
	pressAbort, pressOpen, pressStop int
	lost, missed, handPosts          int
	handWrites, nudges, ticks        int
	runAborts                        int
	// limited: POSTs the rate limit answered. unread: status reads that
	// got no view. gone: runs a status read that won't pass ended, and
	// goneFirst those it ended before any view.
	limited, unread, gone, goneFirst int
	// stops: agents that stopped at a crash point, and stopsOnce those at a
	// point around the promotion, the release, the finish or the revert.
	stops, stopsOnce int
}

func (a *offlineRunSimTally) add(b offlineRunSimTally) {
	a.done += b.done
	a.aborted += b.aborted
	a.stopped += b.stopped
	a.refused += b.refused
	a.pressed += b.pressed
	a.taken += b.taken
	a.pressAbort += b.pressAbort
	a.pressOpen += b.pressOpen
	a.pressStop += b.pressStop
	a.lost += b.lost
	a.missed += b.missed
	a.handPosts += b.handPosts
	a.handWrites += b.handWrites
	a.nudges += b.nudges
	a.ticks += b.ticks
	a.runAborts += b.runAborts
	a.limited += b.limited
	a.unread += b.unread
	a.gone += b.gone
	a.goneFirst += b.goneFirst
	a.stops += b.stops
	a.stopsOnce += b.stopsOnce
}

// stopsTally counts the points the agents of one run stopped at.
func stopsTally(stops []string) offlineRunSimTally {
	tally := offlineRunSimTally{stops: len(stops)}
	for _, p := range stops {
		if slices.Contains(simStopsOnce, p) {
			tally.stopsOnce++
		}
	}
	return tally
}

func offlineRunSim(t *testing.T, seed uint64) offlineRunSimTally {
	rng := rand.New(rand.NewPCG(seed, 0x0ff11e))
	w := newE2EWorld(t, landOpts{})
	r := w.newRun(func(*offBox) bool { return rng.Float64() < simMissWake })
	r.doors.lose = func(string) bool {
		// The first stage's lost reply ends the run at once (exit 4, it
		// never adopts the move it then reads), so it is kept rarer than
		// the rest, which the run rides out.
		if len(r.doors.runVerbs()) == 0 {
			return rng.Float64() < simLoseFirstStage
		}
		return rng.Float64() < simLoseReply
	}
	hands := []string{offlinerun.VerbStage, offlinerun.VerbStart, offlinerun.VerbSeal, offlinerun.VerbFlip,
		offlinerun.VerbOpen, offlinerun.VerbFinish, offlinerun.VerbAbort}
	// A hand between the run's status read and its POST, on the read's
	// view: the case finding 1 of the branch review found the simulation
	// never reached.
	r.doors.beforeRunPost = func(string) {
		switch x := rng.Float64(); {
		case len(r.doors.runVerbs()) == 0 && x < simHandStagesFirst:
			// Someone stages between the run's first read and its stage.
			r.doors.post(true, offlinerun.VerbStage, "")
		case x < simHandBeforePost:
			r.doors.post(true, hands[rng.IntN(len(hands))], "")
		}
	}
	r.between = func() {
		switch x := rng.Float64(); {
		case x < simTakeOver:
			// A second operator takes the host over: aborts the move,
			// finishes it once the boxes have reverted, and stages a move
			// of their own, all before the run's next read.
			for _, verb := range []string{offlinerun.VerbAbort, offlinerun.VerbFinish, offlinerun.VerbStage} {
				r.doors.post(true, verb, "")
				r.boxes.settle()
			}
		case x < simTakeOver+simHandDoor:
			r.doors.post(true, hands[rng.IntN(len(hands))], "")
		}
	}
	// Ctrl-C at random points, on half the seeds (the other half keep the
	// run's own endings common): while a status read is on the wire, while
	// the run writes a view or an action's line (before the gate's last
	// check), inside a POST already dispatched, and between ticks.
	pressing := rng.IntN(2) == 0
	pressed := 0
	press := func() {
		if pressing && rng.Float64() < simPress {
			pressed++
			r.ints.Add()
		}
	}
	r.ints = offlinerun.NewInterrupts()
	r.doors.ints = r.ints
	watch := &e2ePressWatch{press: press, doors: r.doors}
	r.watch = watch
	r.doors.onStatus = press
	// As the rate limit answers a POST: the case round 3 found, where a
	// door that sent the POST again by itself would send it past a Ctrl-C.
	// It is pressed more often here than elsewhere, the point being rare.
	r.doors.onLimit = func() {
		if pressing && rng.Float64() < 20*simPress {
			pressed++
			r.ints.Add()
		}
	}
	hand := r.between
	r.between = func() {
		hand()
		press()
	}
	handBefore := r.doors.beforeRunPost
	r.doors.beforeRunPost = func(verb string) {
		handBefore(verb)
		press()
	}
	// Half the seeds run on budgets short enough for the run's own aborts
	// (a step or the time offline over its limit) to land at random points.
	if rng.IntN(2) == 0 {
		d := func() time.Duration { return time.Duration(10+rng.IntN(110)) * time.Second }
		r.policy.Stop, r.policy.Seal, r.policy.Landing, r.policy.OpenCheck = d(), d(), d(), d()
		r.policy.Offline = d() + d()
	}
	// The wire's own faults, through the production doors and classifier.
	// The rate limit answers a POST before any door. A status read fails
	// in a way that may pass. A Ctrl-C that ends a read may still lose the
	// race with its answer. And on a third of the seeds one status read is
	// answered in a way that will not pass: the run must end at that read
	// (goneAt is the read, goneSent the requests the run had made by then).
	r.doors.limit = func(string) bool { return rng.Float64() < simLimitPost }
	r.doors.deliver = func() bool { return rng.IntN(2) == 0 }
	notAView := []byte(`{"state":"offline-landed","id":"mv-not-a-view","next":123}`)
	passes := []offlinerun.Exchange{{}, {Status: http.StatusBadGateway}, {Status: http.StatusServiceUnavailable, Body: []byte(`{"error":"x"}`)},
		{Status: http.StatusTooManyRequests}, {Status: http.StatusOK, Cut: true}}
	gone := []offlinerun.Exchange{{Status: http.StatusUnauthorized}, {Status: http.StatusUnauthorized, Cut: true}, {Status: http.StatusForbidden},
		{Status: http.StatusNotFound}, {Status: http.StatusFound}, {Status: http.StatusMovedPermanently}, {Status: http.StatusNoContent},
		{Status: http.StatusOK, Body: []byte("<html>")}, {Status: http.StatusOK, Body: notAView}}
	goes := rng.IntN(3) == 0
	goneAt, goneSent, statusFaults := 0, 0, 0
	r.doors.statusFault = func() (offlinerun.Exchange, bool) {
		if goneAt != 0 {
			return gone[0], true // asked again after the end: the check below fails on it
		}
		switch x := rng.Float64(); {
		case goes && (x < simStatusGone || (r.doors.reads == 1 && x < 0.25)):
			goneAt, goneSent = r.doors.reads, r.doors.sent
			return gone[rng.IntN(len(gone))], true
		case x < simStatusGone+simStatusPasses:
			statusFaults++
			return passes[rng.IntN(len(passes))], true
		}
		return offlinerun.Exchange{}, false
	}
	r.boxes.stop = w.simStops(seed)
	done := r.run(3000)

	r.boxes.stop = nil // the agents still up stay up
	tally := stopsTally(w.stops)
	tally.missed, tally.ticks = r.boxes.missed, r.ticks
	tally.pressed = pressed
	for _, k := range watch.kinds {
		tally.taken++
		switch k {
		case offlinerun.InterruptAbort:
			tally.pressAbort++
		case offlinerun.InterruptAfterOpen, offlinerun.InterruptOpenUncertain:
			tally.pressOpen++
		default:
			tally.pressStop++
		}
	}
	tally.unread = watch.unread
	var trail []string
	for _, p := range r.doors.posts {
		if p.limited {
			tally.limited++
		}
		who := "run"
		if p.hand {
			who = "hand"
			tally.handPosts++
			if p.before.raw != p.after.raw {
				tally.handWrites++
			}
		}
		if p.lost {
			tally.lost++
		}
		if p.verb == "nudge" && !p.hand {
			tally.nudges++
		}
		trail = append(trail, fmt.Sprintf("%s %s %s %d %s->%s", who, p.verb, p.id, p.code, p.before, p.after))
	}
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("seed %d: %s\nended %+v after %d ticks\n%s", seed, fmt.Sprintf(format, args...), done, r.ticks, strings.Join(trail, "\n"))
	}

	// Invariant C: an abort was promised only on the run's own move's
	// view, in a state abort applies to.
	if len(watch.bad) > 0 {
		fail("%s", strings.Join(watch.bad, "; "))
	}
	// Invariant B: a status read that won't pass ended the run at that
	// read: the loop's error before any view (nothing was sent at all),
	// exit 1 after one, and no request of any kind after it. One that may
	// pass never ends a run.
	if goneAt != 0 {
		if r.doors.sent != goneSent {
			fail("the run made %d requests after status read %d was refused for good", r.doors.sent-goneSent, goneAt)
		}
		tally.gone++
		switch {
		case errors.Is(r.err, offlinerun.ErrStatusRefused):
			tally.goneFirst++
			if len(r.doors.posts) != 0 {
				fail("the first status reads never answered, yet POSTs were made")
			}
		case r.err != nil || done != (offlinerun.Done{Exit: offlinerun.ExitError, Reason: offlinerun.ReasonStatusRefused}):
			fail("status read %d was refused for good; the run ended %+v, err %v", goneAt, done, r.err)
		}
		t.Logf("seed %d: status read %d refused for good; err %v, %+v; run %s", seed, goneAt, r.err, done, strings.Join(r.doors.runVerbs(), ","))
		return tally
	}
	if r.err != nil || done.Exit == offlinerun.ExitError {
		fail("the run ended %+v, err %v, with no status read refused for good (%d failed in ways that pass)", done, r.err, statusFaults)
	}

	// The run's own move: its first POST is the create-only stage. When
	// it created a move, that is the run's; when it was refused (someone
	// staged between the run's read and its POST) it wrote nothing, and
	// the run posts nothing after it.
	var mine string
	first := -1
	opened := map[string]bool{}
	written := map[string]bool{}
	for i, p := range r.doors.posts {
		switch {
		case p.hand:
		case p.limited:
			// The rate limit answered: no door was reached, nothing was
			// written, and the gate's checks below still hold for it.
			if p.before.raw != p.after.raw {
				fail("a POST the rate limit answered wrote the record")
			}
		case first < 0:
			first = i
			if p.verb != offlinerun.VerbStage || p.id != "" {
				fail("the run's first POST is %s %q on %s", p.verb, p.id, p.before)
			}
			if p.code == http.StatusAccepted {
				if p.before.state != "none" || p.after.id == "" {
					fail("the run's create-only stage was accepted on %s, leaving %s", p.before, p.after)
				}
				mine = p.after.id
			} else if p.before.raw != p.after.raw {
				fail("the run's refused stage (%d) wrote the record: %s -> %s", p.code, p.before, p.after)
			}
		case mine == "":
			fail("the run posted %s %q after a stage that made no move of its own", p.verb, p.id)
		case p.id != mine:
			fail("the run posted %s naming %q; its move is %s", p.verb, p.id, mine)
		}
		// The dispatch gate (Astra round 2, R2-1/R2-2): nothing leaves
		// while a Ctrl-C is pending, and after a pre-open one no forward
		// POST leaves at all.
		if !p.hand && p.pending {
			fail("the run dispatched %s with a Ctrl-C pending", p.verb)
		}
		// One thing a read: every POST was decided by the loop from a
		// status read made since the last one. A door that sent a POST
		// again by itself (after a 429, say) fails here.
		if !p.hand && p.stale {
			fail("the run posted %s with no status read since its last POST", p.verb)
		}
		if !p.hand && p.afterAbort {
			switch p.verb {
			case offlinerun.VerbStage, offlinerun.VerbStart, offlinerun.VerbSeal, offlinerun.VerbFlip, offlinerun.VerbOpen:
				fail("the run posted %s after a Ctrl-C before open", p.verb)
			}
		}
		if !p.hand && p.verb == offlinerun.VerbAbort {
			tally.runAborts++
			if opened[p.before.id] || p.before.opened {
				fail("the run posted abort on %s, which was open", p.before)
			}
		}
		if p.before.raw != p.after.raw {
			if p.verb == "nudge" {
				fail("a nudge wrote the record: %s -> %s", p.before, p.after)
			}
			// One writer per step: a transition is written once. A
			// restage (staging to staging) is the one repeatable write.
			if step := p.before.String() + "->" + p.after.String(); p.before.state != p.after.state || p.before.id != p.after.id {
				if written[step] {
					fail("%s was written twice", step)
				}
				written[step] = true
			}
		}
		for _, s := range []e2eRecSnap{p.before, p.after} {
			if s.opened || s.state == provision.OfflineOpen || s.state == provision.OfflineFinishing {
				opened[s.id] = true
			}
		}
	}

	end := w.snap()
	// A run that took a Ctrl-C ends aborted, or stopped (exit 4); done
	// only when every Ctrl-C it took came after open; exit 5 only when its
	// first stage was refused and nothing of its own exists.
	if len(watch.kinds) > 0 {
		afterOpenOnly := true
		for _, k := range watch.kinds {
			if k != offlinerun.InterruptAfterOpen {
				afterOpenOnly = false
			}
		}
		switch done.Exit {
		case offlinerun.ExitAborted, offlinerun.ExitStopped:
		case offlinerun.ExitDone:
			if !afterOpenOnly {
				fail("done after Ctrl-Cs %v", watch.kinds)
			}
		case offlinerun.ExitRefused:
			if mine != "" {
				fail("exit 5 after Ctrl-Cs %v with a move of its own", watch.kinds)
			}
		default:
			fail("exit %d after Ctrl-Cs %v", done.Exit, watch.kinds)
		}
		// The first pre-open Ctrl-C on a bound move is followed through:
		// once it was taken, the run ends aborted unless a second Ctrl-C,
		// an open or another operator ended it otherwise.
		if watch.kinds[0] == offlinerun.InterruptAbort && len(watch.kinds) == 1 && done.Exit == offlinerun.ExitStopped &&
			done.Reason != offlinerun.ReasonOtherMove && done.Reason != offlinerun.ReasonProbeFailed && done.Reason != offlinerun.ReasonMoveGone &&
			done.Reason != offlinerun.ReasonUnexpectedState {
			fail("the run took a Ctrl-C before open and stopped (%s) instead of following the abort", done.Reason)
		}
	}
	switch done.Exit {
	case offlinerun.ExitDone:
		tally.done++
		if done.Reason != offlinerun.ReasonDone || end.state != "none" || end.last == nil || end.last.ID != mine || end.last.Outcome != "done" {
			fail("exit 0 (%s) with the record %s, last %+v", done.Reason, end, end.last)
		}
		r.boxes.settle()
		if rt := w.uk.row(offHost); rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
			fail("done, but uk-box's row is %+v", rt)
		}
		w.requireEnded(mine, true)
	case offlinerun.ExitAborted:
		tally.aborted++
		if done.Reason != offlinerun.ReasonAborted || end.state != "none" || end.last == nil || end.last.ID != mine || end.last.Outcome != "aborted" {
			fail("exit 3 (%s) with the record %s, last %+v", done.Reason, end, end.last)
		}
		if opened[mine] {
			fail("aborted after open")
		}
		// The edges loop's pass on the release the revert made.
		r.boxes.settle()
		w.publish(w.ie)
		if rt := w.ie.row(offHost); rt == nil || rt.HoldOp != "" || !w.ie.lists(offHost) {
			fail("aborted, but ie-box's row is %+v (listed %v)", rt, w.ie.lists(offHost))
		}
		w.requireEnded(mine, false)
	case offlinerun.ExitRefused:
		tally.refused++
		if runs := r.doors.runVerbs(); len(runs) != 1 || mine != "" {
			fail("exit 5 after the run posted %v (its move %q)", runs, mine)
		}
	case offlinerun.ExitStopped:
		tally.stopped++
		runs := len(r.doors.runVerbs())
		switch {
		case done.Reason == offlinerun.ReasonOtherMove && end.id != "" && end.id != mine:
		case done.Reason == offlinerun.ReasonProbeFailed && end.id == mine && end.state == provision.OfflineOpen:
		// The first stage's reply was lost: the run stopped without
		// adopting the move it then read, and sent nothing more.
		case done.Reason == offlinerun.ReasonStageUncertain && runs == 1 && end.id != "":
		case done.Reason == offlinerun.ReasonStageNotWritten && runs == 1 && mine == "":
		// Stopped by Ctrl-C: before anything was sent, or a second one,
		// one after open, or one after an open with no answer.
		case done.Reason == offlinerun.ReasonNothingSent && runs == 0:
		case done.Reason == offlinerun.ReasonStoppedWatching && len(watch.kinds) > 0:
		default:
			fail("exit 4 (%s) with the record %s", done.Reason, end)
		}
	default:
		fail("exit %d", done.Exit)
	}
	t.Logf("seed %d: exit %d %s in %d ticks; run %s", seed, done.Exit, done.Reason, r.ticks, strings.Join(r.doors.runVerbs(), ","))
	return tally
}
