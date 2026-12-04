package host

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// pacedRelay is the production pacing on a clock the test moves.
func pacedRelay(now *time.Time, rows map[string]*registry.Route, reads *int, touches *[]time.Time) *stageRelay {
	return &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { *reads++; return rows[h], nil },
		refused: noRefusal,
		touch:   func() { *touches = append(*touches, *now) },
		now:     func() time.Time { return *now },
		logf:    func(string, ...any) {},
		first:   relayFirstWait, most: stageRequestEvery, gap: relayFirstWait}
}

// #1582: a head the agent could not stage is asked for again 2 s after it
// was noted, then after waits that double up to stageRequestEvery, so a
// touch carlos-stage.path dropped while a pass ran is resent seconds after
// that pass, not fifteen. Noting the head again (a loop blocked every tick)
// never holds the asking off, and a head not yet due costs no read.
func TestTheRelayBacksOffPerHead(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := t0
	rows := map[string]*registry.Route{"new.example.com": {Host: "new.example.com"}}
	reads := 0
	var touches []time.Time
	r := pacedRelay(&now, rows, &reads, &touches)
	r.note("new.example.com", "v1")
	var want []time.Duration
	tickReads := 0
	for s := 0; s <= 60; s++ {
		now = t0.Add(time.Duration(s) * time.Second)
		r.note("new.example.com", "v1")
		before := reads
		if !r.tick() {
			t.Fatalf("at +%ds the head is not outstanding", s)
		}
		tickReads += reads - before
	}
	for _, at := range touches {
		want = append(want, at.Sub(t0))
	}
	if got := []time.Duration{2 * time.Second, 6 * time.Second, 14 * time.Second, 29 * time.Second, 44 * time.Second, 59 * time.Second}; !reflect.DeepEqual(want, got) {
		t.Fatalf("touched at %v, want %v", want, got)
	}
	if tickReads != len(touches) {
		t.Fatalf("%d row reads for %d asks: a head not due was read", tickReads, len(touches))
	}
	// Root stamps it: dropped, and never asked for again.
	rows["new.example.com"].Version = "v1"
	now = now.Add(time.Minute)
	if r.tick() || len(touches) != 6 {
		t.Fatalf("asked for a head root installed (touches %d)", len(touches))
	}
}

// However many heads are outstanding, two touches are relayFirstWait apart
// at least, and a due head the gap held back is asked at the next tick it
// may be: held, never dropped.
func TestTheRelayKeepsAGapBetweenTouches(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := t0
	rows := map[string]*registry.Route{"a.example.com": {Host: "a.example.com"}, "b.example.com": {Host: "b.example.com"}}
	reads := 0
	var touches []time.Time
	r := pacedRelay(&now, rows, &reads, &touches)
	r.note("a.example.com", "v1")
	now = t0.Add(time.Second)
	r.note("b.example.com", "v1")
	for s := 0; s <= 5; s++ {
		now = t0.Add(time.Duration(s) * time.Second)
		r.tick()
	}
	var at []time.Duration
	for _, x := range touches {
		at = append(at, x.Sub(t0))
	}
	// a due at +2; b due at +3 but held by the gap to +4.
	if want := []time.Duration{2 * time.Second, 4 * time.Second}; !reflect.DeepEqual(at, want) {
		t.Fatalf("touched at %v, want %v", at, want)
	}
}

// The agent arms the relay on every box, not only with CARLOS_SWAP, with the
// production pacing and a loop that ticks every second.
func TestTheAgentArmsTheStageRelayOnEveryBox(t *testing.T) {
	t.Parallel()
	body := funcSource(t, "agent.go", "runAgent")
	if n := strings.Count(body, "armRolloutAndStageRelay(agentCtx,"); n != 1 || strings.Contains(body, "armRolloutAndRelay(") {
		t.Fatalf("runAgent arms through armRolloutAndStageRelay %d times, want once and nothing else", n)
	}
	arm := funcSource(t, "stagerelay.go", "armRolloutAndStageRelay")
	at := sourceAt(t, "armRolloutAndStageRelay", arm)
	if !(at("armRolloutAndRelay(") < at("armStageRelay(ctx, reg, dd)")) || strings.Contains(arm, "if ") {
		t.Fatalf("armRolloutAndStageRelay must arm the rollout, then the relay, unconditionally: %s", arm)
	}
	r := newStageRelay(nil, t.TempDir())
	if r.first != relayFirstWait || r.most != stageRequestEvery || r.gap != relayFirstWait || relayFirstWait != 2*time.Second {
		t.Fatalf("pacing first %v most %v gap %v, want 2s, %v, 2s", r.first, r.most, r.gap, stageRequestEvery)
	}
	src := funcSource(t, "stagerelay.go", "armStageRelay")
	if !strings.Contains(src, "r.run(ctx, relayTick)") || relayTick != time.Second {
		t.Fatalf("armStageRelay does not tick every second: %s", src)
	}
}

