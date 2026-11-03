package console

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

type managedTestStore struct {
	release.Store
	mu   sync.Mutex
	gets int
	fail bool
}

func (m *managedTestStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == managedConfigKey {
		m.mu.Lock()
		m.gets++
		fail := m.fail
		m.mu.Unlock()
		if fail {
			return nil, "", errors.New("unreadable")
		}
	}
	return m.Store.Get(ctx, key)
}

type managedTestWatch struct {
	mu  sync.Mutex
	gen uint64
	ok  bool
}

func (w *managedTestWatch) Gen(string) (uint64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.gen, w.ok
}
func (w *managedTestWatch) set(gen uint64, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.gen, w.ok = gen, ok
}
func validManagedConfig() managedConfig {
	return managedConfig{Enabled: true, Ceiling: 10, Regions: map[string]managedRegion{"eu-west-1": {Image: "image", Subnets: []string{"subnet-a", "subnet-b"}, SecurityGroups: []string{"sg"}, RootGB: 20, Sizes: map[string]string{"large": "m7g.large"}}}}
}
func managedFixture(t *testing.T) (*Server, *managedTestStore, *managedTestWatch) {
	t.Helper()
	st := &managedTestStore{Store: release.NewDirStore(t.TempDir())}
	w := &managedTestWatch{gen: 1, ok: true}
	s := &Server{cfg: Config{Releases: st, SystemOperators: []string{" Operator@example.com "}}}
	s.managed.watch = w
	return s, st, w
}
func putManagedTest(t *testing.T, st release.Store, c managedConfig) {
	t.Helper()
	b, _ := json.Marshal(c)
	_, etag, _ := st.Get(context.Background(), managedConfigKey)
	if _, err := st.Put(context.Background(), managedConfigKey, b, etag); err != nil {
		t.Fatal(err)
	}
}
func TestManagedConfigValidation(t *testing.T) {
	for _, typ := range []string{"m7g.large", "c7gd.2xlarge", "c7gn.16xlarge", "is4gen.2xlarge", "r8g.large"} {
		c := validManagedConfig()
		c.Regions["eu-west-1"].Sizes["large"] = typ
		if err := validateManagedConfig(c); err != nil {
			t.Fatal(typ, err)
		}
	}
	for _, typ := range []string{"m7i.large", "z99g.large", "m7g.", "m7g.large.extra", "m7g.0xlarge", "m7g.garbage"} {
		c := validManagedConfig()
		c.Regions["eu-west-1"].Sizes["large"] = typ
		if validateManagedConfig(c) == nil {
			t.Fatalf("accepted %s", typ)
		}
	}
	for _, edit := range []func(*managedConfig){func(c *managedConfig) { c.Ceiling = -1 }, func(c *managedConfig) { c.AccountLimit = -1 }, func(c *managedConfig) { r := c.Regions["eu-west-1"]; r.RootGB = 0; c.Regions["eu-west-1"] = r }, func(c *managedConfig) { c.Regions["eu-west-1"].Subnets[0] = "" }, func(c *managedConfig) { c.Regions["eu-west-1"].SecurityGroups[0] = " " }, func(c *managedConfig) { c.Regions[""] = c.Regions["eu-west-1"] }} {
		c := validManagedConfig()
		edit(&c)
		if validateManagedConfig(c) == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
}
func TestManagedConfigGeneration(t *testing.T) {
	s, st, w := managedFixture(t)
	putManagedTest(t, st, validManagedConfig())
	st.gets = 0
	for _, n := range []int{1, 100} {
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := s.managedSnapshot(context.Background()); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}
	if st.gets != 1 {
		t.Fatalf("GETs=%d", st.gets)
	}
	w.set(2, true)
	if _, err := s.managedSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st.gets != 2 {
		t.Fatalf("GETs=%d", st.gets)
	}
	if err := s.refreshManagedConfig(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if st.gets != 2 {
		t.Fatal("older generation reread")
	}
	snap, _ := s.managedSnapshot(context.Background())
	snap.Config.Regions["eu-west-1"].Subnets[0] = "changed"
	snap.Config.Regions["eu-west-1"].Sizes["large"] = "changed"
	snap, _ = s.managedSnapshot(context.Background())
	resolved, err := resolveManagedConfig(snap, "eu-west-1", "large", 1)
	if err != nil || resolved.Launch.Subnet != "subnet-b" || resolved.Generation != 2 || resolved.Launch.InstanceType != "m7g.large" || snap.Config.AccountLimit != 10 {
		t.Fatalf("%+v %v", resolved, err)
	}
	resolved.Launch.SecurityGroups[0] = "changed"
	if snap.Config.Regions["eu-west-1"].SecurityGroups[0] != "sg" {
		t.Fatal("aliased launch")
	}
}
func TestManagedConfigUnavailable(t *testing.T) {
	s, st, w := managedFixture(t)
	snap, err := s.managedSnapshot(context.Background())
	if err != nil || snap.Config.Enabled || snap.Config.Ceiling != 0 {
		t.Fatalf("absent: %+v %v", snap, err)
	}
	putManagedTest(t, st, validManagedConfig())
	w.set(2, true)
	if _, err = s.managedSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	st.fail = true
	w.set(3, true)
	if _, err = s.managedSnapshot(context.Background()); err == nil {
		t.Fatal("failed refresh authorized")
	}
	before := st.gets
	if _, err = s.managedSnapshot(context.Background()); err == nil || st.gets != before {
		t.Fatal("invalid generation retried or authorized")
	}
	st.fail = false
	w.set(4, false)
	if _, err = s.managedSnapshot(context.Background()); err == nil {
		t.Fatal("unusable watch authorized")
	}
	_, etag, _ := st.Get(context.Background(), managedConfigKey)
	st.Put(context.Background(), managedConfigKey, []byte(`{"enabled":true,"unknown":1}`), etag)
	w.set(4, true)
	if _, err = s.managedSnapshot(context.Background()); err == nil {
		t.Fatal("corrupt config authorized")
	}
}

// Block the first GET after capturing its bytes to exercise invalidation
// during I/O, rather than relying on goroutine scheduling to create the race.
type managedBlockedStore struct {
	release.Store
	entered, resume chan struct{}
	once            sync.Once
}

func (st *managedBlockedStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	b, e, err := st.Store.Get(ctx, key)
	if key == managedConfigKey {
		st.once.Do(func() { close(st.entered); <-st.resume })
	}
	return b, e, err
}
func TestManagedConfigRefreshDuringRead(t *testing.T) {
	s, st, w := managedFixture(t)
	putManagedTest(t, st, validManagedConfig())
	st.gets = 0
	blocked := &managedBlockedStore{Store: st, entered: make(chan struct{}), resume: make(chan struct{})}
	s.cfg.Releases = blocked
	done := make(chan managedConfigSnapshot, 1)
	go func() {
		snap, err := s.managedSnapshot(context.Background())
		if err != nil {
			t.Error(err)
		}
		done <- snap
	}()
	<-blocked.entered
	c := validManagedConfig()
	c.Ceiling = 3
	putManagedTest(t, st.Store, c)
	w.set(2, true)
	close(blocked.resume)
	snap := <-done
	if snap.Generation != 2 || snap.Config.Ceiling != 3 || st.gets != 2 {
		t.Fatalf("stale completion: %+v GETs %d", snap, st.gets)
	}
}
func TestManagedConfigRealWatch(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	store.EnableChangeIndex()
	watch := release.NewChangeWatch(store)
	s := &Server{cfg: Config{Releases: store, SystemOperators: []string{"operator@example.com"}}}
	if err := s.SetManagedConfigWatch(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.managedSnapshot(ctx); err == nil {
		t.Fatal("uninitialized watch authorized")
	}
	if _, err := watch.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	c := validManagedConfig()
	b, _ := json.Marshal(c)
	out := managedCall(s, "PUT", "operator@example.com", string(b), "")
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body)
	}
	// The writer bumped the index, but the shared watch has not polled yet.
	snap, err := s.managedSnapshot(ctx)
	if err != nil || !snap.Config.Enabled {
		t.Fatal("local write not visible", err)
	}
	if _, err := watch.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err = s.managedSnapshot(ctx)
	if err != nil || snap.Generation != 1 {
		t.Fatalf("%+v %v", snap, err)
	}
	// An unsupported index makes the next mutation's best-effort bump fail.
	_, etag, _ := store.Get(ctx, release.ChangeIndexKey)
	store.Put(ctx, release.ChangeIndexKey, []byte(`{"schema":999}`), etag)
	c.Ceiling = 4
	b, _ = json.Marshal(c)
	out = managedCall(s, "PUT", "operator@example.com", string(b), out.Header().Get("ETag"))
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body)
	}
	snap, err = s.managedSnapshot(ctx)
	if err != nil || snap.Config.Ceiling != 4 {
		t.Fatalf("failed bump hid write: %+v %v", snap, err)
	}
	if _, err := watch.Poll(ctx); err == nil {
		t.Fatal("bad index accepted")
	}
	if _, err := s.managedSnapshot(ctx); err == nil {
		t.Fatal("failed watch authorized")
	}
}

func TestManagedConfigGenerationRegression(t *testing.T) {
	s, st, w := managedFixture(t)
	putManagedTest(t, st, validManagedConfig())
	w.set(2, true)
	if _, err := s.managedSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.set(1, true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := s.managedSnapshot(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("regression did not refuse promptly: %v", err)
	}
}
