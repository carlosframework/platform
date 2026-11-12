package console

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

type copiesUploadStore struct {
	*copiesEvidenceStore
	key             string
	entered, resume chan struct{}
	once            sync.Once
}

func (s *copiesUploadStore) pause(ctx context.Context, key string) {
	if key == s.key {
		s.once.Do(func() {
			close(s.entered)
			select {
			case <-s.resume:
			case <-ctx.Done():
			}
		})
	}
}
func (s *copiesUploadStore) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	s.pause(ctx, key)
	return s.Store.Put(ctx, key, b, etag)
}
func (s *copiesUploadStore) PutFrom(ctx context.Context, key string, b io.ReadSeeker, n int64, etag string) (string, error) {
	s.pause(ctx, key)
	return release.PutObjectFrom(ctx, s.Store, key, b, n, etag)
}
func copiesUploadParts(t *testing.T, version string, rootfs, hibernate bool) []shipPart {
	t.Helper()
	if rootfs {
		img := []byte("rootfs test image")
		return []shipPart{rootfsMeta(t, version, len(img), hibernate), {name: "rootfs-linux-arm64", body: img}}
	}
	return []shipPart{metaPart(t, version, "binary"), {name: "linux-amd64", body: tinyProgramForConsole(t, "example.com/shop")}}
}
func TestCopiesShipUploadDoesNotBlockRollback(t *testing.T) {
	for _, tc := range []struct {
		name              string
		rootfs, hibernate bool
	}{
		{"binary", false, false}, {"rootfs always-on", true, false}, {"rootfs hibernating", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := rootfsShipFixture(t)
			fx := f.fx
			for _, v := range []string{"v1", "v2"} {
				if code, out := postShip(t, f.url("shop"), f.token, copiesUploadParts(t, v, tc.rootfs, tc.hibernate)); code != 201 {
					t.Fatalf("setup: %d %v", code, out)
				}
				if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "canary/x", v); err != nil {
					t.Fatal(err)
				}
			}
			file := "linux-amd64"
			if tc.rootfs {
				file = release.RootfsArtifactFile
			}
			st := &copiesUploadStore{copiesEvidenceStore: &copiesEvidenceStore{Store: fx.rel, gets: map[string]int{}}, key: release.ArtifactKey(fx.sqid, "shop", "v3", file), entered: make(chan struct{}), resume: make(chan struct{})}
			fx.srv.cfg.Releases = st
			var resume sync.Once
			defer resume.Do(func() { close(st.resume) })
			parts := copiesUploadParts(t, "v3", tc.rootfs, tc.hibernate)
			shipped := make(chan int, 1)
			go func() { c, _ := postShip(t, f.url("shop"), f.token, parts); shipped <- c }()
			select {
			case <-st.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("ship never began artifact upload")
			}
			cfgKey := appconfig.Key(fx.sqid, "shop")
			st.mu.Lock()
			earlyReads := st.gets[cfgKey]
			st.mu.Unlock()
			if earlyReads != 0 {
				t.Errorf("ship read copies config before upload finished: %d", earlyReads)
			}
			rolled := make(chan int, 1)
			go func() {
				c, _ := copiesCall(t, fx, f.token, copiesDoor{method: "POST", path: "/rollback", body: `{"channel":"canary/x"}`})
				rolled <- c
			}()
			early := false
			select {
			case c := <-rolled:
				early = true
				if c != 200 {
					t.Errorf("rollback: %d", c)
				}
			case <-time.After(3 * time.Second):
				t.Error("rollback blocked behind artifact upload")
			}
			resume.Do(func() { close(st.resume) })
			if !early {
				if c := <-rolled; c != 200 {
					t.Errorf("delayed rollback: %d", c)
				}
			}
			if c := <-shipped; c != 201 {
				t.Fatalf("ship: %d", c)
			}
			st.mu.Lock()
			reads := st.gets[cfgKey]
			st.mu.Unlock()
			want := 1 // rollback only; a hibernating ship adds its publication read.
			if tc.hibernate {
				want++
			}
			if reads != want {
				t.Errorf("config GETs=%d, want %d", reads, want)
			}
		})
	}
}

