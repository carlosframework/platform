package edge_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func backhaulHeldService(t *testing.T, holder string) (*activator.Service, registry.Route, string, func(string) *activator.Service) {
	t.Helper()
	fx := locktest.NewLockFixture(t)
	t.Cleanup(lease.ProcessStateForTest())
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	self := hafresh.Self{Ref: "annie", IID: "i-a", Account: "111122223333", Region: "eu-west-1"}
	lease.SetSelf(self)
	body, _ := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(time.Hour), Owner: hafresh.OwnerFor(hafresh.Self{Ref: holder, IID: "i-b"}, 7, true)})
	fx.PutLock(activator.HibernatePrefix("", edge.HAForwardHost), body)
	bucket := t.TempDir()
	store := release.NewDirStore(bucket)
	rec := provision.Record{Schema: 1, Host: edge.HAForwardHost, Slug: "ha", App: "shop", Account: release.OpsAccount, Channel: "stable", Region: "eu", Pool: "ha", HA: true}
	if err := provision.PutManifest(t.Context(), store, rec.Account, rec.App, provision.Manifest{Schema: 1, App: rec.App, Domain: "forward.test"}); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateRecord(t.Context(), store, rec); err != nil {
		t.Fatal(err)
	}
	view := provision.NewRecordView(store, release.NewChangeWatch(store))
	if err := view.Rebuild(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg := activator.Config{Bucket: fx.Bucket, Region: "eu-west-1", Self: func() hafresh.Self { return self }, Record: func(ctx context.Context, rt registry.Route) (activator.RecordFacts, error) {
		rec, err := provision.GetRecord(ctx, view.Snapshot().Store(store), rt.Account, rt.App, rt.Host)
		if err != nil {
			return activator.RecordFacts{}, err
		}
		return activator.RecordFactsOf(*rec)
	}}
	root := t.TempDir()
	b := &activator.ExecBackend{Cfg: cfg, DataDir: filepath.Join(root, "data"), RunDirOverride: filepath.Join(root, "run"), Control: instancectl.NewClient(filepath.Join(root, "control.sock")), ServedPools: (provision.ReconcileConfig{Pools: []string{"ha"}}).ServedPools}
	rt := registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Pool: rec.Pool, Region: rec.Region, Kind: "instance", Status: "ready", HA: true, Provisioned: true, Hibernate: true, DBPath: provision.NestedDBPath(b.DataDir, rec.Host), Socket: filepath.Join(b.RunDirOverride, "instances", provision.InstanceID(rec.Host), "app.sock")}
	svc := activator.New(cfg, b, nil)
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	return svc, rt, bucket, func(owner string) *activator.Service {
		other := cfg
		other.Prefix = "second"
		body, _ := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(time.Hour), Owner: hafresh.OwnerFor(hafresh.Self{Ref: owner, IID: "i-c"}, 7, true)})
		fx.PutLock(activator.HibernatePrefix(other.Prefix, edge.HAForwardHost), body)
		backend := &activator.ExecBackend{Cfg: other, DataDir: b.DataDir, RunDirOverride: b.RunDirOverride, Control: b.Control, ServedPools: b.ServedPools}
		next := activator.New(other, backend, nil)
		t.Cleanup(func() { next.Shutdown(context.Background()) })
		return next
	}
}

func TestBackhaulFollowsHolderOnce(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		http2        bool
	}{
		{"http1 GET", "GET", false},
		{"http2 GET", "GET", true},
		{"http2 HEAD", "HEAD", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			if tc.http2 {
				s.UseHTTP2(t)
			}
			status, headers, body := s.Request(t, tc.method, "/", "")
			wantBody := "holder|" + rt.Host + "|/"
			if tc.method == "HEAD" {
				wantBody = ""
			}
			if status != 200 || body != wantBody || headers.Get("Retry-After") != "" {
				t.Fatalf("%s: %d %v %q; want holder's 200", tc.method, status, headers, body)
			}
			if a, b := s.Counts(); a != 1 || b != 1 {
				t.Fatalf("calls=%d/%d, want 1/1", a, b)
			}
			status, _, body = s.Request(t, "POST", "/", "once")
			if status != 200 || !strings.HasPrefix(body, "holder|") {
				t.Fatalf("remembered POST: %d %q", status, body)
			}
			if a, b := s.Counts(); a != 1 || b != 2 {
				t.Fatalf("calls=%d/%d, want 1/2", a, b)
			}
		})
	}
}

