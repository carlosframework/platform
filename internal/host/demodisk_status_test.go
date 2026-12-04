package host

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/status"
)

func demoBoxEnv(on bool) func(string) string {
	return func(k string) string {
		if on && k == "CARLOS_DEMO_BOX" {
			return "1"
		}
		return ""
	}
}

// The status numbers are read only on a demo box: /data and /run by statfs,
// and the kept builds from root's retention record.
func TestDemoDiskProbeReadsDataRunAndTheRecord(t *testing.T) {
	rooms := map[string]*status.FilesystemRoom{
		dataDir(): {FreeBytes: 10, Bytes: 100, FreeInodes: 5, Inodes: 50},
		"/run":    {FreeBytes: 1, Bytes: 2, FreeInodes: 3, Inodes: 4},
	}
	room := func(dir string) (*status.FilesystemRoom, error) {
		if r, ok := rooms[dir]; ok {
			return r, nil
		}
		return nil, os.ErrNotExist
	}
	since := time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)
	builds := func() (*status.DemoBuilds, error) {
		return &status.DemoBuilds{Outputs: 2, OutputBytes: 64, Backlog: 1, BacklogSince: since}, nil
	}
	if p := demoDiskProbe(demoBoxEnv(false), room, builds); p != nil {
		t.Fatal("a box that is not a demo box has a demo disk probe")
	}
	got := demoDiskProbe(demoBoxEnv(true), room, builds)()
	if got == nil || *got.Data != *rooms[dataDir()] || *got.Run != *rooms["/run"] || got.Builds.Outputs != 2 || !got.Builds.BacklogSince.Equal(since) {
		t.Fatalf("probe = %+v", got)
	}
	// Each part that does not read is absent, never zero.
	none := demoDiskProbe(demoBoxEnv(true), func(string) (*status.FilesystemRoom, error) { return nil, os.ErrPermission },
		func() (*status.DemoBuilds, error) { return nil, os.ErrNotExist })()
	if none == nil || none.Data != nil || none.Run != nil || none.Builds != nil {
		t.Fatalf("unread parts = %+v", none)
	}
}

// The record root writes is what the agent reads back, field for field.
func TestDemoBuildsReadsRootsRecord(t *testing.T) {
	disk := &rollbackDisk{dir: t.TempDir()}
	since := time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)
	r := &demoRetention{box: retentionDemo, record: func() (rootstate.Store, error) { return disk, nil }, now: func() time.Time { return since }, logf: t.Logf}
	r.saveStatus(demoRetentionResult{outputs: 3, outputBytes: 96, backlog: 2, err: errors.New("lock")})
	got, err := readDemoBuilds(func() (rootstate.Store, error) { return disk, nil })
	if err != nil {
		t.Fatal(err)
	}
	want := status.DemoBuilds{Outputs: 3, OutputBytes: 96, At: since, Backlog: 2, BacklogSince: since}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("read %+v, want %+v", *got, want)
	}
	if _, err := readDemoBuilds(func() (rootstate.Store, error) { return &rollbackDisk{dir: t.TempDir()}, nil }); err == nil {
		t.Fatal("no record read as a record")
	}
}

// The disk alert's reading on a demo box is the highest use of blocks and
// inodes over /data and /run: inodes alone can carry it.
func TestDemoDiskFillIsTheHighestUse(t *testing.T) {
	d := &status.DemoDisk{
		Data: &status.FilesystemRoom{FreeBytes: 90, Bytes: 100, FreeInodes: 4, Inodes: 100},
		Run:  &status.FilesystemRoom{FreeBytes: 50, Bytes: 100, FreeInodes: 80, Inodes: 100},
	}
	if got := demoDiskFill(d); got == nil || math.Abs(got.frac-0.96) > 1e-9 || got.where != diskWhereDataInodes {
		t.Fatalf("fill = %+v, want the /data inodes' 0.96", got)
	}
	d.Run.FreeBytes = 1
	if got := demoDiskFill(d); got == nil || math.Abs(got.frac-0.99) > 1e-9 || got.where != diskWhereRun {
		t.Fatalf("fill = %+v, want /run bytes' 0.99", got)
	}
	d.Run.FreeBytes, d.Data.FreeBytes = 50, 0
	if got := demoDiskFill(d); got == nil || got.frac != 1 || got.where != diskWhereData {
		t.Fatalf("fill = %+v, want /data's blocks", got)
	}
	d.Data.FreeBytes, d.Run.FreeInodes = 90, 0
	if got := demoDiskFill(d); got == nil || got.frac != 1 || got.where != diskWhereRunInodes {
		t.Fatalf("fill = %+v, want /run's inodes", got)
	}
	if demoDiskFill(nil) != nil || demoDiskFill(&status.DemoDisk{Data: &status.FilesystemRoom{}}) != nil {
		t.Fatal("no reading made a fill")
	}
}