func TestCopiesHibernatingShipRechecksAfterUpload(t *testing.T) {
	f := rootfsShipFixture(t)
	fx := f.fx
	st := &copiesUploadStore{copiesEvidenceStore: &copiesEvidenceStore{Store: fx.rel, gets: map[string]int{}}, key: release.ArtifactKey(fx.sqid, "shop", "v1", release.RootfsArtifactFile), entered: make(chan struct{}), resume: make(chan struct{})}
	fx.srv.cfg.Releases = st
	var resume sync.Once
	defer resume.Do(func() { close(st.resume) })
	parts := copiesUploadParts(t, "v1", true, true)
	done := make(chan int, 1)
	go func() { c, _ := postShip(t, f.url("shop"), f.token, parts); done <- c }()
	select {
	case <-st.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no artifact upload")
	}
	// Fixture a count committed during the upload; admission must not reuse
	// evidence from before those bytes streamed.
	if _, err := appconfig.SetCopies(context.Background(), fx.rel, fx.sqid, "shop", 2); err != nil {
		t.Fatal(err)
	}
	resume.Do(func() { close(st.resume) })
	if c := <-done; c != 409 {
		t.Fatalf("hibernating manifest published after count increased: %d", c)
	}
	if _, _, err := fx.rel.Get(context.Background(), release.ManifestKey(fx.sqid, "shop", "v1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest exists: %v", err)
	}
}

func TestCopiesLegacySelectionDoesNotResolveAccount(t *testing.T) {
	// A nil SQL store makes an accidental AccountBySqid observable. A legacy
	// absent config/manifest needs no account lookup at this callback.
	s := &Server{cfg: Config{Releases: release.NewDirStore(t.TempDir())}}
	if err := s.statelessSelectionGuard(withWriteMemo(context.Background()), "bab", "shop", "edge")("v1"); err != nil {
		t.Fatal(err)
	}
}

func TestCopiesCaptureFailureIsUnavailable(t *testing.T) {
	fx, _ := copiesWorld(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "/", nil).WithContext(ctx)
	fx.srv.captureCopiesAdmission(r, acct, "shop")
	_, unlock, ref := fx.srv.beginCopiesMutation(context.WithoutCancel(r.Context()), acct, "shop")
	defer unlock()
	if ref == nil || ref.Status != 503 || ref.Msg != copiesUnread {
		t.Fatalf("capture SQL failure: %+v, want 503 C06", ref)
	}
}

type copiesSlowProvisioner struct {
	objstore.Provisioner
	entered, resume chan struct{}
	once            sync.Once
}

func (p *copiesSlowProvisioner) EnsureBucket(ctx context.Context, name string) (string, error) {
	p.once.Do(func() {
		close(p.entered)
		select {
		case <-p.resume:
		case <-ctx.Done():
		}
	})
	return p.Provisioner.EnsureBucket(ctx, name)
}
func TestCopiesClaimStorageWalkDoesNotHoldAppLock(t *testing.T) {
	cx := newClaimCase(t)
	approveStoreAccount(t, cx.consoleFixture, "operator@keymail.dev")
	m := titoManifest()
	m.PrivateStorage = true
	enableInstances(t, cx.consoleFixture, "titogo", m)
	slow := &copiesSlowProvisioner{Provisioner: cx.srv.cfg.StoreProvisioner, entered: make(chan struct{}), resume: make(chan struct{})}
	cx.srv.cfg.StoreProvisioner = slow
	var resume sync.Once
	defer resume.Do(func() { close(slow.resume) })
	done := make(chan int, 1)
	go func() {
		done <- cx.api(t, "POST", "/api/cli/apps/bab/titogo/instances", `{"host":"new.go.tito.io","region":"ie","channel":"edge"}`)
	}()
	select {
	case <-slow.entered:
	case code := <-done:
		t.Fatalf("create did not walk private storage: %d", code)
	case <-time.After(10 * time.Second):
		t.Fatal("no private storage walk")
	}
	if cx.srv.appLocks.held("bab/titogo") {
		t.Error("private storage walk holds the app copies lock")
	}
	lockDone := make(chan struct{})
	go func() { _ = cx.srv.withRecordLock("bab", "titogo", func() error { close(lockDone); return nil }) }()
	select {
	case <-lockDone:
	case <-time.After(3 * time.Second):
		t.Error("record writer blocked behind private storage walk")
	}
	resume.Do(func() { close(slow.resume) })
	if code := <-done; code != 201 && code != 202 {
		t.Fatalf("create: %d", code)
	}
}