// stageNew is the early pass's choice: new instances the activator runs.
func TestStageNewPicksUnstampedExecInstances(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rt   registry.Route
		want bool
	}{
		{registry.Route{Host: "a", Kind: "instance", App: "x"}, true},
		{registry.Route{Host: "a", Kind: "instance", App: "x", Status: "ready", Hibernate: true}, true},
		{registry.Route{Host: "a", Kind: "instance", App: "x", Version: "v1"}, false},
		{registry.Route{Host: "a", Kind: "instance", App: "x", Backing: registry.BackingUnit}, false},
		{registry.Route{Host: "a", Kind: "instance", App: "x", Unit: "console.service"}, false},
		{registry.Route{Host: "a", Kind: "instance", App: "x", Platform: true}, false},
		{registry.Route{Host: "a", Kind: "instance", App: "x", Status: "provisioning"}, false},
		{registry.Route{Host: "a", Kind: "instance"}, false},
		{registry.Route{Host: "a", Kind: "sidecar", App: "x"}, false},
	} {
		if got := stageNew(c.rt); got != c.want {
			t.Errorf("stageNew(%+v) = %v, want %v", c.rt, got, c.want)
		}
	}
}

// stageNewFirst builds a setup only when the registry has a new exec
// instance, runs one pass with stageNew and that setup's options, closes
// it, and runs nothing on a setup that failed or whose root history did.
func TestStageNewFirstBuildsItsOwnSetup(t *testing.T) {
	t.Parallel()
	rows := []registry.Route{
		{Host: "new.example.com", Kind: "instance", App: "x"},
		{Host: "old.example.com", Kind: "instance", App: "x", Version: "v1"},
		{Host: "unit.example.com", Kind: "instance", App: "x", Backing: registry.BackingUnit},
	}
	list := func() ([]registry.Route, error) { return rows, nil }
	opt := release.BakeDir("marker")
	builds, passes := 0, 0
	var admitted []string
	pass := func(_ context.Context, extra func(registry.Route) bool, opts []release.PassOption) error {
		passes++
		if len(opts) != 1 || reflect.ValueOf(opts[0]).Pointer() != reflect.ValueOf(opt).Pointer() {
			t.Fatalf("the pass got options %v, not its own setup's", opts)
		}
		for _, rt := range rows {
			if extra(rt) {
				admitted = append(admitted, rt.Host)
			}
		}
		return errors.New("a failed restart")
	}
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, f) }
	build := func(s *rootPassSetup, err error) func() (*rootPassSetup, error) {
		return func() (*rootPassSetup, error) { builds++; return s, err }
	}

	stageNewFirst(context.Background(), list, build(&rootPassSetup{opts: []release.PassOption{opt}}, nil), pass, logf)
	sort.Strings(admitted)
	if builds != 1 || passes != 1 || !reflect.DeepEqual(admitted, []string{"new.example.com"}) || len(lines) != 1 {
		t.Fatalf("builds %d passes %d admitted %v lines %v", builds, passes, admitted, lines)
	}

	stageNewFirst(context.Background(), func() ([]registry.Route, error) { return rows[1:], nil }, build(&rootPassSetup{}, nil), pass, logf)
	if builds != 1 || passes != 1 {
		t.Fatal("a setup was built or a pass run with no new exec instance")
	}

	stageNewFirst(context.Background(), list, build(nil, errors.New("census unreadable")), pass, logf)
	stageNewFirst(context.Background(), list, build(&rootPassSetup{historyErr: errors.New("history"), opts: []release.PassOption{opt}}, nil), pass, logf)
	if builds != 3 || passes != 1 || len(lines) != 3 {
		t.Fatalf("a failed setup ran a pass: builds %d passes %d lines %v", builds, passes, lines)
	}
}

