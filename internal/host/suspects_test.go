package host

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func withSuspectMetricBackend(t *testing.T, check func(*testing.T, *activator.ExecBackend, time.Time)) {
	t.Helper()
	const host = "shop.example.com"
	var body atomic.Pointer[[]byte]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		if r.Method != http.MethodGet || r.URL.Path != "/locks/"+activator.HibernatePrefix("", host)+"/lock.json" {
			t.Errorf("unexpected lease request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected lease request", http.StatusBadRequest)
			return
		}
		w.Header().Set("ETag", `"held-by-b"`)
		_, _ = w.Write(*body.Load())
	}))
	t.Cleanup(srv.Close)
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "test-key", "AWS_SECRET_ACCESS_KEY": "test-secret", "AWS_SESSION_TOKEN": "", "AWS_PROFILE": "",
		"AWS_EC2_METADATA_DISABLED": "true", "AWS_CONFIG_FILE": "/nonexistent", "AWS_SHARED_CREDENTIALS_FILE": "/nonexistent",
		"CARLOS_S3_ENDPOINT": srv.URL,
	} {
		t.Setenv(k, v)
	}
	t.Cleanup(lease.ProcessStateForTest())
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		expiresAt := time.Now().Add(-time.Minute)
		payload, err := json.Marshal(hafresh.Lock{Generation: 9, Owner: "box/v1;ref=b;iid=i-b;pid=7;ha=1", ExpiresAt: expiresAt})
		if err != nil {
			t.Fatal(err)
		}
		body.Store(&payload)
		proofs := 0
		b := &activator.ExecBackend{ServedPools: testSharedPoolEvidence,
			Cfg:     activator.Config{Bucket: "locks", Region: "eu-west-1"},
			DataDir: filepath.Join(root, "data"), RunDirOverride: filepath.Join(root, "run"),
			Control: instancectl.NewClient(filepath.Join(root, "unused-control.sock")),
			OwnerTerminated: func(_ context.Context, iid string) (bool, error) {
				if iid != "i-b" {
					t.Fatalf("termination proof for %q, want i-b", iid)
				}
				proofs++
				return false, nil
			},
		}
		rt := registry.Route{Host: host, Kind: "instance", HA: true, Provisioned: true, Hibernate: true,
			DBPath: provision.NestedDBPath(b.DataDir, host),
			Socket: filepath.Join(b.RunDirOverride, "instances", provision.InstanceID(host), "app.sock")}
		refuse := func() {
			t.Helper()
			if held, err := b.Acquire(t.Context(), rt); held != nil || err == nil || !strings.Contains(err.Error(), hafresh.ReasonOtherExpired) {
				t.Fatalf("expected expired-holder refusal, got lease=%v err=%v", held, err)
			}
		}
		refuse()
		time.Sleep(9 * time.Minute)
		refuse()
		if proofs != 2 {
			t.Fatalf("termination proof calls=%d, want 2", proofs)
		}
		check(t, b, time.Now())
	})
}

func TestSuspectsFrom(t *testing.T) {
	withSuspectMetricBackend(t, func(t *testing.T, b *activator.ExecBackend, now time.Time) {
		var p atomic.Pointer[activator.ExecBackend]
		count := suspectsFrom(&p)
		if got := count(now); got != 0 {
			t.Fatalf("nil backend: count=%d, want 0", got)
		}
		p.Store(b)
		if got := count(now); got != 1 {
			t.Fatalf("sustained refusal: count=%d, want 1", got)
		}
		if got := count(now.Add(-time.Nanosecond)); got != 0 {
			t.Fatalf("before ten minutes: count=%d, want 0", got)
		}
		if got := count(now.Add(5 * time.Minute)); got != 0 {
			t.Fatalf("stale refusal: count=%d, want 0", got)
		}
		p.Store(&activator.ExecBackend{ServedPools: testSharedPoolEvidence})
		if got := count(now); got != 0 {
			t.Fatalf("replacement backend: count=%d, want 0", got)
		}
		p.Store(nil)
		if got := count(now); got != 0 {
			t.Fatalf("cleared backend: count=%d, want 0", got)
		}
	})
}

func TestGroupMetricSuspectWiring(t *testing.T) {
	previous := processSuspectHolders.Swap(nil)
	t.Cleanup(func() { processSuspectHolders.Store(previous) })
	withSuspectMetricBackend(t, func(t *testing.T, b *activator.ExecBackend, now time.Time) {
		env := map[string]string{"CARLOS_GROUP_ADMISSION": "1", "CARLOS_DEPLOYMENT_BUCKET": "dev-platform"}
		construct := func(a *fixedAdmission) *admissionMetrics {
			return admissionMetricsFromEnv(func(k string) string { return env[k] }, a,
				func(string, string) (roleRegionConfig, error) { return roleRegionConfig{RegionCode: "ie"}, nil },
				func(context.Context) (time.Duration, error) { return 0, nil })
		}
		m := construct(&fixedAdmission{group: true, launch: &groupadmission.Launch{Group: "carlos-dev-ie-group"}})
		if m == nil || m.suspects == nil {
			t.Fatal("group admission metrics have no suspect-holder callback")
		}
		for _, step := range []struct {
			backend *activator.ExecBackend
			want    int
		}{{nil, 0}, {b, 1}, {nil, 0}} {
			processSuspectHolders.Store(step.backend)
			o, err := m.observe(t.Context(), now)
			if err != nil || o.SuspectHolderHosts != step.want {
				t.Fatalf("process backend=%p: count=%d, want %d; err=%v", step.backend, o.SuspectHolderHosts, step.want, err)
			}
		}
		if fixed := construct(&fixedAdmission{}); fixed == nil || fixed.suspects != nil {
			t.Fatal("fixed-box admission metrics gained a suspect-holder callback")
		}
	})
}
