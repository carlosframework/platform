package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func putLiveEdges(t *testing.T, s release.Store, box, placement, aws string) {
	t.Helper()
	body := fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.10","region":%q,"placement":%q,"hosts":{}}`, box, aws, placement)
	if _, err := s.Put(context.Background(), edgesfile.Key(box), []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

// liveBucket is one named bucket for statusLiveWith: a directory store that
// records every prefix it is asked to list.
type liveBucket struct {
	release.Store
	mu    sync.Mutex
	lists []string
}

func (b *liveBucket) List(ctx context.Context, prefix string) ([]string, error) {
	b.mu.Lock()
	b.lists = append(b.lists, prefix)
	b.mu.Unlock()
	return b.Store.List(ctx, prefix)
}

func (b *liveBucket) listedEdges() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.lists {
		if strings.HasPrefix(p, edgesfile.Prefix) {
			return true
		}
	}
	return false
}

// TestStatusLiveWiring: Review Focus 4, labels R2-2 and Astra plan findings
// 5 and 14, through statusLiveWith, where the stores are chosen: one bucket
// for both, the status and deployment stores apart, no deployment store, and
// a deployment store holding an edges file that will not parse.
func TestStatusLiveWiring(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	bucket := func(withBox bool, edges ...string) *liveBucket {
		b := &liveBucket{Store: release.NewDirStore(t.TempDir())}
		if withBox {
			if err := status.WriteBox(ctx, b, status.Box{Label: "uk-box", Region: "London-ish", GeneratedAt: now, Metrics: &status.BoxMetrics{}}); err != nil {
				t.Fatal(err)
			}
		}
		for _, e := range edges {
			switch e {
			case "uk":
				putLiveEdges(t, b, "uk-box", "uk", "eu-west-2")
			case "bad":
				if _, err := b.Put(ctx, edgesfile.Key("bad-box"), []byte("{not json"), ""); err != nil {
					t.Fatal(err)
				}
			}
		}
		return b
	}
	run := func(env map[string]string, buckets map[string]*liveBucket) string {
		t.Helper()
		var out bytes.Buffer
		open := func(_ context.Context, name string) (release.Store, error) {
			if b, ok := buckets[name]; ok {
				return b, nil
			}
			return nil, fmt.Errorf("no bucket %q in this test", name)
		}
		if err := statusLiveWith(&out, func(k string) string { return env[k] }, open); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	const warn = "region names could not be read"

	one := bucket(true, "uk")
	if out := run(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "one"}, map[string]*liveBucket{"one": one}); !strings.Contains(out, "London (uk)") ||
		strings.Contains(out, warn) || !one.listedEdges() {
		t.Fatalf("one bucket for both:\n%s", out)
	}

	st, dep := bucket(true), bucket(false, "uk")
	if out := run(map[string]string{"CARLOS_STATUS_BUCKET": "st", "CARLOS_DEPLOYMENT_BUCKET": "dep"},
		map[string]*liveBucket{"st": st, "dep": dep}); !strings.Contains(out, "London (uk)") || st.listedEdges() || !dep.listedEdges() {
		t.Fatalf("stores apart: edges must come from the deployment store alone:\n%s", out)
	}

	only := bucket(true, "uk") // edges here are the status store's, not a deployment store's
	if out := run(map[string]string{"CARLOS_STATUS_BUCKET": "only"}, map[string]*liveBucket{"only": only}); !strings.Contains(out, "London-ish") ||
		strings.Count(out, warn) != 1 || only.listedEdges() {
		t.Fatalf("no deployment store:\n%s", out)
	}

	bad := bucket(true, "uk", "bad")
	if out := run(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "bad"}, map[string]*liveBucket{"bad": bad}); !strings.Contains(out, "London-ish") ||
		strings.Contains(out, "London (uk)") || strings.Count(out, warn) != 1 {
		t.Fatalf("an incomplete edges read is not read:\n%s", out)
	}

	// printLiveBoxes, as every existing test calls it: no places, no line.
	var b bytes.Buffer
	printLiveBoxes(&b, []status.Box{{GeneratedAt: now, Label: "uk-box", Region: "London-ish", Metrics: &status.BoxMetrics{}}}, now)
	if strings.Contains(b.String(), warn) || !strings.Contains(b.String(), "London-ish") {
		t.Fatalf("printLiveBoxes changed:\n%s", b.String())
	}
}