func TestCopiesClaimFinishRechecksAfterStorage(t *testing.T) {
	fx, _ := copiesWorld(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	r := httptest.NewRequest("POST", "/", nil)
	fx.srv.captureCopiesAdmission(r, acct, "shop")
	held, unlock, ref := fx.srv.beginCopiesMutation(r.Context(), acct, "shop")
	if ref != nil {
		t.Fatal(ref)
	}
	if _, err := fx.srv.copiesDefault(held, fx.sqid, "shop"); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()
	unlocked := context.WithValue(held, copiesHeldKey{}, copiesHeld{})
	rec := provision.Record{Schema: 1, Account: fx.sqid, App: "shop", Host: "new.example.com", Slug: "new", Region: "fleet/pi", Channel: "edge"}
	body, _ := json.Marshal(rec)
	q := &claimCreateRequest{Context: unlocked, Record: hostops.Record{Body: body}}
	// The captured default memo is now stale. No authority implementation is
	// installed: a missed refusal would reach RecordEffects and panic.
	if _, err := appconfig.SetCopies(context.Background(), fx.rel, fx.sqid, "shop", 2); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if fx.srv.finishCopiesClaimCreate(w, q, acct, "shop") || w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), copiesCreateAtCopies) {
		t.Fatalf("finish reused admission from before storage: %d %s", w.Code, w.Body.String())
	}
	if fx.srv.appLocks.held(fx.sqid + "/shop") {
		t.Fatal("finish leaked app lock")
	}
}

func TestCopiesClaimCreateReadsDefaultOnce(t *testing.T) {
	cx := newClaimCase(t)
	enableInstances(t, cx.consoleFixture, "titogo", titoManifest())
	var reads atomic.Int32
	cx.rel.(*deletableStore).setGetHook(func(_ context.Context, key string) error {
		if key == appconfig.Key(cx.sqid, "titogo") {
			reads.Add(1)
		}
		return nil
	})
	code, _, body := rawReq(t, "POST", cx.ts.URL+"/api/cli/apps/bab/titogo/instances", cx.bearer,
		`{"host":"new.go.tito.io","region":"ie","channel":"edge"}`)
	if code != http.StatusCreated && code != http.StatusAccepted {
		t.Fatalf("claim create: %d %s", code, body)
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("legacy non-private claim create: %d default-config GETs, want 1", n)
	}
}

func TestCopiesShipManifestBudgetStartsAfterLock(t *testing.T) {
	fx, _ := copiesWorld(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	releaseLock := fx.srv.lockApp(fx.sqid, "shop")
	var released sync.Once
	defer released.Do(releaseLock)
	waiting := make(chan struct{})
	appLockWaits(t, fx.sqid, waiting)
	type result struct {
		ctx  context.Context
		done func()
		err  error
	}
	out := make(chan result, 1)
	go func() {
		ctx, done, err := fx.srv.copiesShipManifestGate(acct)(context.Background(), &release.Manifest{App: "shop", Hibernate: true})
		out <- result{ctx, done, err}
	}()
	<-waiting
	time.Sleep(300 * time.Millisecond)
	releasedAt := time.Now()
	released.Do(releaseLock)
	r := <-out
	defer r.done()
	if r.err != nil {
		t.Fatal(r.err)
	}
	deadline, ok := r.ctx.Deadline()
	if !ok || deadline.Before(releasedAt.Add(configStoreTimeout)) {
		t.Fatalf("manifest budget spent during lock wait: deadline %s, acquired after %s", deadline, releasedAt)
	}
}
