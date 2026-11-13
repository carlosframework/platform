package host

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// factsWorker is a capable worker over its own <opt>, with names in
// <opt>/live as dangling links (the probe reads names and follows nothing).
func factsWorker(t *testing.T, names ...string) *movesWorker {
	t.Helper()
	opt := t.TempDir()
	for _, n := range names {
		link := release.LiveLink(opt, n)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(opt, "versions", "gone", n), link); err != nil {
			t.Fatal(err)
		}
	}
	return newMovesWorker(moveCfg{OfflineCapable: true, Offline: &offlineView{}, OptDir: opt})
}

// The facts are the unrouted hostnames in <opt>/live, sorted; a routed
// host, a name that is not a hostname, a box that cannot take part and a
// root-run agent report none (#339, Astra round 1, P1-1: never read as
// root, before any filesystem access).
func TestOfflineMoveFactsReportsStaleLiveLinks(t *testing.T) {
	w := factsWorker(t, "b.example.com", "a.example.com", "served.example.com", ".tmp-x")
	routes := []registry.Route{{Host: "served.example.com", Kind: "instance"}}
	f := w.offlineMoveFacts(routes, 1000)
	if f == nil || !slices.Equal(f.StaleLiveLinks, []string{"a.example.com", "b.example.com"}) || f.StaleLiveLinksOverflow {
		t.Fatalf("facts %+v", f)
	}
	// Under root the probe reports nothing, the links there or not: it
	// returns before it touches the disk.
	if f := w.offlineMoveFacts(routes, 0); f != nil {
		t.Fatalf("a root-run agent reported %+v", f)
	}
	notDir := filepath.Join(t.TempDir(), "file")
	writeFile(t, notDir, "x")
	w.cfg.OptDir = notDir
	if f := w.offlineMoveFacts(nil, 1000); f != nil {
		t.Fatalf("a failed listing reported %+v", f)
	}
	w.cfg.OptDir = filepath.Join(t.TempDir(), "absent")
	if f := w.offlineMoveFacts(nil, 1000); f == nil || len(f.StaleLiveLinks) != 0 {
		t.Fatalf("no live directory: %+v", f)
	}
	if f := newMovesWorker(moveCfg{OptDir: w.cfg.OptDir}).offlineMoveFacts(nil, 1000); f != nil {
		t.Fatalf("a box that cannot take part reported %+v", f)
	}
	var nilWorker *movesWorker
	if f := nilWorker.offlineMoveFacts(nil, 1000); f != nil {
		t.Fatalf("no worker reported %+v", f)
	}
}

// Astra round 1, P1-3: whatever a box holds, the report stays bounded in
// names, bytes and the names read, says it is partial, and the heartbeat
// still reads back whole through WriteBox and LoadBoxesComplete.
func TestOfflineMoveFactsAreBounded(t *testing.T) {
	long := strings.Repeat("a", 60)
	for _, c := range []struct {
		name  string
		names []string
		max   int // the most names the report may carry
	}{
		{"names", hostNames(300, "h%03d.example.com"), status.MaxStaleLiveLinks},
		{"bytes", hostNames(150, long+"%03d.example.com"), status.MaxStaleLiveLinkBytes / (len(long) + 15)},
		// Every name but two is routed, so only the scan bound can say
		// the box holds more than it read.
		{"scan", hostNames(offlineLiveScanMax+1, "s%05d.example.com"), 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := factsWorker(t, c.names...)
			var routes []registry.Route
			if c.name == "scan" {
				for _, h := range c.names[2:] {
					routes = append(routes, registry.Route{Host: h, Kind: "instance"})
				}
			}
			f := w.offlineMoveFacts(routes, 1000)
			size := 0
			for _, n := range f.StaleLiveLinks {
				size += len(n)
			}
			if !f.StaleLiveLinksOverflow || len(f.StaleLiveLinks) > c.max || len(f.StaleLiveLinks) == 0 || size > status.MaxStaleLiveLinkBytes || !slices.IsSorted(f.StaleLiveLinks) {
				t.Fatalf("%d names (%d bytes), overflow %v", len(f.StaleLiveLinks), size, f.StaleLiveLinksOverflow)
			}
			s := release.NewDirStore(t.TempDir())
			box := status.CollectBox(nil, status.Probes{OfflineMove: f}, time.Now())
			box.Label = "uk-box"
			if err := status.WriteBox(context.Background(), s, box); err != nil {
				t.Fatal(err)
			}
			boxes, complete, err := status.LoadBoxesComplete(context.Background(), s)
			if err != nil || !complete || len(boxes) != 1 || boxes[0].Metrics == nil || boxes[0].Metrics.OfflineMove == nil ||
				!boxes[0].Metrics.OfflineMove.StaleLiveLinksOverflow || len(boxes[0].Metrics.OfflineMove.StaleLiveLinks) != len(f.StaleLiveLinks) {
				t.Fatalf("read back: complete %v, err %v, boxes %d", complete, err, len(boxes))
			}
		})
	}
}

func hostNames(n int, format string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(format, i)
	}
	return out
}
