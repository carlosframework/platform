package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

type replicaDeniedStore struct {
	release.Store
	writes int
}

func (s *replicaDeniedStore) Put(context.Context, string, []byte, string) (string, error) {
	s.writes++
	return "", replicas.ErrFenced
}
func (s *replicaDeniedStore) Delete(context.Context, string) error {
	s.writes++
	return replicas.ErrFenced
}
func (s *replicaDeniedStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", replicas.ErrFenced
}

func TestReplicaReleaseFleetAPI(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if ok, err := reg.CreateFleet(registry.Fleet{Name: "home", Account: "acme", Bucket: "home-data"}); err != nil || !ok {
		t.Fatalf("fleet: %v", err)
	}
	token := "replica-test-token"
	hash := sha256.Sum256([]byte(token))
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: "b1", TokenHash: hex.EncodeToString(hash[:])}); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(filepath.Join(root, "records"))
	rec := provision.Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: "acme", Pool: "shop", Region: "fleet/home", Channel: "stable", CreatedAt: time.Now(), CreatedBy: "test"}
	if err := provision.CreateRecord(ctx, store, rec); err != nil {
		t.Fatal(err)
	}
	if err := provision.SetRecordFleetBox(ctx, store, rec.Account, rec.App, rec.Host, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "b1", time.Now()); err != nil {
		t.Fatal(err)
	}
	db, err := console.Open(filepath.Join(root, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv, err := console.NewServer(console.Config{Registry: path, Releases: store}, db)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Carlos-Version", "test")
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	denied := &replicaDeniedStore{}
	client := newCoordinatorClient(denied, ts.URL, "home", "b1", token)
	defer client.Close(ctx)
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
	unauthorized := &replicaCoordinatorAPI{base: ts.URL, fleet: "home", box: "b1", token: "wrong-token", client: &http.Client{Timeout: time.Second}}
	if _, err := unauthorized.coordinator(ctx, id, replicas.CoordinatorChange{Op: "acquire"}); !errors.Is(err, replicas.ErrFenced) || errors.Is(err, replicas.ErrConsoleUnreachable) {
		t.Fatalf("console's marked authorization 404: %v", err)
	}
	authority, err := client.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.Err(); err != nil {
		t.Fatal(err)
	}
	current, err := provision.GetRecord(ctx, store, id.Account, id.App, id.Host)
	if err != nil {
		t.Fatal(err)
	}
	term := current.Coordinator.Term
	var deploy replicas.Deploy
	for _, op := range []string{"begin", "releasing", "released"} {
		deploy, err = client.ReleaseState(ctx, id, replicas.ReleaseChange{Op: op, ID: "deploy-1", Term: term, Revision: deploy.Revision, Target: replicas.Build{Version: "v1", Digest: "canonical"}})
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
	}
	if deploy.Phase != "released" || denied.writes != 0 {
		t.Fatalf("result %s; direct fleet writes %d", deploy.Phase, denied.writes)
	}
}

func TestCoordinatorTrustedStoreAdapter(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	rec := provision.Record{Schema: 1, Account: "acme", App: "shop", Host: "shop.example.com", Slug: "shop", Pool: "shop", Channel: "stable", Region: "ie", CreatedAt: time.Now(), CreatedBy: "test"}
	if err := provision.CreateRecord(ctx, store, rec); err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
	adapter := &replicaCoordinatorStore{store: store}
	reply, err := adapter.coordinator(ctx, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"})
	if err != nil {
		t.Fatal(err)
	}
	_, serialBefore, err := release.ReadSerial(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	renewed, err := adapter.coordinator(ctx, id, replicas.CoordinatorChange{Op: "renew", Term: reply.Lease.Term, Box: "local", BootID: "boot"})
	if err != nil {
		t.Fatal(err)
	}
	_, serialAfter, err := release.ReadSerial(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Lease.Term != reply.Lease.Term || serialBefore != serialAfter {
		t.Fatal("renewal changed term or serial")
	}
	var deploy replicas.Deploy
	for _, op := range []string{"begin", "releasing", "released"} {
		deploy, err = adapter.releaseState(ctx, id, replicas.ReleaseChange{Op: op, ID: "deploy", Term: reply.Lease.Term, Revision: deploy.Revision, Target: replicas.Build{Version: "v1", Digest: "canonical"}})
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
	}
	before, err := provision.GetRecord(ctx, store, id.Account, id.App, id.Host)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := adapter.releaseState(ctx, id, replicas.ReleaseChange{Op: "released", ID: deploy.ID, Term: deploy.Term, Revision: deploy.Revision - 1, Target: deploy.Target})
	if err != nil {
		t.Fatal(err)
	}
	after, err := provision.GetRecord(ctx, store, id.Account, id.App, id.Host)
	if err != nil {
		t.Fatal(err)
	}
	if replay.Revision != deploy.Revision || before.RecordSeq != after.RecordSeq {
		t.Fatal("replay rewrote released evidence")
	}
}

type coordinatorTickProbe struct{ calls int }

func (p *coordinatorTickProbe) SignalTick() { p.calls++ }

func TestCoordinatorAgentTick(t *testing.T) {
	f := newFastFixture(t)
	d := f.deps(nil)
	p := &coordinatorTickProbe{}
	d.coordinator = p
	for i := 0; i < 2; i++ {
		fastTick(context.Background(), d, time.Now())
	}
	if p.calls != 2 {
		t.Fatalf("coordinator ticks = %d", p.calls)
	}
}

func TestCoordinatorAgentShutdown(t *testing.T) {
	ctx := context.Background()
	var released bool
	client := activator.NewCoordinatorClient("box", "boot", func(ctx context.Context, _ replicas.Identity, c replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		if c.Op == "release" {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("shutdown release has no deadline")
			}
			released = true
		}
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: c.Box, BootID: c.BootID}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	id := replicas.Identity{Account: "acme", App: "shop", Host: "shop.example.com", Incarnation: "lifetime"}
	a, err := client.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	closeReplicaCoordinator(client)
	if !released || a.Err() == nil {
		t.Fatal("shutdown did not release and invalidate authority")
	}
	if _, err := client.Acquire(ctx, id); err == nil {
		t.Fatal("closed coordinator acquired authority")
	}
}

func TestReplicaReleaseObservationUsesExistingReads(t *testing.T) {
	ctx := context.Background()
	s := &countingStore{Store: release.NewDirStore(t.TempDir())}
	rec := provision.Record{Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Channel: "stable", CreatedAt: time.Now()}
	if err := provision.CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	// Store both fields on the existing record object, as the typed writers do.
	rec.Coordinator = &replicas.Coordinator{Term: "term", Box: "box", BootID: "boot", ExpiresAt: time.Now().Add(time.Minute)}
	rec.ReplicaDeploy = &replicas.Deploy{ID: "deploy", Incarnation: inc, Term: "term", Phase: "pending", Target: replicas.Build{Version: "v1", Digest: "canonical"}}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	key := provision.RecordKey(rec.Account, rec.App, rec.Host)
	_, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, key, raw, etag); err != nil {
		t.Fatal(err)
	}
	binary := []byte("shop executable")
	sum := sha256.Sum256(binary)
	artifactDigest := hex.EncodeToString(sum[:])
	manifest := release.Manifest{Schema: 1, App: rec.App, Version: "v1", Kind: "binary", Stateless: true,
		Artifacts: map[string]release.Artifact{release.BoxPlatform(): {File: "shop", SHA256: artifactDigest}}}
	manifestRaw, _ := json.Marshal(manifest)
	manifestKey := release.ManifestKey(rec.Account, rec.App, "v1")
	if _, err := s.Put(ctx, manifestKey, manifestRaw, ""); err != nil {
		t.Fatal(err)
	}
	opt := t.TempDir()
	if err := release.StageArtifact(opt, rec.Account, "v1", rec.App, binary); err != nil {
		t.Fatal(err)
	}
	staged := release.StagedIdentity{Version: "v1", StagedPath: release.VersionPath(opt, rec.Account, "v1", rec.App), Digest: artifactDigest}
	rt := registry.Route{Account: rec.Account, App: rec.App, Host: rec.Host}
	read := haRecordFacts(func(context.Context) (release.Store, error) { return s, nil }, nil)
	s.gets = nil
	facts, err := read(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	stateless, digest, err := release.CanonicalStatelessDigest(ctx, s, rec.Account, rec.App, staged)
	if err != nil {
		t.Fatal(err)
	}
	observed := activator.WithReplicaReleaseObservation(ctx, facts, replicas.Build{Version: staged.Version, Digest: digest}, stateless)
	id, target, deploy, err := activator.ObservedReplicaRelease(observed, rt)
	manifestSum := sha256.Sum256(manifestRaw)
	if err != nil || id.Incarnation != inc || facts.Coordinator == nil || facts.Coordinator.Term != "term" || deploy == nil || deploy.ID != "deploy" || target.Digest != hex.EncodeToString(manifestSum[:]) || target.Digest == artifactDigest {
		t.Fatalf("observation: %+v %+v %+v %v", id, target, deploy, err)
	}
	if len(s.gets) != 2 || s.gets[key] != 1 || s.gets[manifestKey] != 1 {
		t.Fatalf("extra reads: %v", s.gets)
	}
	// Callers cannot mutate the attempt's snapshot through its input or output.
	facts.ReplicaDeploy.ID = "changed"
	deploy.ID = "changed again"
	_, _, again, err := activator.ObservedReplicaRelease(observed, rt)
	if err != nil || again.ID != "deploy" {
		t.Fatal("observation was mutated")
	}
	for _, tc := range []struct {
		name  string
		ctx   context.Context
		route registry.Route
	}{
		{"missing", ctx, rt},
		{"stateful", activator.WithReplicaReleaseObservation(ctx, facts, target, false), rt},
		{"missing record", activator.WithReplicaReleaseObservation(ctx, activator.RecordFacts{}, target, true), rt},
		{"missing target", activator.WithReplicaReleaseObservation(ctx, facts, replicas.Build{}, true), rt},
		{"wrong route", observed, registry.Route{Account: "other", App: rt.App, Host: rt.Host}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := activator.ObservedReplicaRelease(tc.ctx, tc.route); err == nil {
				t.Fatal("incomplete observation admitted")
			}
		})
	}
	if _, err := read(ctx, registry.Route{Account: rt.Account, App: rt.App, Host: "missing.example.com"}); err == nil {
		t.Fatal("missing record admitted")
	}
	if err := s.Delete(ctx, manifestKey); err != nil {
		t.Fatal(err)
	}
	if yes, digest, err := release.CanonicalStatelessDigest(ctx, s, rt.Account, rt.App, staged); err == nil || yes || digest != "" {
		t.Fatal("missing canonical manifest admitted")
	}
}

func TestCoordinatorConstructorTrustedStore(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	rec := provision.Record{Schema: 1, Account: "acme", App: "shop", Host: "shop.example.com", Channel: "stable", CreatedAt: time.Now()}
	if err := provision.CreateRecord(ctx, store, rec); err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	client := newCoordinatorClient(store, "", "", "box", "")
	t.Cleanup(func() { closeReplicaCoordinator(client) })
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
	if _, err := client.Acquire(ctx, id); err != nil {
		t.Fatal(err)
	}
	closeReplicaCoordinator(client)
	got, err := provision.GetRecord(ctx, store, id.Account, id.App, id.Host)
	if err != nil || got.Coordinator == nil || got.Coordinator.ExpiresAt.After(time.Now()) {
		t.Fatalf("shutdown did not expire stored coordination: %+v %v", got, err)
	}
}

func TestCoordinatorAPITransientStatus(t *testing.T) {
	for _, status := range []int{500, 503, 429, 408, 403} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Carlos-Version", "test")
				w.WriteHeader(status)
			}))
			defer server.Close()
			api := &replicaCoordinatorAPI{base: server.URL, client: server.Client()}
			_, err := api.coordinator(context.Background(), replicas.Identity{}, replicas.CoordinatorChange{Op: "renew"})
			if err == nil || errors.Is(err, replicas.ErrFenced) != (status == 403) {
				t.Fatalf("status %d: %v", status, err)
			}
		})
	}
}

