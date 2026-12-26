//go:build linux

package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

const readyHost = "shop.example.com"

// readyInstance is an instance directory as a nested instance has it: every
// name the platform keeps there, and the app's files directory.
func readyInstance(t *testing.T, dataDir string) string {
	t.Helper()
	dir := layout.RawInstanceDir(dataDir, readyHost)
	if err := os.MkdirAll(filepath.Join(dir, readyHost, "uploads"), 0o755); err != nil {
		t.Fatal(err)
	}
	names := []string{readyHost + "/uploads/a.txt", readyHost + "/instance.key", "launch.gen.3.json"}
	for name := range layout.NestedPlatformNames(readyHost) {
		names = append(names, name)
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("abc"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func lossWords(r status.HAReadinessRow) string {
	var out []string
	for _, l := range r.Losses {
		out = append(out, fmt.Sprintf("%s:%d", l.Reason, l.Count))
	}
	return strings.Join(out, " ")
}

func TestHAReadinessSurveyInstance(t *testing.T) {
	rt := registry.Route{Host: readyHost, Kind: "instance", Replication: registry.ReplicationBatched}
	for _, tc := range []struct {
		name  string
		edit  func(t *testing.T, dir string) error
		want  string
		files int64
	}{
		{"clean", func(*testing.T, string) error { return nil }, "", 1},
		{"beside", func(t *testing.T, dir string) error {
			return errors.Join(os.Mkdir(dir+"/uploads", 0o755), os.WriteFile(dir+"/.cache", nil, 0o600))
		}, "beside:2", 1},
		{"no files folder", func(t *testing.T, dir string) error { return os.RemoveAll(dir + "/" + readyHost) }, "", 0},
		{"files folder is a link", func(t *testing.T, dir string) error {
			return errors.Join(os.RemoveAll(dir+"/"+readyHost), os.Symlink(t.TempDir(), dir+"/"+readyHost))
		}, "link:1", 0},
		{"files folder is a file", func(t *testing.T, dir string) error {
			return errors.Join(os.RemoveAll(dir+"/"+readyHost), os.WriteFile(dir+"/"+readyHost, nil, 0o600))
		}, "special:1", 0},
		{"a link inside, and beside", func(t *testing.T, dir string) error {
			return errors.Join(os.Symlink("a", dir+"/"+readyHost+"/l"), os.WriteFile(dir+"/extra", nil, 0o600))
		}, "beside:1 link:1", 1},
		{"secrets at the limit", func(t *testing.T, dir string) error {
			return errors.Join(os.Truncate(dir+"/"+readyHost+".env", 1<<20), os.Remove(dir+"/"+readyHost+"/instance.key"))
		}, "", 1},
		{"secrets HA can't save", func(t *testing.T, dir string) error {
			return errors.Join(os.Truncate(dir+"/"+readyHost+".env", 1<<20+1),
				os.Remove(dir+"/"+readyHost+"/instance.key"), os.Symlink("a", dir+"/"+readyHost+"/instance.key"),
				os.Mkdir(dir+"/"+readyHost+"/report.token", 0o755))
		}, "secrets:3", 1},
		{"a lost files folder hides only its own secrets", func(t *testing.T, dir string) error {
			return errors.Join(os.Truncate(dir+"/"+readyHost+".env", 1<<20+1),
				os.RemoveAll(dir+"/"+readyHost), os.Symlink(t.TempDir(), dir+"/"+readyHost))
		}, "link:1 secrets:1", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dd := t.TempDir()
			if err := tc.edit(t, readyInstance(t, dd)); err != nil {
				t.Fatal(err)
			}
			got := surveyInstance(context.Background(), dd, rt)
			if lossWords(got) != tc.want || got.Files != tc.files || got.Error != "" || got.Replication != "batched" {
				t.Errorf("row = %+v, want losses %q and %d files", got, tc.want, tc.files)
			}
		})
	}
	t.Run("out of time", func(t *testing.T) {
		dd := t.TempDir()
		readyInstance(t, dd)
		ctx, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()
		if got := surveyInstance(ctx, dd, rt); got.Error != "timeout" || got.Losses != nil || got.Files != 0 {
			t.Errorf("row = %+v, want a timeout and nothing else", got)
		}
	})
	t.Run("out of time beside no files folder", func(t *testing.T) {
		dd := t.TempDir()
		if err := os.RemoveAll(filepath.Join(readyInstance(t, dd), readyHost)); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()
		if got := surveyInstance(ctx, dd, rt); got.Error != "timeout" {
			t.Errorf("row = %+v, want a timeout", got)
		}
	})
	t.Run("stops part way through a listing", func(t *testing.T) {
		dd := t.TempDir()
		dir := readyInstance(t, dd)
		for i := range 3000 {
			if err := os.WriteFile(fmt.Sprintf("%s/z%d", dir, i), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		ctx := &fewErrs{Context: context.Background(), left: 1500}
		if _, err := surveyInstanceFiles(ctx, dir, readyHost); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the deadline", err)
		}
	})
	t.Run("no instance folder", func(t *testing.T) {
		if got := surveyInstance(context.Background(), t.TempDir(), rt); got.Error != "failed" {
			t.Errorf("row = %+v, want failed: an instance whose folder is missing was not checked", got)
		}
	})
}

// fewErrs is a context whose deadline passes after left looks at it.
type fewErrs struct {
	context.Context
	left int
}

func (c *fewErrs) Err() error {
	if c.left--; c.left < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// TestHAReadinessStartsOnlyWhereItMay: root opens nothing an app can write,
// and a customer's own fleet can't convert.
func TestHAReadinessStartsOnlyWhereItMay(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name  string
		euid  int
		fleet string
		want  bool
	}{{"the agent's user", 1001, "", true}, {"root", 0, "", false}, {"a fleet's box", 1001, "pi", false}} {
		asAgentEuid(t, tc.euid)
		t.Setenv("CARLOS_FLEET", tc.fleet)
		p := &haReadinessPass{}
		p.start(stopped, t.TempDir(), reg)
		if got := p.survey != nil; got != tc.want {
			t.Errorf("%s: armed %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestHAReadinessForgetsAnEarlierCopy: a host that moved away and back, or
// was made again, is another copy: the old check says nothing about it.
func TestHAReadinessForgetsAnEarlierCopy(t *testing.T) {
	was := registry.Route{Host: "a.example.com", Kind: "instance", Account: "acctone", App: "shop", Incarnation: 1, ServingSeq: 2}
	for name, edit := range map[string]func(*registry.Route){
		"incarnation": func(r *registry.Route) { r.Incarnation = 2 }, "serving seq": func(r *registry.Route) { r.ServingSeq = 4 },
		"account": func(r *registry.Route) { r.Account = "accttwo" }, "app": func(r *registry.Route) { r.App = "blog" },
	} {
		p, _, did := readyPass(&[]string{})
		row := was
		p.rows = func() ([]registry.Route, error) { return []registry.Route{row}, nil }
		p.sweep(context.Background())
		edit(&row)
		*did = nil
		check := p.survey
		p.survey = func(ctx context.Context, rt registry.Route) status.HAReadinessRow {
			if got := p.report(p.held()); got != nil {
				t.Errorf("%s: still reports the earlier copy: %v", name, got)
			}
			return check(ctx, rt)
		}
		if p.sweep(context.Background()); !slices.Contains(*did, "check a.example.com") {
			t.Errorf("%s: not checked again", name)
		}
	}
}

// TestHAReadinessCopyChangedMidCheck: a check that was under way when its
// instance became another copy is dated by its start, so the console can
// tell, and is never reported beside the new copy.
func TestHAReadinessCopyChangedMidCheck(t *testing.T) {
	p, now, _ := readyPass(&[]string{})
	row := registry.Route{Host: "a.example.com", Kind: "instance", Incarnation: 1}
	p.rows = func() ([]registry.Route, error) { return []registry.Route{row}, nil }
	began, check := *now, p.survey
	p.survey = func(ctx context.Context, rt registry.Route) status.HAReadinessRow {
		row.Incarnation = 2
		return check(ctx, rt)
	}
	p.sweep(context.Background())
	was := row
	was.Incarnation = 1
	if got := p.report([]registry.Route{was}); !got[row.Host].CheckedAt.Equal(began) {
		t.Errorf("checked at %v, want the start, %v", got[row.Host].CheckedAt, began)
	}
	if got := p.report([]registry.Route{row}); got != nil {
		t.Errorf("reports the earlier copy's check: %v", got)
	}
}

// held is the routes the pass holds answers for, as the box still has them.
func (p *haReadinessPass) held() []registry.Route {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []registry.Route
	for host, c := range p.last {
		out = append(out, registry.Route{Host: host, Account: c.of.account, App: c.of.app, Incarnation: c.of.incarnation, ServingSeq: c.of.servingSeq})
	}
	return out
}

// readyPass is a pass over hosts on a clock the test moves; checks take a
// minute of it.
func readyPass(hosts *[]string) (*haReadinessPass, *time.Time, *[]string) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var did []string
	p := &haReadinessPass{
		now: func() time.Time { return now },
		rows: func() ([]registry.Route, error) {
			var out []registry.Route
			for _, h := range *hosts {
				out = append(out, registry.Route{Host: h, Kind: "instance"})
			}
			return out, nil
		},
		survey: func(_ context.Context, rt registry.Route) status.HAReadinessRow {
			did = append(did, "check "+rt.Host)
			now = now.Add(time.Minute)
			return status.HAReadinessRow{Files: 1}
		},
		rest: func(_ context.Context, d time.Duration) bool {
			did = append(did, "rest "+d.String())
			now = now.Add(d)
			return true
		},
	}
	return p, &now, &did
}

func TestHAReadinessSchedule(t *testing.T) {
	hosts := []string{"b.example.com", "a.example.com"}
	p, now, did := readyPass(&hosts)
	if got := p.report(p.held()); got != nil {
		t.Errorf("before any check: %v, want nil", got)
	}
	p.sweep(context.Background())
	if want := []string{"check a.example.com", "rest 1m0s", "check b.example.com", "rest 1m0s"}; !slices.Equal(*did, want) {
		t.Errorf("first pass did %v, want %v", *did, want)
	}
	if got := p.report(p.held()); len(got) != 2 || got["a.example.com"].CheckedAt.IsZero() {
		t.Errorf("report = %v", got)
	}

	*did = nil
	*now = now.Add(haReadinessEvery - 10*time.Minute)
	p.sweep(context.Background())
	if len(*did) != 0 {
		t.Errorf("before it is due: did %v", *did)
	}
	*now = now.Add(10 * time.Minute)
	hosts = []string{"b.example.com"}
	p.sweep(context.Background())
	if want := []string{"check b.example.com", "rest 1m0s"}; !slices.Equal(*did, want) {
		t.Errorf("when due: did %v, want %v", *did, want)
	}
	if got := p.report(p.held()); len(got) != 1 {
		t.Errorf("a deleted instance is still reported: %v", got)
	}
}

func TestHAReadinessLoopWaitsFirst(t *testing.T) {
	hosts := []string{"a.example.com"}
	p, _, did := readyPass(&hosts)
	rest := p.rest
	p.rest = func(ctx context.Context, d time.Duration) bool { rest(ctx, d); return len(*did) < 4 }
	p.run(context.Background())
	if want := []string{"rest 10m0s", "check a.example.com", "rest 1m0s", "rest 5m0s"}; !slices.Equal(*did, want) {
		t.Errorf("did %v, want %v", *did, want)
	}
}

func TestHAReadinessReplicationIsCurrent(t *testing.T) {
	class := ""
	p, _, _ := readyPass(&[]string{})
	p.rows = func() ([]registry.Route, error) {
		return []registry.Route{{Host: "a.example.com", Replication: class}}, nil
	}
	p.sweep(context.Background())
	class = registry.ReplicationDaily
	p.sweep(context.Background())
	if got := p.report(p.held())["a.example.com"].Replication; got != "daily" {
		t.Errorf("replication = %q, want daily without waiting for the next check", got)
	}
}

func TestHAReadinessKeepsRowsWhenTheListFails(t *testing.T) {
	hosts := []string{"a.example.com"}
	p, _, _ := readyPass(&hosts)
	p.sweep(context.Background())
	p.rows = func() ([]registry.Route, error) { return nil, errors.New("no") }
	p.sweep(context.Background())
	if len(p.report(p.held())) != 1 {
		t.Error("a failed list dropped what was known")
	}
}

func TestHAReadinessReportNeverWaits(t *testing.T) {
	hosts := []string{"a.example.com"}
	p, _, _ := readyPass(&hosts)
	started, finish := make(chan struct{}), make(chan struct{})
	p.survey = func(context.Context, registry.Route) status.HAReadinessRow {
		close(started)
		<-finish
		return status.HAReadinessRow{}
	}
	done := make(chan struct{})
	go func() { defer close(done); p.sweep(context.Background()) }()
	<-started
	if got := p.report(p.held()); got != nil {
		t.Errorf("report = %v while the first check runs, want nil", got)
	}
	close(finish)
	<-done
}

func TestHAReadinessNamesAreBounded(t *testing.T) {
	var hosts []string
	for i := range 1000 {
		hosts = append(hosts, fmt.Sprintf("shop-%04d.example.com", i))
	}
	p, _, _ := readyPass(&hosts)
	p.survey = func(context.Context, registry.Route) status.HAReadinessRow {
		name := strings.Repeat("n", 200)
		return status.HAReadinessRow{Losses: []status.HAFileLoss{{Reason: hostfiles.LossLink, Count: 9, Examples: []string{name, name, name}}}}
	}
	p.sweep(context.Background())
	names, counted := 0, 0
	for _, r := range p.report(p.held()) {
		for _, l := range r.Losses {
			counted++
			for _, e := range l.Examples {
				names += len(e)
			}
		}
	}
	if names == 0 || names > haReadinessNameBytes || counted != 1000 {
		t.Errorf("%d bytes of names (cap %d), %d losses counted, want 1000", names, haReadinessNameBytes, counted)
	}
}

func TestHAReadinessRows(t *testing.T) {
	yes := func(registry.Route) bool { return true }
	plain := registry.Route{Host: readyHost, Kind: "instance", Provisioned: true, Hibernate: true}
	for name, edit := range map[string]func(*registry.Route){
		"static": func(r *registry.Route) { r.Kind = "static" }, "sidecar": func(r *registry.Route) { r.Kind = "sidecar" },
		"already HA": func(r *registry.Route) { r.HA = true }, "replica": func(r *registry.Route) { r.Replica = true },
	} {
		rt := plain
		edit(&rt)
		if got := haReadinessRows([]registry.Route{rt}, yes); len(got) != 0 {
			t.Errorf("%s: walked", name)
		}
	}
	if got := haReadinessRows([]registry.Route{plain}, yes); len(got) != 1 {
		t.Error("an ordinary nested instance is not walked")
	}
	if got := haReadinessRows([]registry.Route{plain}, func(registry.Route) bool { return false }); len(got) != 0 {
		t.Error("an instance that is not nested is walked")
	}
}