func TestBackhaulHolderKeepsMemoryOnClientHangup(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	if status, _, body := s.Request(t, "GET", "/", ""); status != 200 {
		t.Fatalf("warm: %d %q", status, body)
	}
	s.CancelHeldRequest(t)
	if status, _, body := s.Request(t, "POST", "/", "once"); status != 200 {
		t.Fatalf("remembered POST after hangup: %d %q", status, body)
	}
	if a, b := s.Counts(); a != 1 || b != 3 {
		t.Fatalf("calls=%d/%d, want 1/3; client hangup discarded the holder", a, b)
	}
}

func TestBackhaulHolderReplaySafety(t *testing.T) {
	for _, tc := range []struct {
		method, body string
		status       int
	}{
		{"HEAD", "", 200}, {"POST", "once", 503}, {"GET", "body", 503}, {"HEAD", "body", 503}, {"PUT", "", 503},
	} {
		t.Run(tc.method+tc.body, func(t *testing.T) {
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			status, _, body := s.Request(t, tc.method, "/", tc.body)
			if status != tc.status {
				t.Fatalf("first request: %d %q, want %d", status, body, tc.status)
			}
			wantHolder := int64(0)
			if tc.status == 200 {
				wantHolder = 1
			}
			if a, b := s.Counts(); a != 1 || b != wantHolder {
				t.Fatalf("calls=%d/%d", a, b)
			}
			status, _, body = s.Request(t, "POST", "/", "once")
			if status != 200 || !strings.HasPrefix(body, "holder|") {
				t.Fatalf("next POST: %d %q", status, body)
			}
			if a, b := s.Counts(); a != 1 || b != wantHolder+1 {
				t.Fatalf("remembered calls=%d/%d", a, b)
			}
		})
	}
}

func TestBackhaulHolderViewRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"region", "region", "us"}, {"placement", "placement", "elsewhere"}, {"null placement", "placement", nil},
		{"bucket", "data_bucket", "other"}, {"no bucket", "data_bucket", ""}, {"key", "secrets_key_fp", "other"},
		{"stale", "generation", time.Now().Add(-16 * time.Minute).Format(time.RFC3339)},
		{"future", "generation", time.Now().Add(2 * time.Minute).Format(time.RFC3339)},
		{"bad generation", "generation", false}, {"booting", "box_role", "booting"}, {"unadmitted", "admitted", false},
		{"drained", "drained", true}, {"no dial", "eip", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			s.HolderFile(t, tc.field, tc.value)
			status, headers, body := s.Request(t, "GET", "/", "")
			if status != 503 || headers.Get("X-Carlos-Holder") != "betty" || body != unreachableBody {
				t.Fatalf("refusal: %d %v %q", status, headers, body)
			}
			s.Request(t, "POST", "/", "once")
			if a, b := s.Counts(); a != 2 || b != 0 {
				t.Fatalf("calls=%d/%d; invalid holder was followed or remembered", a, b)
			}
		})
	}
	for _, ref := range []string{"", "unknown", "annie"} {
		t.Run("ref="+ref, func(t *testing.T) {
			svc, rt, bucket, _ := backhaulHeldService(t, ref)
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			status, headers, body := s.Request(t, "GET", "/", "")
			if status != 503 {
				t.Fatalf("refusal: %d %v %q", status, headers, body)
			}
			if ref == "" && headers.Get("X-Carlos-Holder") != "none" {
				t.Fatalf("missing none: %v", headers)
			}
			if a, b := s.Counts(); a != 1 || b != 0 {
				t.Fatalf("calls=%d/%d", a, b)
			}
		})
	}
}

