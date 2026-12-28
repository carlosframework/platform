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
	"fmt"
	"github.com/carlosframework/platform/internal/edge"
	"io"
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
	s.demoLeaseState = func(context.Context, string, string, string) (bool, string, time.Time, error) {
		return false, "", time.Time{}, nil
	}
	_, s.cfg.Key, _ = ed25519.GenerateKey(rand.Reader)
	s.cfg.ReleasePub = s.cfg.Key.Public().(ed25519.PublicKey)
	store := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = store
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	s.demoJobs.peers = map[string]*demoPeer{"box": {name: "demo/box", token: "worker-token", ready: demobuild.WorkerReady{ServingProbe: 1, Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: hex.EncodeToString(make([]byte, 32)), Slots: 1}, wake: make(chan struct{}, 1), seen: time.Now()}}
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
func demoJobSource(extra ...string) demobuild.Source {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("package main\nfunc main() {}\n" + strings.Join(extra, ""))
	_ = tw.WriteHeader(&tar.Header{Name: "main.go", Mode: 0600, Size: int64(len(body))})
	_, _ = tw.Write(body)
	_ = tw.Close()
	_ = gz.Close()
	b := buf.Bytes()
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
	// claimToken is the update bearer; claimUrl's fragment is a separate
	// claim code for the same demo.
	code, linked := strings.CutPrefix(response.ClaimURL, s.cfg.Origin+"/demo/claim#")
	if response.ClaimToken == "" || response.ClaimAvailable || !linked || code == "" || code == response.ClaimToken {
		t.Fatal("create credential response")
	}
	d, err := s.store.LookupDemoUpdate(t.Context(), response.ClaimToken)
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.store.LookupDemoClaim(t.Context(), code); err != nil || claimed.ID != d.ID {
		t.Fatalf("claim code does not resolve to the created demo: %v", err)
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
	if sw.Code != 200 || !strings.Contains(sw.Body.String(), `"state":"building"`) || strings.Contains(sw.Body.String(), response.ClaimToken) {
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
	next, err := s.store.LookupDemoUpdate(t.Context(), response.ClaimToken)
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
			if msg.Reconcile {
				t.Fatal("reconnect requested an unsolicited full pass")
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
	return &Server{cfg: s.cfg, store: st, demoJobs: demoJobHub{peers: s.demoJobs.peers}, hostLock: s.hostLock}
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
	var path string
	if err := s.store.db.QueryRow(`SELECT spool_path FROM demo_jobs WHERE id=?`, j.ID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if binary, err := os.ReadFile(path); err != nil || !bytes.Equal(binary, output) {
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

func TestDemoJobsIdleNoWrites(t *testing.T) {
	s, store := demoJobServer(t)
	changes := func() int64 {
		t.Helper()
		var n int64
		if err := s.store.db.QueryRow(`SELECT total_changes()`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before, requests := changes(), store.requests()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.RunDemoJobs(ctx, nil) }()
	defer func() { cancel(); <-done }()
	for range 5 {
		if err := s.ReconcileDemoJobs(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(2100 * time.Millisecond)
	if got := changes() - before; got != 0 {
		t.Errorf("idle database writes=%d", got)
	}
	if got := store.requests() - requests; got != 0 {
		t.Errorf("idle store requests=%d", got)
	}
}

func TestDemoBuildStreamExemptions(t *testing.T) {
	for _, path := range []string{"/api/box/demo-builds", "/api/box/demo-builds/job/pickup", "/api/box/demo-builds/job/result"} {
		want := path == "/api/box/demo-builds"
		if got := lifetimesExempt(path); got != want {
			t.Errorf("lifetimesExempt(%s)=%v", path, got)
		}
		if got := consolePerfSkip(httptest.NewRequest("GET", path, nil)); got != want {
			t.Errorf("consolePerfSkip(%s)=%v", path, got)
		}
	}
}

func TestDemoJobSpoolRecovery(t *testing.T) {
	for _, damage := range []string{"none", "missing", "corrupt", "published", "failed"} {
		t.Run(damage, func(t *testing.T) {
			s, _ := demoJobServer(t)
			_, j := reserveDemoJob(t, s)
			if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt, j.Fleet, j.Box); err != nil {
				t.Fatal(err)
			}
			row, err := s.readDemoJob(t.Context(), j.ID)
			if err != nil {
				t.Fatal(err)
			}
			output := []byte("bounded binary output")
			sum := sha256.Sum256(output)
			result := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySize: int64(len(output)), BinarySHA256: hex.EncodeToString(sum[:])}
			if err := s.storeDemoResult(t.Context(), row.Job, result, output); err != nil {
				t.Fatal(err)
			}
			var path, digest string
			var size int64
			if err := s.store.db.QueryRow(`SELECT spool_path,binary_sha256,binary_size FROM demo_jobs WHERE id=?`, j.ID).Scan(&path, &digest, &size); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, output) || digest != result.BinarySHA256 || size != result.BinarySize {
				t.Fatalf("spool mismatch: %q %v", data, err)
			}
			var blobs int
			if err := s.store.db.QueryRow(`SELECT count(*) FROM pragma_table_info('demo_jobs') WHERE name='binary'`).Scan(&blobs); err != nil || blobs != 0 {
				t.Fatalf("binary BLOB column retained: %d %v", blobs, err)
			}
			orphan := path + ".orphan"
			if err := os.WriteFile(orphan, output, 0600); err != nil {
				t.Fatal(err)
			}
			switch damage {
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := os.WriteFile(path, []byte("corrupt"), 0600); err != nil {
					t.Fatal(err)
				}
			case "published", "failed":
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state=? WHERE id=?`, damage, j.ID); err != nil {
					t.Fatal(err)
				}
			}
			s = reopenDemoJobs(t, s)
			if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
				t.Fatal(err)
			}
			got, err := s.readDemoJob(t.Context(), j.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := "ready"
			if damage == "published" {
				want = "published"
			} else if damage != "none" {
				want = "failed"
			}
			if got.State != want {
				t.Fatalf("state=%s want %s", got.State, want)
			}
			if _, err := os.Stat(orphan); !os.IsNotExist(err) {
				t.Fatalf("orphan retained: %v", err)
			}
			_, err = os.Stat(path)
			if damage == "none" && err != nil {
				t.Fatal(err)
			}
			if damage != "none" && !os.IsNotExist(err) {
				t.Fatalf("terminal spool retained: %v", err)
			}
		})
	}
}

// Test-only bridge for existing byte fixtures; production receives a spool.
func (s *Server) storeDemoResult(ctx context.Context, j demobuild.Job, result demobuild.Result, binary []byte) error {
	f, err := s.newDemoSpool()
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = f.Write(binary); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	result.BinaryPath = f.Name()
	return s.acceptDemoResult(ctx, j, result)
}

func TestDemoJobBoxRouting(t *testing.T) {
	s, _ := demoJobServer(t)
	_, j := reserveDemoJob(t, s)
	backend := httptest.NewServer(s.mux)
	defer backend.Close()
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{Host: "127.0.0.1", Kind: "service", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableTunnels(edge.NewTunnelHub("tunnel.example.com", nil))
	front := httptest.NewServer(e)
	defer front.Close()
	headers := http.Header{"Authorization": {"Bearer worker-token"}, "Carlos-Tunnel-Name": {"demo/box"}}
	for _, path := range []string{"/api/box/demo-builds", "/api/box/demo-builds/" + j.ID + "/pickup", "/api/box/demo-builds/" + j.ID + "/result"} {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", front.URL+path, nil)
		req.Host = "tunnel.example.com"
		req.Header = headers.Clone()
		res, err := front.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Fatalf("tunnel %s status=%d", path, res.StatusCode)
		}
	}
	wsURL, _ := interactive.WebSocketURL(front.URL + "/api/box/demo-builds")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws, err := interactive.DialFrame(ctx, wsURL, front.URL, headers, demobuild.MaxJobWire*2)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if err := websocket.JSON.Send(ws, s.demoJobs.peers["box"].ready); err != nil {
		t.Fatal(err)
	}
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	var msg demobuild.StreamMessage
	for len(msg.Job) == 0 {
		if err := websocket.JSON.Receive(ws, &msg); err != nil {
			t.Fatal(err)
		}
	}
	job, err := demobuild.VerifyJob(s.cfg.ReleasePub, msg.Job, time.Now())
	if err != nil || job.ID != j.ID {
		t.Fatalf("stream job=%+v %v", job, err)
	}
	post := func(path, ct string, body []byte, want int) []byte {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "POST", front.URL+path, bytes.NewReader(body))
		req.Header = headers.Clone()
		req.Header.Set("Content-Type", ct)
		res, err := front.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s status=%d error=%v body=%s", path, res.StatusCode, err, raw)
		}
		return raw
	}
	prefix := "/api/box/demo-builds/" + j.ID
	wire := post(prefix+"/pickup", "application/json", []byte(`{"attempt":1}`), 200)
	picked, err := demobuild.VerifyJob(s.cfg.ReleasePub, wire, time.Now())
	if err != nil || picked.ID != j.ID {
		t.Fatal("pickup grant", err)
	}
	output := []byte("output")
	sum := sha256.Sum256(output)
	result := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySHA256: hex.EncodeToString(sum[:]), BinarySize: int64(len(output))}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormField("metadata")
	if err := json.NewEncoder(part).Encode(result); err != nil {
		t.Fatal(err)
	}
	part, _ = mw.CreateFormFile("binary", "app")
	part.Write(output)
	mw.Close()
	post(prefix+"/result", mw.FormDataContentType(), body.Bytes(), 204)
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "ready" {
		t.Fatalf("routed result not ready: %+v %v", row, err)
	}
}

func TestDemoJobAnonymousAcquiresLeaseAfterFreshStart(t *testing.T) {
	s, _ := demoJobServer(t)
	lease := &fakePolicyLeaser{}
	s.cfg.Bucket = "deployment"
	s.cfg.PolicyLease = lease.leaser
	defer s.ReleasePolicyWriter(context.Background())
	if s.policyHeld() || lease.callCount() != 0 {
		t.Fatal("fresh console already acquired a policy lease")
	}
	r := httptest.NewRequest("POST", "/api/demo/apps", bytes.NewReader(demoHTTPSource(t)))
	r.RemoteAddr = "192.0.2.1:1"
	r.Header.Set("Content-Type", "application/gzip")
	out := newDemoRecorder()
	s.mux.ServeHTTP(out, r)
	if out.Code != http.StatusAccepted {
		t.Fatalf("fresh console create: status=%d body=%s", out.Code, out.Body.String())
	}
	if calls := lease.callCount(); calls != 1 || !s.policyHeld() {
		t.Fatalf("writer lease: acquisitions=%d held=%v", calls, s.policyHeld())
	}
	// The next create reuses the same holding.
	r = httptest.NewRequest("POST", "/api/demo/apps", bytes.NewReader(demoHTTPSource(t)))
	r.RemoteAddr = "192.0.2.2:1"
	r.Header.Set("Content-Type", "application/gzip")
	out = newDemoRecorder()
	s.mux.ServeHTTP(out, r)
	if out.Code != http.StatusAccepted || lease.callCount() != 1 {
		t.Fatalf("second create: status=%d acquisitions=%d body=%s", out.Code, lease.callCount(), out.Body.String())
	}
}

func TestDemoJobsDispatchSkipsUndeliverableScope(t *testing.T) {
	for _, missing := range []bool{false, true} {
		s, store := demoJobServer(t)
		d, j := reserveDemoJob(t, s)
		if missing {
			if err := store.Store.Delete(t.Context(), demoJobKey(j)); err != nil {
				t.Fatal(err)
			}
		} else {
			_, tag, err := store.Store.Get(t.Context(), demoJobKey(j))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Store.Put(t.Context(), demoJobKey(j), []byte("mismatch"), tag); err != nil {
				t.Fatal(err)
			}
		}
		scope := "apps/" + d.AccountSqid + "/" + d.App
		raw, _ := json.Marshal(release.ChangeIndex{Schema: 1, Entries: map[string]uint64{scope: 1}})
		if _, err := store.Store.Put(t.Context(), release.ChangeIndexKey, raw, ""); err != nil {
			t.Fatal(err)
		}
		watch := release.NewChangeWatch(store)
		if _, err := watch.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		before := store.requests()
		for range 3 {
			if err := s.ObserveDemoJobs(t.Context(), watch); err != nil {
				t.Fatal(err)
			}
		}
		if got := store.requests() - before; got != 1 {
			t.Fatalf("undeliverable scope reads=%d", got)
		}
	}
}

func TestDemoJobsEventDispatch(t *testing.T) {
	s, store := demoJobServer(t)
	peer := s.demoJobs.peers["box"]
	d, j := reserveDemoJob(t, s)
	select {
	case <-peer.wake:
	default:
		t.Fatal("outbox write did not wake stream")
	}
	watch := release.NewChangeWatch(store)
	if _, err := watch.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.RunDemoJobs(ctx, watch) }()
	defer func() { cancel(); <-done }()
	scope := "apps/" + d.AccountSqid + "/" + d.App
	raw, _ := json.Marshal(release.ChangeIndex{Schema: 1, Entries: map[string]uint64{scope: 1}})
	if _, err := store.Store.Put(t.Context(), release.ChangeIndexKey, raw, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-peer.wake:
	case <-time.After(time.Second):
		t.Fatal("existing watch movement did not dispatch promptly")
	}
	// Only pending work schedules a timer; expiration releases its active slot.
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET deadline=? WHERE id=?`, time.Now().Add(50*time.Millisecond).UnixNano(), j.ID); err != nil {
		t.Fatal(err)
	}
	s.signalDemoJobs()
	until := time.Now().Add(time.Second)
	for {
		row, err := s.readDemoJob(t.Context(), j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.State == "failed" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("pending deadline did not fail queued job")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDemoJobSpoolBoundsAndTerminalCleanup(t *testing.T) {
	s, _ := demoJobServer(t)
	_, j := reserveDemoJob(t, s)
	if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt, j.Fleet, j.Box); err != nil {
		t.Fatal(err)
	}
	picked, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.newDemoSpool()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Truncate(demobuild.BinaryMaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	result := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinaryPath: f.Name(), BinarySize: demobuild.BinaryMaxBytes + 1}
	if err := s.acceptDemoResult(t.Context(), picked.Job, result); err == nil {
		t.Fatal("oversize spool accepted")
	}
	output := []byte("output")
	sum := sha256.Sum256(output)
	result.BinarySize = int64(len(output))
	result.BinarySHA256 = hex.EncodeToString(sum[:])
	if err := s.storeDemoResult(t.Context(), picked.Job, result, output); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := s.store.db.QueryRow(`SELECT spool_path FROM demo_jobs WHERE id=?`, j.ID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state='published' WHERE id=?`, j.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileDemoJobs(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("published spool retained: %v", err)
	}
}

func TestDemoJobLegacyBlobRecovery(t *testing.T) {
	s, _ := demoJobServer(t)
	_, j := reserveDemoJob(t, s)
	// Reconstruct the pre-spool table shape in a disposable console DB.
	for _, stmt := range []string{
		`ALTER TABLE demo_jobs ADD COLUMN binary BLOB NOT NULL DEFAULT X''`,
		`ALTER TABLE demo_jobs DROP COLUMN spool_path`,
		`ALTER TABLE demo_jobs DROP COLUMN binary_sha256`,
		`ALTER TABLE demo_jobs DROP COLUMN binary_size`,
	} {
		if _, err := s.store.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state='ready',binary=? WHERE id=?`, []byte("legacy output"), j.ID); err != nil {
		t.Fatal(err)
	}
	s = reopenDemoJobs(t, s)
	if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "failed" {
		t.Fatalf("legacy ready row retained: %+v %v", row, err)
	}
	var n int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM pragma_table_info('demo_jobs') WHERE name='binary'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("legacy blob column=%d: %v", n, err)
	}
}

func TestDemoJobAnonymousLeaseRefusal(t *testing.T) {
	for _, kind := range []string{"unavailable", "no-worker", "invalid-source"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := demoJobServer(t)
			lease := &fakePolicyLeaser{err: errors.New("lease unavailable")}
			s.cfg.Bucket = "deployment"
			s.cfg.PolicyLease = lease.leaser
			defer s.ReleasePolicyWriter(context.Background())
			source := demoHTTPSource(t)
			wantCalls, wantStatus := 1, http.StatusServiceUnavailable
			switch kind {
			case "no-worker":
				s.demoJobs.peers = nil
				wantCalls = 0
			case "invalid-source":
				source = []byte("invalid gzip")
				wantCalls, wantStatus = 0, http.StatusBadRequest
			}
			r := httptest.NewRequest("POST", "/api/demo/apps", bytes.NewReader(source))
			r.RemoteAddr = "192.0.2.1:1"
			r.Header.Set("Content-Type", "application/gzip")
			out := newDemoRecorder()
			s.mux.ServeHTTP(out, r)
			if out.Code != wantStatus || lease.callCount() != wantCalls {
				t.Fatalf("status=%d acquisitions=%d, want %d/%d", out.Code, lease.callCount(), wantStatus, wantCalls)
			}
			var jobs, demos int
			if err := s.store.db.QueryRow(`SELECT (SELECT count(*) FROM demo_jobs), (SELECT count(*) FROM demo_apps)`).Scan(&jobs, &demos); err != nil || jobs != 0 || demos != 0 {
				t.Fatalf("refused admission reserved rows: jobs=%d demos=%d err=%v", jobs, demos, err)
			}
		})
	}
}

func TestDemoAnonymousWireContract(t *testing.T) {
	for _, client := range []string{"", "  harness/" + strings.Repeat("x", 120) + "  "} {
		t.Run(client, func(t *testing.T) {
			s, _ := demoJobServer(t)
			token := ""
			var firstName string
			var firstExpiry float64
			for generation := range 2 {
				r := httptest.NewRequest("POST", "/api/demo/apps", bytes.NewReader(demoHTTPSource(t)))
				r.RemoteAddr = "192.0.2.1:1"
				r.Header.Set("Content-Type", "application/gzip")
				r.Header.Set("User-Agent", "http-library")
				r.Header.Set("X-Carlos-Client", client)
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				w := newDemoRecorder()
				s.mux.ServeHTTP(w, r)
				if w.Code != 202 {
					t.Fatalf("publish: %d %s", w.Code, w.Body.String())
				}
				var got map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				job, ok := got["jobId"].(string)
				if !ok || !demobuild.ValidJobID(job) {
					t.Fatalf("jobId missing: %v", got)
				}
				wantFields := 4
				if generation == 0 {
					wantFields = 7
				}
				if len(got) != wantFields || got["statusUrl"] != s.cfg.Origin+"/api/demo/jobs/"+job {
					t.Fatalf("reply contract: %v", got)
				}
				jr, err := s.readDemoJob(t.Context(), job)
				if err != nil {
					t.Fatal(err)
				}
				d, err := s.store.demoByID(t.Context(), jr.Job.DemoID)
				if err != nil {
					t.Fatal(err)
				}
				life, err := s.store.AppLife(d.AccountID, d.App)
				if err != nil {
					t.Fatal(err)
				}
				if got["name"] != d.Name || got["expiresAt"] != float64(life.ExpiresAt) {
					t.Fatalf("identity/expiry: %v", got)
				}
				wantClient := strings.TrimSpace(client)
				if len(wantClient) > 100 {
					wantClient = wantClient[:100]
				}
				if d.Client != wantClient {
					t.Fatalf("client=%q want %q", d.Client, wantClient)
				}
				if generation == 0 {
					token, _ = got["claimToken"].(string)
					firstName = d.Name
					firstExpiry = got["expiresAt"].(float64)
					link, _ := got["claimUrl"].(string)
					code, ok := strings.CutPrefix(link, s.cfg.Origin+"/demo/claim#")
					if token == "" || got["claimAvailable"] != false || !ok || code == "" || code == token {
						t.Fatalf("claim reply: %v", got)
					}
				} else if got["name"] != firstName || got["expiresAt"] != firstExpiry {
					t.Fatal("update changed identity or expiry")
				}
				status := demoSettlementStatus(t, s, jr.Job)
				if status["state"] != "building" || status["jobId"] != job || status["status"] != nil || status["jobID"] != nil {
					t.Fatalf("status contract: %v", status)
				}
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state='failed' WHERE id=?`, job); err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.db.Exec(`UPDATE demo_apps SET active_job_id='' WHERE demo_id=?`, d.ID); err != nil {
					t.Fatal(err)
				}
				// Keep the stored expiry unchanged, but make recomputing it from
				// creation time give a different answer for the update reply.
				if _, err := s.store.db.Exec(`UPDATE demo_apps SET created_at=created_at-60 WHERE demo_id=?`, d.ID); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDemoLeaseOutagePreservesAttempts(t *testing.T) {
	for _, update := range []bool{false, true} {
		for _, failedRead := range []bool{false, true} {
			t.Run(fmt.Sprintf("update=%v/read-error=%v", update, failedRead), func(t *testing.T) {
				s, _ := demoJobServer(t)
				leaser := &fakePolicyLeaser{}
				s.cfg.Bucket = "deployment"
				s.cfg.PolicyLease = leaser.leaser
				s.demoLeaseState = func(_ context.Context, bucket, prefix, region string) (bool, string, time.Time, error) {
					if bucket != "deployment" || prefix != appPolicyLeasePrefix || region != "" {
						t.Error("wrong lease read location")
					}
					if failedRead {
						return false, "", time.Time{}, errors.New("offline")
					}
					return true, "another-console", time.Now().Add(time.Minute), nil
				}
				token, id := "", ""
				if update {
					in := demoTestAdmission(t, s.cfg.Demo)
					d, err := s.store.ReserveDemo(t.Context(), in)
					if err != nil {
						t.Fatal(err)
					}
					token, id = "Bearer "+in.Identity.Token, d.ID
				}
				w := demoRequest(s, token, "192.0.2.1")
				if w.Code != 503 {
					t.Fatalf("status=%d", w.Code)
				}
				var n int
				if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&n); err != nil || n != 0 {
					t.Fatalf("creates=%d err=%v", n, err)
				}
				if update {
					if err := s.store.db.QueryRow(`SELECT update_attempts FROM demo_apps WHERE demo_id=?`, id).Scan(&n); err != nil || n != 0 {
						t.Fatalf("updates=%d err=%v", n, err)
					}
				}
				if leaser.callCount() != 0 {
					t.Fatal("read-only precheck acquired a lease")
				}
			})
		}
	}
}
