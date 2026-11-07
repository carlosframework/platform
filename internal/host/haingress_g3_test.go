package host

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

type g3StartupStore struct {
	*ciCountingStore
	mu      sync.Mutex
	fail    map[string]int
	reads   map[string]int
	entered chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func (s *g3StartupStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	_, injected := s.fail[prefix]
	failed := injected && s.reads[prefix] == 1
	s.mu.Unlock()
	if failed {
		return nil, fmt.Errorf("transient scope read (List fallback)")
	}
	return s.ciCountingStore.List(ctx, prefix)
}

func (s *g3StartupStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	s.mu.Lock()
	s.reads[prefix]++
	fail := s.fail[prefix] > 0
	if fail {
		s.fail[prefix]--
	}
	s.mu.Unlock()
	if fail {
		if s.entered != nil {
			s.once.Do(func() { close(s.entered) })
			select {
			case <-s.resume:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, fmt.Errorf("transient scope read")
	}
	return s.ciCountingStore.ListETags(ctx, prefix)
}

func g3StartupFixture(t *testing.T) (*g3StartupStore, *provision.RecordView) {
	t.Helper()
	t.Setenv("CARLOS_HOST_CLAIM", "")
	t.Setenv("CARLOS_REGION_HA", "true")
	t.Setenv("CARLOS_REGION", "")
	s := &g3StartupStore{ciCountingStore: newCICountingStore(t), fail: map[string]int{}, reads: map[string]int{}}
	a := domains.Sqid(2)
	if _, err := s.Put(t.Context(), "accounts/"+a+"/account.json", []byte(fmt.Sprintf(`{"id":2,"sqid":%q,"name":"fixture"}`, a)), ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 79; i++ {
		app := fmt.Sprintf("app%02d", i)
		rec := provision.Record{Schema: 1, Host: app + ".example.com", Slug: app, Account: a, App: app, Channel: "stable", Region: "elsewhere", CreatedAt: time.Now()}
		if err := provision.CreateRecord(t.Context(), s, rec); err != nil {
			t.Fatal(err)
		}
	}
	oldWatch, oldView := armedChangeWatch.Load(), armedRecordView.Load()
	v := armChangeIndex(t.Context(), admissionEnv, func(context.Context) (release.Store, error) { return s, nil })
	t.Cleanup(func() { armedChangeWatch.Store(oldWatch); armedRecordView.Store(oldView) })
	if v == nil {
		t.Fatal("view not armed")
	}
	if err := v.Refresh(t.Context()); err != nil || !v.Snapshot().Complete {
		t.Fatalf("initial view: %v", err)
	}
	for i := 0; i < 79; i++ {
		app := fmt.Sprintf("app%02d", i)
		if err := provision.PutManifest(t.Context(), s, a, app, provision.Manifest{Schema: 1, App: app, Domain: "example.com"}); err != nil {
			t.Fatal(err)
		}
		if i < 8 {
			s.fail[provision.RecordsPrefix(a, app)] = 1
		}
	}
	s.reset()
	s.reads = map[string]int{}
	aliasClaimCache.Reset()
	oldAuthority := boxAssetAuthority
	boxAssetAuthority = newAssetAuthority(nil)
	t.Cleanup(func() {
		aliasClaimCache.Reset()
		boxAssetAuthority = oldAuthority
	})
	oldRoutes, oldAliases, oldRegional, oldEpoch := boxHAIngress.routes.Load(), boxHAIngress.aliases.Load(), boxHAIngress.regional.Load(), boxHAIngress.epoch
	boxHAIngress.routes.Store(nil)
	boxHAIngress.aliases.Store(nil)
	boxHAIngress.regional.Store(nil)
	boxHAIngress.epoch = 0
	t.Cleanup(func() {
		boxHAIngress.routes.Store(oldRoutes)
		boxHAIngress.aliases.Store(oldAliases)
		boxHAIngress.regional.Store(oldRegional)
		boxHAIngress.epoch = oldEpoch
	})
	return s, v
}

func TestG3StartupTransientScopeRefreshes(t *testing.T) {
	s, v := g3StartupFixture(t)
	reg := edgesTestRegistry(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	runHAIngressStartup(ctx, func(context.Context) (release.Store, error) { return s, nil }, newBoxJudge(claimsOffEnv), reg)
	if ctx.Err() != nil || !v.Snapshot().Complete {
		t.Fatalf("startup incomplete: %v", ctx.Err())
	}
	got := s.count("GetIfChanged", release.ChangeIndexKey)
	t.Logf("80 scopes, 8 transient failures: startup required %d refreshes", got)
	if got != 1 {
		t.Fatalf("refreshes = %d, want 1", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for prefix, reads := range s.reads {
		if !strings.HasSuffix(prefix, "/instances/") {
			continue
		}
		want := 1
		if _, failed := s.fail[prefix]; failed {
			want = 2
		}
		if reads != want {
			t.Errorf("%s read %d times, want %d", prefix, reads, want)
		}
	}
}

func TestG3StartupAttemptBudget(t *testing.T) {
	for _, mode := range []string{"no-view", "warm", "cold", "cap", "parent"} {
		t.Run(mode, func(t *testing.T) {
			s, v := g3StartupFixture(t)
			s.fail = map[string]int{}
			want := 9 * time.Second // 79 apps and one account.
			if mode == "no-view" {
				armedRecordView.Store(nil)
				want = 5 * time.Second
			}
			if mode == "cap" {
				entries, _ := v.Watch().Observed()
				for i := 0; i < 400; i++ {
					entries[fmt.Sprintf("apps/bac/old%03d", i)] = 1
				}
				body, err := json.Marshal(release.ChangeIndex{Schema: 1, Entries: entries})
				if err != nil {
					t.Fatal(err)
				}
				_, etag, err := s.Get(t.Context(), release.ChangeIndexKey)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Put(t.Context(), release.ChangeIndexKey, body, etag); err != nil {
					t.Fatal(err)
				}
				want = 20 * time.Second
			}
			if mode == "cold" || mode == "cap" {
				v = armChangeIndex(t.Context(), admissionEnv, func(context.Context) (release.Store, error) { return s, nil })
			}
			reg := edgesTestRegistry(t)
			parent := t.Context()
			var parentDeadline time.Time
			if mode == "parent" {
				var cancel context.CancelFunc
				parentDeadline = time.Now().Add(time.Second)
				parent, cancel = context.WithDeadline(parent, parentDeadline)
				defer cancel()
			}
			var deadlines []time.Time
			start := time.Now()
			runHAIngressStartup(parent, func(ctx context.Context) (release.Store, error) {
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Error("startup has no deadline")
				}
				deadlines = append(deadlines, deadline)
				return s, nil
			}, newBoxJudge(claimsOffEnv), reg)
			if len(deadlines) == 0 {
				t.Fatal("startup did not reach alias pass")
			}
			for _, deadline := range deadlines {
				if mode == "parent" {
					if !deadline.Equal(parentDeadline) {
						t.Errorf("startup exceeded parent deadline: %v", deadline)
					}
				} else if got := deadline.Sub(start); got < want || got > want+time.Second {
					t.Errorf("startup budget = %s, want %s", got, want)
				}
			}
			if mode != "no-view" && !v.Snapshot().Complete {
				t.Fatal("startup view incomplete")
			}
		})
	}
}

func TestG3StartupHoldsAdmissionReconcile(t *testing.T) {
	s, _ := g3StartupFixture(t)
	s.entered, s.resume = make(chan struct{}), make(chan struct{})
	a := newFixedAdmission(admissionEnv, admissionHealth())
	oldAdmission := armedFixedAdmission.Swap(a)
	oldInventory := boxDepartureInventory
	boxDepartureInventory = &provision.DepartureInventory{}
	t.Cleanup(func() { armedFixedAdmission.Store(oldAdmission); boxDepartureInventory = oldInventory })
	if err := a.applyRole(boxroles.Serve, true); err != nil {
		t.Fatal(err)
	}
	a.observe(groupadmission.Facts{EnvLoaded: true, RolePublished: true, TerminationStarted: true})
	reg := edgesTestRegistry(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runHAIngressStartup(ctx, func(context.Context) (release.Store, error) { return s, nil }, newBoxJudge(claimsOffEnv), reg)
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-s.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("startup did not enter scope read")
	}
	cfg := ciReconcileConfig(t)
	reconciled := make(chan error, 1)
	reconcileDone := make(chan struct{})
	go func() {
		defer close(reconcileDone)
		reconciled <- reconcileSerialized(ctx, s, reg, cfg)
	}()
	defer func() { cancel(); <-reconcileDone }()
	select {
	case err := <-reconciled:
		t.Fatalf("reconcile bypassed startup lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	a.tick(ctx)
	if a.TenantAdmitted() {
		t.Fatal("admission opened while startup held reconcile")
	}
	close(s.resume)
	select {
	case err := <-reconciled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reconcile stayed blocked")
	}
	a.tick(ctx)
	if !a.TenantAdmitted() {
		t.Fatal("complete reconcile did not open admission")
	}
	t.Log("startup's record read blocked the real reconcile entry point and tenant admission; admission opened after reconcile")
}