func TestBackhaulHolderStopsAfterSecondAttempt(t *testing.T) {
	svc, rt, bucket, second := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	s.HolderActivator(t, second("annie"), rt)
	status, headers, body := s.Request(t, "GET", "/", "")
	if status != 503 || headers.Get("X-Carlos-Holder") != "annie" || headers.Get("Retry-After") != "1" || body != unreachableBody {
		t.Fatalf("second answer: %d %v %q", status, headers, body)
	}
	if a, b := s.Counts(); a != 1 || b != 1 {
		t.Fatalf("calls=%d/%d; want exactly two attempts", a, b)
	}
}

func TestBackhaulHolderDropsMemory(t *testing.T) {
	for _, mode := range []string{"none", "other", "left view", "stale", "expired", "dial failure", "tls failure"} {
		t.Run(mode, func(t *testing.T) {
			svc, rt, bucket, second := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			if status, _, body := s.Request(t, "GET", "/", ""); status != 200 {
				t.Fatalf("warm: %d %q", status, body)
			}
			switch mode {
			case "none":
				s.HolderActivator(t, second(""), rt)
			case "other":
				s.HolderActivator(t, second("unknown"), rt)
			case "left view":
				s.HolderFile(t, "region", "other")
			case "stale":
				s.HolderFile(t, "generation", time.Now().Add(-16*time.Minute).Format(time.RFC3339))
			case "expired":
				s.ExpireMemory()
			case "dial failure":
				s.HolderDown()
			case "tls failure":
				s.HolderTLSFailure()
			}
			status, _, body := s.Request(t, "POST", "/", "once")
			want := 503
			if status != want {
				t.Fatalf("failed holder: %d %q, want %d", status, body, want)
			}
			if mode == "expired" {
				status, _, body = s.Request(t, "POST", "/", "once")
				if status != 200 {
					t.Fatalf("relearned POST: %d %q", status, body)
				}
			} else {
				s.Request(t, "POST", "/", "once")
			}
			a, _ := s.Counts()
			expected := int64(2)
			if mode == "left view" || mode == "stale" || mode == "dial failure" || mode == "tls failure" {
				expected = 3
			}
			if a != expected {
				t.Fatalf("first box calls=%d, want %d after dropping memory", a, expected)
			}
		})
	}
}

func TestBackhaulAppHolderCannotSteer(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	s.FirstApp(t)
	for _, path := range []string{"/holder?ref=betty", "/trailer-holder?announced=1", "/trailer-holder"} {
		_, headers, _ := s.Request(t, "GET", path, "")
		if headers.Get("X-Carlos-Holder") != "" {
			t.Fatalf("app header escaped: %v", headers)
		}
	}
	s.Request(t, "POST", "/", "once")
	if a, b := s.Counts(); a != 4 || b != 0 {
		t.Fatalf("app steered calls=%d/%d", a, b)
	}
}

func TestBackhaulHolderUpgrade(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	s.Upgrade(t)
	if a, b := s.Counts(); a != 1 || b != 1 {
		t.Fatalf("upgrade calls=%d/%d", a, b)
	}
}

// Branch review r1, Astra B1.2: a holder answer that names a box arrives
// after this edge folded that box's drained publication (a backhaul whose
// 503 was delayed past the acknowledgement). It is neither followed nor
// remembered: the 503 is relayed, today's answer. A later publication
// that no longer says drained makes the box a holder again.
func TestBackhaulHolderAnswerAfterDrainedIsIgnored(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	s.SenderFoldsDrained("betty")
	for i := 0; i < 2; i++ {
		status, headers, body := s.Request(t, "GET", "/", "")
		if status != 503 || headers.Get("X-Carlos-Holder") != "betty" || body != unreachableBody {
			t.Fatalf("after drained: %d %v %q", status, headers, body)
		}
	}
	if a, b := s.Counts(); a != 2 || b != 0 {
		t.Fatalf("calls=%d/%d; the drained holder was followed or remembered", a, b)
	}
	s.SenderFoldsUndrained("betty")
	if status, _, body := s.Request(t, "GET", "/", ""); status != 200 || !strings.HasPrefix(body, "holder|") {
		t.Fatalf("after a later publication: %d %q", status, body)
	}
	if a, b := s.Counts(); a != 3 || b != 1 {
		t.Fatalf("calls=%d/%d; want the holder followed again", a, b)
	}
}
