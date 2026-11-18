package host

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/release"
)

func TestHousekeeperGroupMode(t *testing.T) {
	for _, tt := range []struct {
		name, reference, bucket, dir, hostname string
		want                                   housekeeperMode
	}{
		{"group with bucket", "group", "deployment", "", "fixed-looking", housekeeperNever},
		{"group with directory", "group", "", "deployment", "", housekeeperNever},
		{"group without store", "group", "", "", "", housekeeperNever},
		{"trimmed group marker", " group ", "deployment", "", "", housekeeperNever},
		{"fixed with group-looking hostname", "", "deployment", "", "g-0123456789abcdef0123", housekeeperElect},
	} {
		t.Run(tt.name, func(t *testing.T) {
			hk := newHousekeeper(envFunc(map[string]string{
				"CARLOS_BOX_REFERENCE": tt.reference, "CARLOS_DEPLOYMENT_BUCKET": tt.bucket,
				"CARLOS_DEPLOYMENT_DIR": tt.dir, "HOSTNAME": tt.hostname,
			}), acquireDeploymentLease)
			if hk.mode != tt.want {
				t.Errorf("mode = %v, want %v", hk.mode, tt.want)
			}
		})
	}
}

// The test serves the real lease client through a directory store. Only
// S3 is replaced. Mode selection, acquisition, release and duty gates run.
func housekeeperDirEndpoint(t *testing.T) (*release.DirStore, *atomic.Int64) {
	t.Helper()
	store := release.NewDirStore(t.TempDir())
	writes := &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/deployment/")
		var body []byte
		var etag string
		var err error
		switch r.Method {
		case http.MethodGet:
			body, etag, err = store.Get(r.Context(), key)
		case http.MethodPut:
			writes.Add(1)
			body, err = io.ReadAll(r.Body)
			if err == nil {
				etag, err = store.Put(r.Context(), key, body, strings.Trim(r.Header.Get("If-Match"), `"`))
			}
			body = nil
		case http.MethodDelete:
			err = store.DeleteIfMatch(r.Context(), key, strings.Trim(r.Header.Get("If-Match"), `"`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if err != nil {
			status, code := http.StatusInternalServerError, "InternalError"
			if errors.Is(err, os.ErrNotExist) {
				status, code = http.StatusNotFound, "NoSuchKey"
			} else if errors.Is(err, release.ErrCASConflict) {
				status, code = http.StatusPreconditionFailed, "PreconditionFailed"
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "<Error><Code>"+code+"</Code></Error>")
			return
		}
		if etag != "" {
			w.Header().Set("ETag", `"`+etag+`"`)
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	for key, value := range map[string]string{
		"CARLOS_S3_ENDPOINT": srv.URL, "CARLOS_DEPLOYMENT_BUCKET": "deployment",
		"CARLOS_DEPLOYMENT_DIR": "", "CARLOS_FLEET": "",
		"AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test", "AWS_SESSION_TOKEN": "",
		"AWS_PROFILE": "", "AWS_CONFIG_FILE": "/nonexistent", "AWS_SHARED_CREDENTIALS_FILE": "/nonexistent",
		"AWS_EC2_METADATA_DISABLED": "true", "AWS_REGION": "us-east-1",
	} {
		t.Setenv(key, value)
	}
	return store, writes
}

func TestHousekeeperGroupNeverWritesLease(t *testing.T) {
	store, writes := housekeeperDirEndpoint(t)
	t.Setenv("CARLOS_BOX_REFERENCE", "group")
	buf := captureLogBuffer(t)
	hk := newHousekeeper(os.Getenv, acquireDeploymentLease)
	old := theHousekeeper.Swap(hk)
	t.Cleanup(func() { theHousekeeper.Store(old) })
	// Run to completion so a missing exclusion has time to acquire and
	// release a real lease. Counting PUTs also catches a lock that was deleted.
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	hk.run(ctx)
	if n := writes.Load(); n != 0 {
		t.Errorf("group member wrote %d lease requests, want none", n)
	}
	if housekeeperContends() || housekeeperHeld() {
		t.Error("group member contends or holds the issuer lease")
	}
	if ctx, held := housekeeperGate(); held || ctx != nil {
		t.Errorf("issuer gate = (%v, %v), want (nil, false)", ctx, held)
	}
	runHousekeeperDuties(housekeeperGate, housekeeperDuty{"mesh key mint", func(ctx context.Context) error {
		return edge.MintMeshKey(ctx, store)
	}})
	for _, key := range []string{"control/housekeeper-lease/lock.json", "control/edge-mesh-key"} {
		if _, _, err := store.Get(t.Context(), key); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("group member created %s: %v", key, err)
		}
	}
	const line = "agent: housekeeper: never (group member: deployment-wide duties stay on fixed boxes)"
	if n := strings.Count(buf.String(), line); n != 1 {
		t.Errorf("startup reason logged %d times, want once; log: %s", n, buf.String())
	}
}

func TestHousekeeperFixedBoxWritesLease(t *testing.T) {
	store, writes := housekeeperDirEndpoint(t)
	t.Setenv("CARLOS_BOX_REFERENCE", "")
	old := theHousekeeper.Load()
	t.Cleanup(func() { theHousekeeper.Store(old) })
	stop := startHousekeeper()
	t.Cleanup(stop)
	waitFor(t, "fixed box to hold the lease", housekeeperHeld)
	if !housekeeperContends() {
		t.Fatal("fixed box does not contend")
	}
	if _, _, err := store.Get(t.Context(), "control/housekeeper-lease/lock.json"); err != nil {
		t.Fatalf("fixed box did not write the lease: %v", err)
	}
	if n := writes.Load(); n != 1 {
		t.Fatalf("fixed box wrote %d lease requests, want one acquisition", n)
	}
	runHousekeeperDuties(housekeeperGate, housekeeperDuty{"mesh key mint", func(ctx context.Context) error {
		return edge.MintMeshKey(ctx, store)
	}})
	if _, _, err := store.Get(t.Context(), "control/edge-mesh-key"); err != nil {
		t.Fatalf("fixed holder did not mint the mesh key: %v", err)
	}
	stop()
	if _, _, err := store.Get(t.Context(), "control/housekeeper-lease/lock.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixed box did not release the lease: %v", err)
	}
}
