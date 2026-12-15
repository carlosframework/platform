package host

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// TestSavedCopyLoopFillsTheProbe runs the loop the agent starts against a
// bucket that holds a copy of one instance and none of the other, and reads
// the result where the status tick does.
func TestSavedCopyLoopFillsTheProbe(t *testing.T) {
	const saved, unsaved = "saved.example.com", "unsaved.example.com"
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("list-type") != "2" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, "<Error><Code>NoSuchKey</Code></Error>")
			return
		}
		prefix, body := r.URL.Query().Get("prefix"), ""
		if strings.Contains(prefix, "/"+saved+"/") {
			body = "<Contents><Key>" + strings.TrimSuffix(prefix, "/") + "/0000000000000001-0000000000000001.ltx</Key><LastModified>2026-12-14T09:00:00.000Z</LastModified><Size>1</Size></Contents>"
		}
		fmt.Fprintf(w, "<ListBucketResult><IsTruncated>false</IsTruncated>%s</ListBucketResult>", body)
	}))
	defer bucket.Close()
	t.Setenv("CARLOS_S3_ENDPOINT", bucket.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	created := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	hosts := []string{saved, unsaved}
	for i := range 250 { // more than one sweep asks about
		hosts = append(hosts, fmt.Sprintf("more-%03d.example.com", i))
	}
	var mu sync.Mutex
	asked := map[string]bool{}
	for _, host := range hosts {
		if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", App: "app", Account: "acct", Region: registry.PlacementTarget("pi"),
			Status: "ready", Hibernate: true, DBPath: filepath.Join(t.TempDir(), "db")}); err != nil {
			t.Fatal(err)
		}
	}
	svc := activator.New(activator.Config{Bucket: "test-bucket", Prefix: "hib", Region: "us-east-1", Idle: time.Hour}, nil, reg)
	svc.Fleet = activator.FleetWake{Mode: activator.FleetWakeCheck, Fleet: "pi", Label: "box-a",
		Record: func(_ context.Context, rt registry.Route) (*provision.Record, error) {
			mu.Lock()
			asked[rt.Host] = true
			mu.Unlock()
			return &provision.Record{Host: rt.Host, CreatedAt: created}, nil
		}}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	done := make(chan struct{})
	rounds := make(chan struct{})
	go func() {
		defer close(done)
		savedCopyLoop(ctx, func() ([]registry.Route, error) {
			select {
			case rounds <- struct{}{}:
			case <-ctx.Done():
			}
			return reg.List()
		}, svc, time.Millisecond)
	}()
	// The second round starts only once the first pass has finished, and
	// that has asked about every instance: a restarted box's first report
	// must not leave any out.
	for range 2 {
		select {
		case <-rounds:
		case <-ctx.Done():
			t.Fatal("the loop did not run")
		}
	}
	mu.Lock()
	if len(asked) != len(hosts) {
		t.Errorf("the first pass asked about %d of %d instances", len(asked), len(hosts))
	}
	mu.Unlock()
	cancel()
	<-done

	var p status.Probes
	savedCopyProbe(&p, svc)
	if c, ok := p.SavedCopies[saved]; !ok || len(p.SavedCopies) != 1 || !c.CreatedAt.Equal(created) || c.CheckedAt.IsZero() {
		t.Fatalf("saved copies = %+v, want %s alone, of the record created %s", p.SavedCopies, saved, created)
	}
	if p.ReplicaStore == "" {
		t.Fatal("the report does not say which storage it looked in")
	}

	p = status.Probes{}
	savedCopyProbe(&p, nil)
	if p.SavedCopies != nil || p.StartRefusals != nil || p.ReplicaStore != "" {
		t.Fatalf("a box with no activator reports %+v", p)
	}

	// The first pass does not wait for the first tick.
	ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	listed := make(chan struct{})
	go savedCopyLoop(ctx, func() ([]registry.Route, error) { close(listed); return nil, nil }, svc, time.Hour)
	select {
	case <-listed:
	case <-ctx.Done():
		t.Fatal("the first pass waits for a tick")
	}
}
