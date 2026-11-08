package host

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

// The disk rule's default line, 90 percent, is the cold-wake floor itself
// on any disk over 10 GiB (instancectl.DiskFloor), so on 2026-11-08 annie's
// alert and its refused wakes began together. The line now leaves room
// above the floor for two of the box's largest static trees: one being
// extracted while the previous is still kept.
func TestDiskAlertFracLeavesRoomForTwoStaticTrees(t *testing.T) {
	total := uint64(59 * gib)
	floor := instancectl.DiskFloor(total)
	tree := int64(26 * gib / 10)
	got := diskAlertFrac(0.90, total, tree)
	want := 1 - float64(floor+2*uint64(tree))/float64(total)
	if got != want {
		t.Fatalf("line = %v, want %v", got, want)
	}
	// annie at 02:31Z: 5.4 GiB free, already under the floor. The line
	// fires well before that: at 11 GiB free.
	if free := float64(total) * (1 - got) / float64(gib); free < 11 || free > 11.2 {
		t.Errorf("fires at %.1f GiB free, want about 11.1", free)
	}
	// A lower configured line stays.
	if got := diskAlertFrac(0.50, total, tree); got != 0.50 {
		t.Errorf("configured 0.50 became %v", got)
	}
	// On a small disk the 1 GiB floor is above 10 percent: the line moves
	// down to it, so the alert never comes after the refusals.
	if got, want := diskAlertFrac(0.90, 8*gib, 0), 1-float64(gib)/float64(8*gib); got != want {
		t.Errorf("8 GiB disk: line = %v, want %v", got, want)
	}
	// No reading of the disk's size leaves the configured line.
	if got := diskAlertFrac(0.90, 0, tree); got != 0.90 {
		t.Errorf("no total: line = %v", got)
	}
	// A disk that cannot hold the floor and two trees is always alerting.
	if got := diskAlertFrac(0.90, 10*gib, int64(5*gib)); got != 0 {
		t.Errorf("tiny disk: line = %v, want 0", got)
	}
}

// Through alertTick: annie's 2026-11-08 reading an hour before the
// refusals, 82 percent used with 2.6 GiB apt trees, fires the disk rule;
// with no static trees it does not.
func TestAlertTickFiresDiskBeforeTheColdWakeFloor(t *testing.T) {
	ctx := context.Background()
	used := 0.82
	at := time.Date(2026, 11, 8, 1, 30, 0, 0, time.UTC)
	latest := metrics.Sample{At: at, Host: metrics.HostSample{DiskFrac: &used}}
	for _, c := range []struct {
		tree int64
		want bool
	}{{int64(26 * gib / 10), true}, {0, false}} {
		s := release.NewDirStore(t.TempDir())
		st := &metrics.AlertState{V: 1, Box: "annie", Rules: map[string]metrics.RuleState{}}
		extra := alertReadings{diskTotal: 59 * gib, staticTree: c.tree}
		if err := alertTick(ctx, s, "annie", metrics.DefaultRules(), st, latest, extra, filepath.Join(t.TempDir(), "alerts.json"), nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got := st.Rules["disk"].Firing; got != c.want {
			t.Errorf("static tree %d bytes: disk firing = %v, want %v", c.tree, got, c.want)
		}
	}
}