// End to end over a real release pass: the new exec instance is installed
// and stamped; an exec instance already stamped and a new unit-backed one
// are left to the full pass.
func TestStageNewFirstStampsTheNewInstance(t *testing.T) {
	env := newFastFixture(t)
	ctx := context.Background()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	for _, v := range []string{"n0", "n1"} {
		m := release.Manifest{App: "newapp", Version: v, Kind: "binary", Artifacts: map[string]release.Artifact{plat: {}}}
		if err := release.Ship(ctx, env.store, "bab", m, map[string][]byte{plat: []byte("build " + v)}); err != nil {
			t.Fatalf("Ship: %v", err)
		}
	}
	if err := release.Promote(ctx, env.store, env.priv, "bab", "newapp", "edge", "n1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	for _, rt := range []registry.Route{
		{Host: "new.newapp.test", Kind: "instance", App: "newapp", Account: "bab", Channel: "edge", Status: "ready"},
		{Host: "old.newapp.test", Kind: "instance", App: "newapp", Account: "bab", Channel: "edge", Status: "ready", Version: "n0"},
		{Host: "unit.newapp.test", Kind: "instance", App: "newapp", Account: "bab", Channel: "edge", Status: "ready", Backing: registry.BackingUnit},
	} {
		if err := env.reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert %s: %v", rt.Host, err)
		}
	}
	stageNewFirst(ctx, env.reg.List, func() (*rootPassSetup, error) { return &rootPassSetup{}, nil },
		func(ctx context.Context, extra func(registry.Route) bool, opts []release.PassOption) error {
			return release.PassFilter(ctx, env.reg, env.store, env.pub, env.optDir, nil, extra, opts...)
		}, t.Logf)
	for host, want := range map[string]string{"new.newapp.test": "n1", "old.newapp.test": "n0", "unit.newapp.test": ""} {
		if rt, err := env.reg.Get(host); err != nil || rt == nil || rt.Version != want {
			t.Errorf("%s: row = %+v, %v; want Version %q", host, rt, err, want)
		}
	}
}

// The order is #1582's point, and each pass has its own setup: the stage
// pass runs stageNewFirst after the release key is parsed and before config
// sync, the restart floor and the capability converge; the full pass builds
// its own setup after them, as it always did, and is the one around wraps.
func TestStagePassServesNewInstancesFirst(t *testing.T) {
	t.Parallel()
	body := funcSource(t, "agent.go", "runAdoptUnderRootRelease")
	at := sourceAt(t, "runAdoptUnderRootRelease", body)
	for s, want := range map[string]int{"stageNewFirst(": 1, "buildRootPass(parts)": 2, "setup, err := buildRootPass(parts)": 1, "setup.opts": 1} {
		if n := strings.Count(body, s); n != want {
			t.Fatalf("%s appears %d times in runAdoptUnderRootRelease, want %d", s, n, want)
		}
	}
	pub, first := at("release.ParsePublicKey("), at("stageNewFirst(")
	sync, caps := at("adoptConfigSync("), at("capabilityPass(")
	restart := strings.LastIndex(body, "productionRestartRequestPass(")
	full, around := at("setup, err := buildRootPass(parts)"), at("setup.pr.around(")
	if !(pub < first && first < sync && first < restart && first < caps && caps < full && full < around) {
		t.Fatalf("order: pub %d, first %d, config sync %d, restart floor %d, caps %d, full setup %d, around %d",
			pub, first, sync, restart, caps, full, around)
	}
}

// Heads root keeps not answering do not add up: once their waits have grown
// to stageRequestEvery, however many there are, they are asked together at
// most once per stageRequestEvery, as the relay held them before #1582. A
// fresh head is still asked after its own short wait.
func TestStuckHeadsAskTogetherAtMostOncePerWindow(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := t0
	rows := map[string]*registry.Route{}
	reads := 0
	var touches []time.Time
	r := pacedRelay(&now, rows, &reads, &touches)
	for i, h := range []string{"a", "b", "c", "d", "e"} {
		now = t0.Add(time.Duration(i*3) * time.Second)
		rows[h] = &registry.Route{Host: h}
		r.note(h, "v1")
	}
	for s := 0; s <= 600; s++ {
		now = t0.Add(time.Duration(s) * time.Second)
		r.tick()
	}
	late := 0
	for i := 1; i < len(touches); i++ {
		if gap := touches[i].Sub(touches[i-1]); gap < relayFirstWait {
			t.Fatalf("touches %v and %v are %v apart", touches[i-1], touches[i], gap)
		}
		if touches[i].After(t0.Add(2 * time.Minute)) {
			if gap := touches[i].Sub(touches[i-1]); gap < stageRequestEvery {
				t.Fatalf("stuck heads touched %v apart at %v, want at least %v", gap, touches[i].Sub(t0), stageRequestEvery)
			}
			late++
		}
	}
	if late == 0 {
		t.Fatal("stuck heads stopped being asked for")
	}
	// A fresh head among them is asked after its own short wait.
	n := len(touches)
	rows["f"] = &registry.Route{Host: "f"}
	r.note("f", "v1")
	start := now
	for s := 1; s <= 3; s++ {
		now = start.Add(time.Duration(s) * time.Second)
		r.tick()
	}
	if len(touches) != n+1 {
		t.Fatalf("a fresh head among stuck ones was not asked within 3 s (touches %d → %d)", n, len(touches))
	}
}
