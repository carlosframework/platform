package console

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func sidecarEnableHAFixture(t *testing.T) *leftoverFx {
	t.Helper()
	fx := haCreateHome(t)
	createCapacityEvidence(t, fx.srv, "allow", func(m map[string]any) { m["served_pools"] = []string{""} })
	enableSidecars(t, fx.consoleFixture, "titogo", provision.SidecarManifest{Schema: 1, App: "titogo", Args: []string{"work"}})
	return fx
}

func TestSidecarHAEnableGuard(t *testing.T) {
	for _, stamped := range []bool{true, false} {
		name := "legacy-allowed"
		if stamped {
			name = "stamped-refused"
		}
		t.Run(name, func(t *testing.T) {
			fx := sidecarEnableHAFixture(t)
			if !stamped {
				fx.srv.cfg.HARegions = nil
			}
			code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot"}`)
			if code != http.StatusCreated {
				t.Fatalf("create: %d %s", code, out)
			}
			fx.srv.cfg.HARegions = []string{"ie"}
			key := provision.SidecarManifestKey("bab", "titogo")
			before, _, err := fx.rel.Get(context.Background(), key)
			if err != nil {
				t.Fatal(err)
			}
			recordKey := provision.SidecarRecordKey("bab", "titogo", "bot")
			recordBefore, _, err := fx.rel.Get(context.Background(), recordKey)
			if err != nil {
				t.Fatal(err)
			}
			code, _, out = rawReq(t, http.MethodPut, sidecarEnableURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"hibernate":false}`)
			after, _, err := fx.rel.Get(context.Background(), key)
			if err != nil {
				t.Fatal(err)
			}
			if stamped {
				if code != http.StatusBadRequest || ltErr(out) != "high availability sidecars must allow hibernation." {
					t.Errorf("enable: %d %s", code, out)
				}
				if !bytes.Equal(before, after) {
					t.Error("refused enable changed manifest bytes")
				}
			} else {
				if code != http.StatusOK {
					t.Fatalf("enable: %d %s", code, out)
				}
				m, err := provision.GetSidecarManifest(context.Background(), fx.rel, "bab", "titogo")
				if err != nil || m.HibernateOrDefault() {
					t.Fatalf("legacy-only manifest: %+v, %v", m, err)
				}
			}
			recordAfter, _, err := fx.rel.Get(context.Background(), recordKey)
			if err != nil || !bytes.Equal(recordBefore, recordAfter) {
				t.Fatalf("enable changed record: %s, %v", recordAfter, err)
			}
		})
	}
}

type sidecarEnableListFailure struct{ release.Store }

func (s *sidecarEnableListFailure) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == provision.SidecarsPrefix("bab", "titogo") {
		return nil, errors.New("sidecar-list-injected-failure")
	}
	return s.Store.List(ctx, prefix)
}

func TestSidecarHAEnableListError(t *testing.T) {
	fx := sidecarEnableHAFixture(t)
	key := provision.SidecarManifestKey("bab", "titogo")
	before, _, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	tracked := &haCreateStore{Store: &sidecarEnableListFailure{Store: fx.srv.cfg.Releases}}
	fx.srv.cfg.Releases = tracked
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	code, _, out := rawReq(t, http.MethodPut, sidecarEnableURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"hibernate":false}`)
	if code != http.StatusBadGateway || ltErr(out) != "could not read the sidecar" {
		t.Errorf("enable: %d %s", code, out)
	}
	if !strings.Contains(logs.String(), "sidecar-list-injected-failure") || !strings.Contains(logs.String(), "bab/titogo") {
		t.Errorf("missing contextual list failure log: %s", logs.String())
	}
	if n, _ := tracked.counts(); n != 0 {
		t.Errorf("list error attempted %d writes", n)
	}
	after, _, err := fx.rel.Get(context.Background(), key)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("list error changed manifest: %s, %v", after, err)
	}
}

type sidecarEnableBarrierStore struct {
	release.Store
	key     string
	entered chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func (s *sidecarEnableBarrierStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if key == s.key {
		s.once.Do(func() {
			close(s.entered)
			select {
			case <-s.resume:
			case <-ctx.Done():
			}
		})
	}
	return s.Store.Put(ctx, key, body, etag)
}

func TestSidecarHAEnableCreateRace(t *testing.T) {
	for _, first := range []string{"create", "enable"} {
		t.Run(first+"-writes-first", func(t *testing.T) {
			fx := sidecarEnableHAFixture(t)
			key := provision.SidecarRecordKey("bab", "titogo", "bot")
			if first == "enable" {
				key = provision.SidecarManifestKey("bab", "titogo")
			}
			barrier := &sidecarEnableBarrierStore{Store: fx.srv.cfg.Releases, key: key, entered: make(chan struct{}), resume: make(chan struct{})}
			fx.srv.cfg.Releases = barrier
			var resumeOnce sync.Once
			resume := func() { resumeOnce.Do(func() { close(barrier.resume) }) }
			defer resume()
			type response struct {
				code int
				body string
			}
			create, enable := make(chan response, 1), make(chan response, 1)
			startCreate := func() {
				go func() {
					code, _, body := rawReq(t, http.MethodPost, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot"}`)
					create <- response{code, body}
				}()
			}
			startEnable := func() {
				go func() {
					code, _, body := rawReq(t, http.MethodPut, sidecarEnableURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"hibernate":false}`)
					enable <- response{code, body}
				}()
			}
			if first == "create" {
				startCreate()
			} else {
				startEnable()
			}
			select {
			case <-barrier.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("first request never reached its write")
			}
			waiting := make(chan struct{})
			var waitOnce sync.Once
			hook := func(kind, key, event string) {
				if kind == "app" && key == "bab/titogo" && event == lockWaiting {
					waitOnce.Do(func() { close(waiting) })
				}
			}
			lifetimeLockHook.Store(&hook)
			defer lifetimeLockHook.Store(nil)
			second := enable
			if first == "create" {
				startEnable()
			} else {
				second = create
				startCreate()
			}
			// The second request either reaches the shared lock or exposes
			// the old race by completing before the first write is released.
			select {
			case <-waiting:
			case got := <-second:
				second <- got
			case <-time.After(10 * time.Second):
				t.Fatal("second request neither waited nor answered")
			}
			resume()
			get := func(ch <-chan response) response {
				select {
				case got := <-ch:
					return got
				case <-time.After(10 * time.Second):
					t.Fatal("request did not finish")
					return response{}
				}
			}
			c, e := get(create), get(enable)
			if first == "create" {
				if c.code != 201 || e.code != 400 || ltErr(e.body) != "high availability sidecars must allow hibernation." {
					t.Errorf("create=%+v enable=%+v", c, e)
				}
			} else if e.code != 200 || c.code != 400 || ltErr(c.body) != "high availability sidecars must allow hibernation." {
				t.Errorf("create=%+v enable=%+v", c, e)
			}
			m, err := provision.GetSidecarManifest(context.Background(), fx.rel, "bab", "titogo")
			if err != nil {
				t.Fatal(err)
			}
			rec, err := provision.GetSidecarRecord(context.Background(), fx.rel, "bab", "titogo", "bot")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if rec != nil && rec.HA && !m.HibernateOrDefault() {
				t.Error("accepted manifest stranded a stamped sidecar without hibernation")
			}
			if first == "enable" && rec != nil {
				t.Error("refused create left a record")
			}
		})
	}
}

type sidecarManifestRecheckStore struct {
	release.Store
	reads int
	fail  bool
}

func (s *sidecarManifestRecheckStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == provision.SidecarManifestKey("bab", "titogo") {
		s.reads++
		if s.reads == 2 {
			if s.fail {
				return nil, "", errors.New("sidecar-manifest-recheck-failure")
			}
			m, etag, err := provision.GetSidecarManifestETag(ctx, s.Store, "bab", "titogo")
			if err != nil {
				return nil, "", err
			}
			m.Placement = provision.PlacementNoInbound
			if err := provision.PutSidecarManifestIfMatch(ctx, s.Store, "bab", "titogo", *m, etag); err != nil {
				return nil, "", err
			}
		}
	}
	return s.Store.Get(ctx, key)
}

func TestSidecarHAEnableCreateRecheck(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name, want := "stale-etag", http.StatusConflict
		if fail {
			name, want = "read-error", http.StatusBadGateway
		}
		t.Run(name, func(t *testing.T) {
			fx := sidecarEnableHAFixture(t)
			interleave := &sidecarManifestRecheckStore{Store: fx.srv.cfg.Releases, fail: fail}
			tracked := &haCreateStore{Store: interleave}
			fx.srv.cfg.Releases = tracked
			code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot"}`)
			if code != want {
				t.Errorf("create: %d %s, want %d", code, out, want)
			}
			if n, _ := tracked.counts(); n != 0 {
				t.Errorf("refused create attempted %d writes", n)
			}
			if _, err := provision.GetSidecarRecord(context.Background(), fx.rel, "bab", "titogo", "bot"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused create left a record: %v", err)
			}
		})
	}
}
