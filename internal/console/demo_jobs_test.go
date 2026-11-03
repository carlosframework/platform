package console

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func demoJobServer(t *testing.T) (*Server, *demoCountingStore) {
	t.Helper()
	s := demoTestServer(t)
	_, s.cfg.Key, _ = ed25519.GenerateKey(rand.Reader)
	s.cfg.ReleasePub = s.cfg.Key.Public().(ed25519.PublicKey)
	store := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = store
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "demo", Label: "box", TokenHash: hashToken("worker-token"), Status: "active"}); err != nil {
		t.Fatal(err)
	}
	s.demoJobs.peers = map[string]*demoPeer{"box": {name: "demo/box", token: "worker-token", ready: demobuild.WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: hex.EncodeToString(make([]byte, 32)), Slots: 1}, wake: make(chan struct{}, 1), seen: time.Now()}}
	return s, store
}

type demoCountingStore struct {
	release.Store
	gets, puts, polls, lists atomic.Int32
	fail                     atomic.Bool
	failKey                  string
}

func (s *demoCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets.Add(1)
	return s.Store.Get(ctx, key)
}
func (s *demoCountingStore) Put(ctx context.Context, key string, b []byte, tag string) (string, error) {
	s.puts.Add(1)
	if s.fail.Load() || key == s.failKey {
		return "", errors.New("injected write failure")
	}
	return s.Store.Put(ctx, key, b, tag)
}
func demoJobSource() demobuild.Source {
	b := []byte("validated test source")
	hash := sha256.Sum256(b)
	return demobuild.Source{Archive: b, SHA256: hex.EncodeToString(hash[:])}
}
func reserveDemoJob(t *testing.T, s *Server) (DemoRow, demobuild.Job) {
	t.Helper()
	in := demoTestAdmission(t, s.cfg.Demo)
	src := demoJobSource()
	in.job = func(ctx context.Context, tx *sql.Tx, d DemoRow, life AppLife) error {
		_, err := s.insertDemoJob(ctx, tx, d, life, src)
		return err
	}
	d, err := s.store.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.enqueueDemo(t.Context(), d, src)
	if err != nil {
		t.Fatal(err)
	}
	return d, j
}
func TestDemoJobAttemptFencing(t *testing.T) {
	s, _ := demoJobServer(t)
	d, j := reserveDemoJob(t, s)
	for _, p := range [][2]string{{"other", "box"}, {"demo", "other"}} {
		if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt, p[0], p[1]); err == nil {
			t.Fatal("wrong identity picked")
		}
	}
	if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt+1, j.Fleet, j.Box); err == nil {
		t.Fatal("stale attempt picked")
	}
	var runs atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt, j.Fleet, j.Box); err == nil {
				runs.Add(1)
			}
		}()
	}
	wg.Wait()
	if runs.Load() != 1 {
		t.Fatalf("duplicatePickupRuns=%d", runs.Load())
	}
	got, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	binary := []byte("output")
	sum := sha256.Sum256(binary)
	result := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySHA256: hex.EncodeToString(sum[:]), BinarySize: int64(len(binary))}
	if err := s.storeDemoResult(t.Context(), got.Job, result, binary); err != nil {
		t.Fatal(err)
	}
	if err := s.storeDemoResult(t.Context(), got.Job, result, binary); err != nil {
		t.Fatalf("matching duplicate: %v", err)
	}
	result.BinarySize++
	if err := s.storeDemoResult(t.Context(), got.Job, result, binary); err == nil {
		t.Fatal("changed duplicate accepted")
	}
	var n int
	s.store.db.QueryRow(`SELECT count(*) FROM demo_jobs WHERE state='ready'`).Scan(&n)
	if n != 1 {
		t.Fatalf("durable results=%d", n)
	}
	s2, _ := demoJobServer(t)
	d2, j2 := reserveDemoJob(t, s2)
	s2.store.db.Exec(`UPDATE apps SET expires_at=0 WHERE app=?`, d2.App)
	if _, err := s2.pickupDemo(t.Context(), j2.ID, j2.Attempt, j2.Fleet, j2.Box); err == nil {
		t.Fatal("expired demo picked")
	}
	s.store.db.Exec(`UPDATE demo_apps SET generation=generation+1 WHERE demo_id=?`, d.ID)
	if err := s.storeDemoResult(t.Context(), got.Job, result, binary); err == nil {
		t.Fatal("stale generation result")
	}
}
func TestDemoJobsUseChangeIndex(t *testing.T) {
	s, store := demoJobServer(t)
	d, j := reserveDemoJob(t, s)
	before := store.gets.Load()
	for range 5 {
		if err := s.DispatchDemoChanges(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
	}
	if store.gets.Load() != before {
		t.Fatal("unchangedTicksExtraStoreRequests != 0")
	}
	scope := "apps/" + d.AccountSqid + "/" + d.App
	if err := s.DispatchDemoChanges(t.Context(), []string{scope, scope}); err != nil {
		t.Fatal(err)
	}
	if n := store.gets.Load() - before; n > 1 {
		t.Fatalf("changedAppJobReads=%d", n)
	}
	select {
	case <-s.demoJobs.peers[j.Box].wake:
	default:
		t.Fatal("appWithoutRouteJobDiscovered=false")
	}
	for _, key := range []string{"source.tar.gz", "output"} {
		if _, ok := release.ChangeScope(scope + "/demo-build-data/" + j.ID + "/" + key); ok {
			t.Fatal("data write bumps scope")
		}
	}
	if _, ok := release.ChangeScope(scope + "/demo-build/current.json"); !ok {
		t.Fatal("job did not bump scope")
	}

	ds := store.Store.(*release.DirStore)
	ds.EnableChangeIndex()
	_, etag, err := ds.Get(t.Context(), scope+"/demo-build/current.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ds.Put(t.Context(), scope+"/demo-build/current.json", []byte("job"), etag); err != nil {
		t.Fatal(err)
	}
	beforeIndex, _, err := release.ReadChangeIndex(t.Context(), ds)
	if err != nil {
		t.Fatal(err)
	}
	dataJobID, err := demobuild.NewJobID()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"source.tar.gz", "output"} {
		if _, err := ds.Put(t.Context(), scope+"/demo-build-data/"+dataJobID+"/"+key, []byte("bytes"), ""); err != nil {
			t.Fatal(err)
		}
	}
	afterIndex, _, err := release.ReadChangeIndex(t.Context(), ds)
	if err != nil || beforeIndex.Entries[scope] != afterIndex.Entries[scope] {
		t.Fatal("source/output writes bumped actual index")
	}
}
func TestDemoJobCrashRecovery(t *testing.T) {
	s, store := demoJobServer(t)
	in := demoTestAdmission(t, s.cfg.Demo)
	src := demoJobSource()
	in.job = func(ctx context.Context, tx *sql.Tx, d DemoRow, life AppLife) error {
		_, err := s.insertDemoJob(ctx, tx, d, life, src)
		return err
	}
	d, err := s.store.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	store.fail.Store(true)
	j, err := s.enqueueDemo(t.Context(), d, src)
	if err != nil {
		t.Fatalf("accepted durable admission lost on outbox failure: %v", err)
	}
	before, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	store.fail.Store(false)
	s = reopenDemoJobs(t, s)
	if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	wire, _, err := store.Store.Get(t.Context(), demoJobKey(j))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wire, before.Wire) {
		t.Fatal("outbox did not replay identical signed job")
	}
	if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt, j.Fleet, j.Box); err != nil {
		t.Fatal(err)
	}
	s = reopenDemoJobs(t, s)
	if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	after, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || after.State != "failed" {
		t.Fatalf("restart: %+v %v", after, err)
	}
	if err := s.storeDemoResult(t.Context(), after.Job, demobuild.Result{}, nil); err == nil {
		t.Fatal("lateResultAfterFailure accepted")
	}
}
func TestDemoJobAdmissionRollback(t *testing.T) {
	s, _ := demoJobServer(t)
	in := demoTestAdmission(t, s.cfg.Demo)
	in.job = func(context.Context, *sql.Tx, DemoRow, AppLife) error { return ErrDemoBusy }
	if _, err := s.store.ReserveDemo(t.Context(), in); !errors.Is(err, ErrDemoBusy) {
		t.Fatal(err)
	}
	var n int
	s.store.db.QueryRow(`SELECT count(*) FROM apps WHERE demo_id!=''`).Scan(&n)
	if n != 0 {
		t.Fatal("admission without desired job committed")
	}
}