type replicaTransientStore struct {
	release.Store
	fail     atomic.Bool
	attempts atomic.Int32
}

func (s *replicaTransientStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if s.fail.Load() && strings.HasSuffix(key, "/shop.example.com.json") {
		s.attempts.Add(1)
		return "", context.DeadlineExceeded
	}
	return s.Store.Put(ctx, key, body, etag)
}

type replicaHandlerTransport struct {
	handler http.Handler
	status  int
}

func (tr *replicaHandlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	w.Header().Set("X-Carlos-Version", "test")
	tr.handler.ServeHTTP(w, r)
	tr.status = w.Code
	return w.Result(), nil
}

func TestCoordinatorFleetTransientRenewal(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if ok, err := reg.CreateFleet(registry.Fleet{Name: "home", Account: "acme", Bucket: "home-data"}); err != nil || !ok {
		t.Fatalf("fleet: %v", err)
	}
	token := "replica-test-token"
	hash := sha256.Sum256([]byte(token))
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: "b1", TokenHash: hex.EncodeToString(hash[:])}); err != nil {
		t.Fatal(err)
	}
	store := &replicaTransientStore{Store: release.NewDirStore(filepath.Join(root, "records"))}
	rec := provision.Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: "acme", Pool: "shop", Region: "fleet/home", Channel: "stable", CreatedAt: time.Now(), CreatedBy: "test"}
	if err := provision.CreateRecord(ctx, store, rec); err != nil {
		t.Fatal(err)
	}
	if err := provision.SetRecordFleetBox(ctx, store, rec.Account, rec.App, rec.Host, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "b1", time.Now()); err != nil {
		t.Fatal(err)
	}
	db, err := console.Open(filepath.Join(root, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv, err := console.NewServer(console.Config{Registry: path, Releases: store}, db)
	if err != nil {
		t.Fatal(err)
	}

	transport := &replicaHandlerTransport{handler: srv}
	api := &replicaCoordinatorAPI{base: "http://console.example.com", fleet: "home", box: "b1", token: token, client: &http.Client{Transport: transport}}
	_, err = api.coordinator(ctx, replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host}, replicas.CoordinatorChange{Op: "renew"})
	if !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("preflight: %v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		client := activator.NewCoordinatorClient("b1", "boot", api.coordinator, api.releaseState)
		defer client.Close(ctx)
		inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		if err != nil {
			t.Fatal(err)
		}
		id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
		authority, err := client.Acquire(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		until, err := authority.SafeUntil()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(replicas.CoordinatorRenewAfter)
		store.fail.Store(true)
		client.Tick(ctx)
		if transport.status != http.StatusServiceUnavailable || store.attempts.Load() == 0 {
			t.Fatalf("renew status %d; failed writes %d", transport.status, store.attempts.Load())
		}
		after, err := authority.SafeUntil()
		if err != nil || !after.Equal(until) {
			t.Fatalf("transient renewal changed authority: %v, %v -> %v", err, until, after)
		}
		select {
		case <-authority.Lost():
			t.Fatal("transient renewal closed authority")
		default:
		}
		_, err = client.ReleaseState(ctx, id, replicas.ReleaseChange{Op: "begin", ID: "deploy", Target: replicas.Build{Version: "v1", Digest: "canonical"}})
		if err == nil || errors.Is(err, replicas.ErrFenced) || transport.status != http.StatusServiceUnavailable {
			t.Fatalf("release store failure: HTTP %d, %v", transport.status, err)
		}
		store.fail.Store(false)
		time.Sleep(time.Second)
		client.Tick(ctx)
		after, err = authority.SafeUntil()
		if transport.status != http.StatusOK || err != nil || !after.After(until) {
			t.Fatalf("renewal recovery: HTTP %d, %v, %v", transport.status, err, after)
		}
		current, err := provision.GetRecord(ctx, store, id.Account, id.App, id.Host)
		if err != nil {
			t.Fatal(err)
		}
		_, err = provision.SetRecordCoordinator(ctx, store, id, replicas.CoordinatorChange{Op: "release", Term: current.Coordinator.Term, Box: "b1", BootID: "boot"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(replicas.CoordinatorRenewAfter)
		client.Tick(ctx)
		if transport.status != http.StatusConflict || !errors.Is(authority.Err(), replicas.ErrFenced) {
			t.Fatalf("fenced renewal: HTTP %d, %v", transport.status, authority.Err())
		}
		select {
		case <-authority.Lost():
		default:
			t.Fatal("fence kept authority open")
		}
	})
}

func TestCoordinatorHangingConsoleDoesNotDelayFastTick(t *testing.T) {
	f := newFastFixture(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		renewing := make(chan struct{})
		cancelled := make(chan struct{})
		client := activator.NewCoordinatorClient("box", "boot", func(ctx context.Context, _ replicas.Identity, c replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
			if c.Op == "renew" {
				select {
				case <-renewing:
				default:
					close(renewing)
				}
				<-ctx.Done()
				select {
				case <-cancelled:
				default:
					close(cancelled)
				}
				return replicas.CoordinatorReply{}, ctx.Err()
			}
			return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
		}, nil)
		client.Start(ctx)
		defer client.Close(ctx)
		a, err := client.Acquire(ctx, replicas.Identity{Account: "bab", App: "shop", Host: "shop.example.com", Incarnation: "life"})
		if err != nil {
			t.Fatal(err)
		}
		passes := 0
		d := f.deps(func() { passes++ })
		d.coordinator = client
		fastTick(ctx, d, time.Now())
		synctest.Wait()
		select {
		case <-renewing:
			t.Fatal("renewed before five minutes")
		default:
		}
		time.Sleep(replicas.CoordinatorRenewAfter)
		fastTick(ctx, d, time.Now())
		synctest.Wait()
		select {
		case <-renewing:
		default:
			t.Fatal("five-minute renewal was not signalled")
		}
		if err := release.BumpSerial(ctx, f.store, time.Now()); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		fastTick(ctx, d, start.Add(2*time.Second))
		if time.Since(start) != 0 || passes != 1 {
			t.Fatalf("fast tick waited: elapsed=%s passes=%d", time.Since(start), passes)
		}
		if a.Err() != nil {
			t.Fatal("transient outage lost authority early")
		}
		client.Close(ctx)
		select {
		case <-cancelled:
		default:
			t.Fatal("shutdown did not cancel renewal")
		}
		if a.Err() == nil {
			t.Fatal("shutdown retained authority")
		}
	})
}

func TestCoordinatorAPIConsoleUnreachable(t *testing.T) {
	for _, tc := range []struct {
		name          string
		code          int
		version, body string
		want          error
	}{
		{"hub 404", 404, "", "", replicas.ErrConsoleUnreachable},
		{"console 404", 404, "test", "", replicas.ErrFenced},
		{"proxy 502", 502, "test", "", replicas.ErrConsoleUnreachable},
		{"console 503", 503, "test", "", replicas.ErrConsoleUnreachable},
		{"unmarked conflict", 409, "", "", replicas.ErrConsoleUnreachable},
		{"unmarked success", 200, "", `{}`, replicas.ErrConsoleUnreachable},
		{"fenced", 409, "test", `{}`, replicas.ErrFenced},
		{"success", 200, "test", `{}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Carlos-Version", tc.version)
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			api := &replicaCoordinatorAPI{base: server.URL, client: &http.Client{Timeout: time.Second}}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			for _, op := range []string{"coordinator", "release", "retired"} {
				id := replicas.Identity{Host: "shop.example.com"}
				var err error
				if op == "retired" {
					err = api.retired(ctx, id, 1)
				} else {
					err = api.post(ctx, id, op, struct{}{}, new(any))
				}
				if !errors.Is(err, tc.want) || tc.want == replicas.ErrConsoleUnreachable && errors.Is(err, replicas.ErrFenced) {
					t.Fatalf("%s: %v, want %v", op, err, tc.want)
				}
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	api := &replicaCoordinatorAPI{base: "http://127.0.0.1:1", client: &http.Client{Timeout: time.Second}}
	if err := api.post(ctx, replicas.Identity{}, "coordinator", struct{}{}, new(any)); !errors.Is(err, replicas.ErrConsoleUnreachable) {
		t.Fatalf("transport error: %v", err)
	}
}

func TestCoordinatorAPIReachabilityLogsTransitions(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	api := &replicaCoordinatorAPI{}
	id := replicas.Identity{Host: "shop.example.com"}
	for _, err := range []error{nil, replicas.ErrConsoleUnreachable, replicas.ErrConsoleUnreachable, nil, nil, replicas.ErrConsoleUnreachable} {
		api.observe(id, err)
	}
	if strings.Count(buf.String(), "console unreachable=true") != 2 || strings.Count(buf.String(), "console unreachable=false") != 1 {
		t.Fatalf("logs: %s", buf.String())
	}
}