// The disk incident on a demo box fires on inodes alone, and clears when
// they are freed, through the alerts engine (alertTick) as the loop runs it.
func TestAlertTickFiresDiskOnInodesAlone(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	statePath := filepath.Join(t.TempDir(), "alerts.json")
	st := metrics.AlertState{V: 1, Box: "box-1", Rules: map[string]metrics.RuleState{}}
	rules := metrics.DefaultRules()
	blocks := 0.10
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	tick := func(fill *diskReading) {
		t.Helper()
		at = at.Add(time.Minute)
		if err := alertTick(ctx, s, "box-1", rules, &st, metrics.Sample{At: at, Host: metrics.HostSample{DiskFrac: &blocks}}, alertReadings{demoFill: fill}, statePath, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	tick(nil)
	if st.Rules["disk"].Firing {
		t.Fatal("disk fired at 10% blocks")
	}
	tick(&diskReading{frac: 0.97, where: diskWhereDataInodes})
	if !st.Rules["disk"].Firing {
		t.Fatalf("disk did not fire with inodes 97%% used: %+v", st.Rules["disk"])
	}
	tick(&diskReading{frac: 0.30, where: diskWhereDataInodes})
	if st.Rules["disk"].Firing {
		t.Fatalf("disk still firing after the inodes were freed: %+v", st.Rules["disk"])
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted metrics.AlertState
	if err := json.Unmarshal(raw, &persisted); err != nil || persisted.Rules["disk"].Firing {
		t.Fatalf("persisted state: %s %v", raw, err)
	}
}

// With no host disk reading on a tick, a full /run alone still fires the
// disk incident: the rule reads the highest of the readings it has. The
// message names /run, the filesystem it measured.
func TestAlertTickFiresDiskOnRunWithoutAHostReading(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	st := metrics.AlertState{V: 1, Box: "box-1", Rules: map[string]metrics.RuleState{}}
	var bodies [][]byte
	sinks := webhookSinks("https://example.test/hook", func(_ string, body []byte) error {
		bodies = append(bodies, body)
		return nil
	})
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if err := alertTick(context.Background(), s, "box-1", metrics.DefaultRules(), &st, metrics.Sample{At: at}, alertReadings{demoFill: &diskReading{frac: 0.99, where: diskWhereRun}}, filepath.Join(t.TempDir(), "alerts.json"), sinks, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !st.Rules["disk"].Firing {
		t.Fatalf("disk did not fire with /run 99%% used and no host reading: %+v", st.Rules["disk"])
	}
	var ev metrics.Event
	if len(bodies) != 1 || json.Unmarshal(bodies[0], &ev) != nil || ev.Where != diskWhereRun {
		t.Fatalf("delivered %s, want the event naming /run", bodies)
	}
	subject, _ := formatAlert(metrics.DefaultRules(), at, ev)
	if want := "carlos alert: /run is 99% full on box-1"; subject != want {
		t.Fatalf("subject %q, want %q", subject, want)
	}
}

// A demo box's disk message names what it measured; any other box's is as
// it was.
func TestFormatAlertNamesTheFilesystemMeasured(t *testing.T) {
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		where       string
		firing      bool
		wantSubject string
	}{
		{"", true, "carlos alert: disk is 97% full on box-1"},
		{diskWhereData, true, "carlos alert: /data is 97% full on box-1"},
		{diskWhereDataInodes, true, "carlos alert: /data has used 97% of its inodes on box-1"},
		{diskWhereRun, true, "carlos alert: /run is 97% full on box-1"},
		{diskWhereRunInodes, true, "carlos alert: /run has used 97% of its inodes on box-1"},
		{diskWhereRunInodes, false, "carlos alert cleared: /run is back to 97% of its inodes used on box-1"},
		{diskWhereDataInodes, false, "carlos alert cleared: /data is back to 97% of its inodes used on box-1"},
		{diskWhereRun, false, "carlos alert cleared: /run is back to 97% full on box-1"},
	} {
		subject, body := formatAlert(metrics.DefaultRules(), at, metrics.Event{Rule: "disk", Firing: c.firing, Value: 0.97, Box: "box-1", Where: c.where})
		if subject != c.wantSubject || !strings.Contains(body, strings.TrimPrefix(strings.TrimPrefix(c.wantSubject, "carlos alert cleared: "), "carlos alert: ")) {
			t.Errorf("%q firing=%v: subject %q, body %q", c.where, c.firing, subject, body)
		}
	}
}