func demoHTTPSource(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"go.mod", "go.sum", "main.go"} {
		raw, err := os.ReadFile("../demobuild/testdata/starter/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(raw)), Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestDemoJobAdmissionWiring(t *testing.T) {
	s, _ := demoJobServer(t)
	source := demoHTTPSource(t)
	publish := func(token string) *demoRecorder {
		r := httptest.NewRequest("POST", "/api/demo/apps", bytes.NewReader(source))
		r.RemoteAddr = "192.0.2.1:1"
		r.Header.Set("Content-Type", "application/gzip")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := newDemoRecorder()
		s.mux.ServeHTTP(w, r)
		return w
	}
	w := publish("")
	if w.Code != 202 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var response struct {
		JobID, ClaimToken, ClaimURL string
		ClaimAvailable              bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.ClaimToken == "" || response.ClaimAvailable || response.ClaimURL != s.cfg.Origin+"/demo/claim#"+response.ClaimToken {
		t.Fatal("create credential response")
	}
	d, err := s.store.LookupDemoToken(t.Context(), response.ClaimToken)
	if err != nil {
		t.Fatal(err)
	}
	life, _ := s.store.AppLife(d.AccountID, d.App)
	j, err := s.readDemoJob(t.Context(), response.JobID)
	if err != nil || j.Job.Generation != 1 || d.ActiveJobID != response.JobID {
		t.Fatalf("create job: %+v %v", j, err)
	}
	if bytes.Contains(j.Wire, []byte(response.ClaimToken)) {
		t.Fatal("wire leaked claim token")
	}
	if w := publish(response.ClaimToken); w.Code != 409 {
		t.Fatalf("busy update=%d", w.Code)
	}
	status := httptest.NewRequest("GET", "/api/demo/jobs/"+response.JobID, nil)
	status.RemoteAddr = "192.0.2.1:1"
	sw := newDemoRecorder()
	s.mux.ServeHTTP(sw, status)
	if sw.Code != 200 || !strings.Contains(sw.Body.String(), `"status":"building"`) || strings.Contains(sw.Body.String(), response.ClaimToken) {
		t.Fatalf("status: %d %s", sw.Code, sw.Body.String())
	}
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET deadline=0 WHERE id=?`, response.JobID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileDemoJobs(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	w = publish(response.ClaimToken)
	if w.Code != 202 || strings.Contains(w.Body.String(), "claimToken") {
		t.Fatalf("update: %d %s", w.Code, w.Body.String())
	}
	next, err := s.store.LookupDemoToken(t.Context(), response.ClaimToken)
	if err != nil || next.Generation != 2 || next.ActiveJobID == d.ActiveJobID || next.AssignedBox != d.AssignedBox {
		t.Fatalf("generation: %+v %v", next, err)
	}
	after, _ := s.store.AppLife(d.AccountID, d.App)
	if *life != *after {
		t.Fatal("update changed lifetime or expiry")
	}

	nextJob, err := s.readDemoJob(t.Context(), next.ActiveJobID)
	if err != nil {
		t.Fatal(err)
	}
	wire, _, err := s.cfg.Releases.Get(t.Context(), demoJobKey(nextJob.Job))
	if err != nil {
		t.Fatal(err)
	}
	delivered, err := demobuild.VerifyJob(s.cfg.ReleasePub, wire, time.Now())
	if err != nil || delivered.ID != next.ActiveJobID {
		t.Fatalf("update outbox did not replace current job: %+v %v", delivered, err)
	}
}
func TestDemoJobBoxDoors(t *testing.T) {
	s, _ := demoJobServer(t)
	_, j := reserveDemoJob(t, s)
	request := func(path, token, name, ct string, body []byte) *demoRecorder {
		r := httptest.NewRequest("POST", path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Carlos-Tunnel-Name", name)
		r.Header.Set("Content-Type", ct)
		w := newDemoRecorder()
		s.mux.ServeHTTP(w, r)
		return w
	}
	pickup := "/api/box/demo-builds/" + j.ID + "/pickup"
	for _, name := range []string{"other/box", "demo/other"} {
		if w := request(pickup, "worker-token", name, "application/json", []byte(`{"attempt":1}`)); w.Code != 404 {
			t.Fatal("wrong box door accepted")
		}
	}
	if w := request(pickup, "bad", "demo/box", "application/json", []byte(`{"attempt":1}`)); w.Code != 404 {
		t.Fatal("wrong credential accepted")
	}
	if w := request(pickup, "worker-token", "demo/box", "application/json", []byte(`{"attempt":1,"Attempt":1}`)); w.Code != 404 {
		t.Fatal("ambiguous pickup accepted")
	}
	w := request(pickup, "worker-token", "demo/box", "application/json", []byte(`{"attempt":1}`))
	if w.Code != 200 {
		t.Fatalf("pickup=%d", w.Code)
	}
	picked, err := demobuild.VerifyJob(s.cfg.ReleasePub, w.Body.Bytes(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(picked.Deadline) < 179*time.Second {
		t.Fatal("build window not assigned on pickup")
	}
	output := []byte("output")
	hash := sha256.Sum256(output)
	result := demobuild.Result{JobID: j.ID, Attempt: 1, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySHA256: hex.EncodeToString(hash[:]), BinarySize: int64(len(output))}
	raw, _ := json.Marshal(result)
	form := func(meta []byte, extra bool) ([]byte, string) {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		p, _ := mw.CreateFormField("metadata")
		p.Write(meta)
		p, _ = mw.CreateFormFile("binary", "ignored")
		p.Write(output)
		if extra {
			p, _ = mw.CreateFormField("extra")
			p.Write([]byte("x"))
		}
		mw.Close()
		return b.Bytes(), mw.FormDataContentType()
	}
	for _, meta := range [][]byte{bytes.Replace(raw, []byte(`"job_id"`), []byte(`"binary_path":"/etc/passwd","job_id"`), 1), []byte(`{"job_id":"bad"}`)} {
		b, ct := form(meta, false)
		if w := request("/api/box/demo-builds/"+j.ID+"/result", "worker-token", "demo/box", ct, b); w.Code != 404 {
			t.Fatal("bad result metadata accepted")
		}
	}
	b, ct := form(raw, true)
	if w := request("/api/box/demo-builds/"+j.ID+"/result", "worker-token", "demo/box", ct, b); w.Code != 404 {
		t.Fatal("extra multipart accepted")
	}
	b, ct = form(raw, false)
	for range 2 {
		if w := request("/api/box/demo-builds/"+j.ID+"/result", "worker-token", "demo/box", ct, b); w.Code != 204 {
			t.Fatalf("result=%d %s", w.Code, w.Body.String())
		}
	}
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.SetFleetBoxStatus("demo", "box", "detached"); err != nil {
		t.Fatal(err)
	}
	if w := request("/api/box/demo-builds/"+j.ID+"/result", "worker-token", "demo/box", ct, b); w.Code != 404 {
		t.Fatal("revoked result accepted")
	}
	s.revalidateDemoPeers()
	if len(s.demoJobs.peers) != 0 {
		t.Fatal("revoked stream retained")
	}
}

func TestDemoJobQueueAndDeadlines(t *testing.T) {
	s, _ := demoJobServer(t)
	s.cfg.Demo.MaxLive = 40
	for range demobuild.QueueLimit {
		reserveDemoJob(t, s)
	}
	in := demoTestAdmission(t, s.cfg.Demo)
	in.job = func(ctx context.Context, tx *sql.Tx, d DemoRow, l AppLife) error {
		_, err := s.insertDemoJob(ctx, tx, d, l, demoJobSource())
		return err
	}
	if _, err := s.store.ReserveDemo(t.Context(), in); !errors.Is(err, errDemoQueueFull) {
		t.Fatalf("global queue: %v", err)
	}
	var n int
	s.store.db.QueryRow(`SELECT count(*) FROM demo_apps`).Scan(&n)
	if n != demobuild.QueueLimit {
		t.Fatal("queue refusal reserved name")
	}
	s.store.db.Exec(`UPDATE demo_jobs SET deadline=0`)
	if err := s.ReconcileDemoJobs(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	s.store.db.QueryRow(`SELECT count(*) FROM demo_jobs WHERE state='queued'`).Scan(&n)
	if n != 0 {
		t.Fatal("expired queue silently extended")
	}
	s.store.db.QueryRow(`SELECT count(*) FROM demo_apps WHERE active_job_id!=''`).Scan(&n)
	if n != 0 {
		t.Fatal("expired slots retained")
	}
}

func TestDemoJobsObserveExistingWatch(t *testing.T) {
	s, store := demoJobServer(t)
	d, _ := reserveDemoJob(t, s)
	scope := "apps/" + d.AccountSqid + "/" + d.App
	raw, _ := json.Marshal(release.ChangeIndex{Schema: 1, Entries: map[string]uint64{scope: 1}})
	if _, err := store.Store.Put(t.Context(), release.ChangeIndexKey, raw, ""); err != nil {
		t.Fatal(err)
	}
	watch := release.NewChangeWatch(store)
	if _, err := watch.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := store.gets.Load()
	if err := s.ObserveDemoJobs(t.Context(), watch); err != nil {
		t.Fatal(err)
	}
	if store.gets.Load()-before != 1 {
		t.Fatal("changed app not read exactly once")
	}
	before = store.requests()
	for range 8 {
		if err := s.ObserveDemoJobs(t.Context(), watch); err != nil {
			t.Fatal(err)
		}
		if err := s.ReconcileDemoJobs(t.Context(), false); err != nil {
			t.Fatal(err)
		}
	}
	if store.requests() != before {
		t.Fatal("unchanged tick issued an extra store request")
	}
}
func (s *demoCountingStore) GetIfChanged(ctx context.Context, key, tag string) ([]byte, string, bool, error) {
	s.polls.Add(1)
	return s.Store.(release.ConditionalGetter).GetIfChanged(ctx, key, tag)
}

func TestDemoJobStreamReplayAndRevocation(t *testing.T) {
	s, _ := demoJobServer(t)
	_, j := reserveDemoJob(t, s)
	ready := s.demoJobs.peers["box"].ready
	server := httptest.NewServer(s.mux)
	defer server.Close()
	connect := func() *websocket.Conn {
		h := http.Header{"Authorization": {"Bearer worker-token"}, "Carlos-Tunnel-Name": {"demo/box"}}
		wsURL, _ := interactive.WebSocketURL(server.URL + "/api/box/demo-builds")
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		ws, err := interactive.DialFrame(ctx, wsURL, server.URL, h, demobuild.MaxJobWire*2)
		if err != nil {
			t.Fatal(err)
		}
		if err = websocket.JSON.Send(ws, ready); err != nil {
			ws.Close()
			t.Fatal(err)
		}
		return ws
	}
	read := func(ws *websocket.Conn) []byte {
		ws.SetReadDeadline(time.Now().Add(2 * time.Second))
		for range 3 {
			var msg demobuild.StreamMessage
			if err := websocket.JSON.Receive(ws, &msg); err != nil {
				t.Fatal(err)
			}
			if len(msg.Job) > 0 {
				return msg.Job
			}
		}
		t.Fatal("no queued replay")
		return nil
	}
	first := connect()
	wire := read(first)
	first.Close()
	second := connect()
	defer second.Close()
	if got := read(second); !bytes.Equal(wire, got) {
		t.Fatal("reconnect changed job")
	}
	parsed, err := demobuild.VerifyJob(s.cfg.ReleasePub, wire, time.Now())
	if err != nil || parsed.ID != j.ID {
		t.Fatal("stream not bound to queued job")
	}
	s.NotifyDemoBox("box")
	second.SetReadDeadline(time.Now().Add(2 * time.Second))
	var msg demobuild.StreamMessage
	if err := websocket.JSON.Receive(second, &msg); err != nil || !msg.Reconcile {
		t.Fatalf("publication/retirement hint: %+v %v", msg, err)
	}
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.SetFleetBoxToken("demo", "box", hashToken("rotated")); err != nil {
		t.Fatal(err)
	}
	s.revalidateDemoPeers()
	second.SetReadDeadline(time.Now().Add(2 * time.Second))
	closed := false
	for range 3 {
		if err := websocket.JSON.Receive(second, &msg); err != nil {
			closed = true
			break
		}
	}
	if !closed {
		t.Fatal("revoked credential retained its stream")
	}
}

func TestDemoJobQueueFullUsesBuildRefusal(t *testing.T) {
	s, _ := demoJobServer(t)
	s.cfg.Demo.MaxLive = 40
	for range demobuild.QueueLimit {
		reserveDemoJob(t, s)
	}
	r := httptest.NewRequest("POST", "/api/demo/apps", bytes.NewReader(demoHTTPSource(t)))
	r.RemoteAddr = "192.0.2.1:1"
	r.Header.Set("Content-Type", "application/gzip")
	w := newDemoRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 503 || !strings.Contains(w.Body.String(), demoCopy["DEMO-BUILD"]) {
		t.Fatalf("queue full must be build unavailable: %d %s", w.Code, w.Body.String())
	}
}

func reopenDemoJobs(t *testing.T, s *Server) *Server {
	t.Helper()
	var seq int
	var name, path string
	if err := s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Server{cfg: s.cfg, store: st, demoJobs: demoJobHub{peers: s.demoJobs.peers}}
}
func TestDemoJobDurableResultSurvivesRestart(t *testing.T) {
	s, _ := demoJobServer(t)
	_, j := reserveDemoJob(t, s)
	if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt, j.Fleet, j.Box); err != nil {
		t.Fatal(err)
	}
	picked, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	output := []byte("output")
	sum := sha256.Sum256(output)
	result := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySHA256: hex.EncodeToString(sum[:]), BinarySize: int64(len(output))}
	if err := s.storeDemoResult(t.Context(), picked.Job, result, output); err != nil {
		t.Fatal(err)
	}
	s = reopenDemoJobs(t, s)
	if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "ready" {
		t.Fatalf("durable result lost: %+v %v", row, err)
	}
	var binary []byte
	if err := s.store.db.QueryRow(`SELECT binary FROM demo_jobs WHERE id=?`, j.ID).Scan(&binary); err != nil || !bytes.Equal(binary, output) {
		t.Fatal("output not durable")
	}
	if err := s.storeDemoResult(t.Context(), picked.Job, result, output); err != nil {
		t.Fatalf("matching result after restart: %v", err)
	}
}

func (s *demoCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.lists.Add(1)
	return s.Store.List(ctx, prefix)
}
func (s *demoCountingStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.lists.Add(1)
	return s.Store.ListDirs(ctx, prefix)
}
func (s *demoCountingStore) requests() int32 {
	return s.gets.Load() + s.puts.Load() + s.polls.Load() + s.lists.Load()
}

func TestDemoJobOutboxPartialReplay(t *testing.T) {
	s, store := demoJobServer(t)
	in := demoTestAdmission(t, s.cfg.Demo)
	src := demoJobSource()
	in.job = func(ctx context.Context, tx *sql.Tx, d DemoRow, life AppLife) error {
		_, err := s.insertDemoJob(ctx, tx, d, life, src)
		return err
	}
	d, err := s.store.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	store.failKey = "apps/" + d.AccountSqid + "/" + d.App + "/demo-build/current.json"
	j, err := s.enqueueDemo(t.Context(), d, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Store.Get(t.Context(), demoSourceKey(j)); err != nil {
		t.Fatal("source write did not precede failed job write")
	}
	store.failKey = ""
	if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
		t.Fatalf("partial outbox replay: %v", err)
	}
	wire, _, err := store.Store.Get(t.Context(), demoJobKey(j))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := demobuild.VerifyJob(s.cfg.ReleasePub, wire, time.Now())
	if err != nil || parsed.ID != j.ID {
		t.Fatal("partial replay changed job")
	}
}

func TestDemoJobPlacementCountsPendingAndPublished(t *testing.T) {
	s, _ := demoJobServer(t)
	_, first := reserveDemoJob(t, s)
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "demo", Label: "other", TokenHash: hashToken("other-token"), Status: "active"}); err != nil {
		t.Fatal(err)
	}
	s.demoJobs.peers["other"] = &demoPeer{name: "demo/other", token: "other-token", ready: s.demoJobs.peers["box"].ready, seen: time.Now(), wake: make(chan struct{}, 1)}
	d, second := reserveDemoJob(t, s)
	if first.Box != "box" || second.Box != "other" {
		t.Fatal("pending load not counted")
	}
	// Model Task 7's committed publication: one live instance on other, one
	// pending first build on box. Each contributes one unit of placement load.
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state='published' WHERE id=?`, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_apps SET active_job_id='' WHERE demo_id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	_, third := reserveDemoJob(t, s)
	if third.Box != "box" {
		t.Fatalf("pending reservation counted twice: box=%s", third.Box)
	}
	if _, err := reg.SetFleetBoxDraining("demo", "other", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	_, fourth := reserveDemoJob(t, s)
	if fourth.Box != "box" {
		t.Fatal("draining box received new work")
	}
}
