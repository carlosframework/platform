package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

func TestReplicaRetirementRetriesConsoleUnreachable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		version string
	}{
		{"hub not found", http.StatusNotFound, ""},
		{"unmarked conflict", http.StatusConflict, ""},
		{"unmarked success", http.StatusOK, ""},
		{"proxy failure", http.StatusBadGateway, "test"},
		{"console unavailable", http.StatusServiceUnavailable, "test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			rec := provision.Record{Account: "bab", App: "shop", Host: "shop.example.com", Region: "fleet/pi", CreatedAt: time.Unix(1, 0), RecordSeq: 3, ReplicaAssignment: &replicas.Assignment{Revision: 3, Desired: 1, Boxes: []string{"b"}, Retiring: []string{"a"}}}
			inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Incarnation string `json:"incarnation"`
					Op          string `json:"op"`
					Revision    uint64 `json:"revision"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Incarnation != inc || body.Op != "retired" || body.Revision != 3 {
					t.Errorf("retirement payload: %+v, %v", body, err)
				}
				if r.Method != http.MethodPost || r.URL.Path != "/api/fleet/replicas/bab/shop/shop.example.com/coordinator" || r.Header.Get("Authorization") != "Bearer test-token" || r.Header.Get("Carlos-Tunnel-Name") != "pi/a" {
					t.Errorf("retirement request: %s %s, headers %v", r.Method, r.URL.Path, r.Header)
				}
				if calls.Add(1) == 1 {
					w.Header().Set("X-Carlos-Version", tc.version)
					w.WriteHeader(tc.status)
				} else {
					w.Header().Set("X-Carlos-Version", "test")
				}
				_, _ = w.Write([]byte(`{}`))
			}))
			defer server.Close()
			api := &replicaCoordinatorAPI{base: server.URL, fleet: "pi", box: "a", token: "test-token", client: server.Client()}
			var ackErr error
			worker := &replicaPlacementWorker{
				reg: testRegistry(t), box: "a",
				quiet: func(string) bool { return true },
				empty: func(registry.Route) error { return nil },
				retired: func(ctx context.Context, id replicas.Identity, revision uint64) error {
					ackErr = api.retired(ctx, id, revision)
					return ackErr
				},
			}
			worker.observe(rec)
			now := time.Now()
			worker.run(ctx, now)
			if !errors.Is(ackErr, replicas.ErrConsoleUnreachable) || errors.Is(ackErr, replicas.ErrFenced) {
				t.Fatalf("ACK error: %v", ackErr)
			}
			pending := worker.pending[rec.Host]
			if pending.done || !pending.retry.After(now) || calls.Load() != 1 {
				t.Fatalf("unreachable ACK settled or omitted retry: %+v, calls %d", pending, calls.Load())
			}
			worker.run(ctx, now)
			if calls.Load() != 1 {
				t.Fatal("ACK retried before backoff elapsed")
			}
			worker.run(ctx, pending.retry)
			if ackErr != nil || !worker.pending[rec.Host].done || calls.Load() != 2 {
				t.Fatalf("recovered console ACK did not settle: %v, calls %d", ackErr, calls.Load())
			}
			worker.run(ctx, now.Add(time.Minute))
			if calls.Load() != 2 {
				t.Fatal("completed retirement sent another ACK")
			}
		})
	}
}
