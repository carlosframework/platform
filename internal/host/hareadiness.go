package host

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// The readiness pass (HA conversion and moves design §5.1): what converting
// each ordinary instance on this box to HA would lose, for the console's
// `carlos system ha-readiness`. It is information for a person. It reads
// names and sizes, never contents, and changes nothing; the conversion makes
// its own check.
const (
	haReadinessFirst = 10 * time.Minute // after the agent starts
	haReadinessEvery = 6 * time.Hour    // each instance
	haReadinessLimit = 2 * time.Minute  // one instance's check
	haReadinessIdle  = 5 * time.Minute  // between looks for one that is due
	// haReadinessNameBytes caps the file names in one report. Past it a loss
	// keeps its count alone.
	haReadinessNameBytes = 64 << 10
)

// armedHAReadiness is the box's one readiness pass. Until start it reports
// nothing.
var armedHAReadiness = &haReadinessPass{}

// startRegistryReaders starts the loops that only read the registry's rows:
// its snapshot, and what converting each ordinary instance to HA would lose.
func startRegistryReaders(ctx context.Context, dataDir string, reg *registry.Registry) {
	go registrySnapshotLoop(reg)
	go armedHAReadiness.start(ctx, dataDir, reg)
}

// haReadinessArmed reports whether an agent running as euid on fleet's box
// ("" for the platform's own) checks instances' files. Root does not: an app
// chooses what is in them, and root opens nothing an app can name
// (drillRecordsArmed's rule). A customer's own fleet can't convert.
func haReadinessArmed(euid int, fleet string) bool { return euid != 0 && fleet == "" }

// haReadinessPass checks instances one at a time and keeps the last answer
// for each. The fields above mu are set once, before run.
type haReadinessPass struct {
	now    func() time.Time
	rows   func() ([]registry.Route, error)
	survey func(ctx context.Context, rt registry.Route) status.HAReadinessRow
	// rest waits d and reports whether to go on.
	rest func(ctx context.Context, d time.Duration) bool

	mu   sync.Mutex
	last map[string]haReadinessCheck
}

// haReadinessCheck is an answer and the copy of the instance it is about.
type haReadinessCheck struct {
	of  haCopy
	row status.HAReadinessRow
}

// haCopy is one copy of one instance: a host made again has another
// incarnation, and one that moved away and back another serving sequence.
type haCopy struct {
	account, app            string
	incarnation, servingSeq uint64
}

func haCopyOf(rt registry.Route) haCopy {
	return haCopy{rt.Account, rt.App, rt.Incarnation, rt.ServingSeq}
}

// start runs the pass over reg's instances for the life of ctx, where
// haReadinessArmed allows it.
func (p *haReadinessPass) start(ctx context.Context, dataDir string, reg *registry.Registry) {
	if !haReadinessArmed(agentEuid(), os.Getenv("CARLOS_FLEET")) {
		return
	}
	p.now = time.Now
	p.rows = func() ([]registry.Route, error) {
		routes, err := reg.List()
		if err != nil {
			return nil, err
		}
		pass := armedLayoutPass.Load()
		if pass == nil {
			return nil, nil // nothing here wakes an instance
		}
		return haReadinessRows(routes, func(rt registry.Route) bool {
			word, _ := pass.Classify(rt, routes)
			return activator.ActivatorManaged(rt) && word == activator.LayoutNested
		}), nil
	}
	p.survey = func(ctx context.Context, rt registry.Route) status.HAReadinessRow {
		ctx, cancel := context.WithTimeout(ctx, haReadinessLimit)
		defer cancel()
		return surveyInstance(ctx, dataDir, rt)
	}
	p.rest = func(ctx context.Context, d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	p.run(ctx)
}

func (p *haReadinessPass) run(ctx context.Context) {
	for ok := p.rest(ctx, haReadinessFirst); ok; ok = p.rest(ctx, haReadinessIdle) {
		if !p.sweep(ctx) {
			return
		}
	}
}

// sweep checks every instance that is due, one at a time, and after each
// rests as long as the check took, so the pass never takes more than half of
// one core or of the disk's time. It answers false when told to stop.
func (p *haReadinessPass) sweep(ctx context.Context) bool {
	rows, err := p.rows()
	if err != nil {
		log.Printf("agent: ha readiness: list the routes: %v", err)
		return true
	}
	slices.SortFunc(rows, func(a, b registry.Route) int { return strings.Compare(a.Host, b.Host) })
	kept := make(map[string]haReadinessCheck, len(rows))
	var due []registry.Route
	p.mu.Lock()
	for _, rt := range rows {
		c, ok := p.last[rt.Host]
		ok = ok && c.of == haCopyOf(rt)
		if ok {
			c.row.Replication = rt.Replication
			kept[rt.Host] = c
		}
		if !ok || p.now().Sub(c.row.CheckedAt) >= haReadinessEvery {
			due = append(due, rt)
		}
	}
	p.last = kept
	p.mu.Unlock()
	for _, rt := range due {
		began := p.now()
		r := p.survey(ctx, rt)
		// Dated by its start: what it saw may be older than its end.
		r.CheckedAt = began
		if ctx.Err() != nil {
			return false
		}
		p.mu.Lock()
		p.last[rt.Host] = haReadinessCheck{haCopyOf(rt), r}
		p.mu.Unlock()
		if !p.rest(ctx, p.now().Sub(began)) {
			return false
		}
	}
	return true
}

// report is the last answer for each of routes, nil when there is none yet.
// routes are the box's as this heartbeat reports them: an answer about
// another copy of an instance is left out, so no answer is ever published
// beside a copy it is not about. It never waits for a check. File names stop at haReadinessNameBytes in
// all; every count stays.
func (p *haReadinessPass) report(routes []registry.Route) map[string]status.HAReadinessRow {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.last) == 0 {
		return nil
	}
	out := make(map[string]status.HAReadinessRow, len(p.last))
	room := haReadinessNameBytes
	var hosts []string
	for _, rt := range routes {
		if c, ok := p.last[rt.Host]; ok && c.of == haCopyOf(rt) {
			hosts = append(hosts, rt.Host)
		}
	}
	if len(hosts) == 0 {
		return nil
	}
	slices.Sort(hosts)
	for _, host := range hosts {
		r := p.last[host].row
		r.Losses = slices.Clone(r.Losses)
		for i, l := range r.Losses {
			size := 0
			for _, e := range l.Examples {
				size += len(e)
			}
			if size > room {
				r.Losses[i].Examples = nil
				continue
			}
			room -= size
		}
		out[host] = r
	}
	return out
}

// haReadinessRows is the rows the pass walks: ordinary nested instances of
// this box. One already HA has nothing to convert, a replica holds another
// instance's data, and a flat one is walked once the layout pass has moved
// it.
func haReadinessRows(routes []registry.Route, nested func(registry.Route) bool) []registry.Route {
	var out []registry.Route
	for _, rt := range routes {
		if rt.Kind == "instance" && !rt.HA && !rt.Replica && nested(rt) {
			out = append(out, rt)
		}
	}
	return out
}

// surveyInstance checks rt's instance directory: what HA would lose from its
// files directory, what the app keeps beside that, which HA never stores,
// and an env or key file HA could not seal. The directory is the app's to write, so it is opened without
// following a link.
func surveyInstance(ctx context.Context, dataDir string, rt registry.Route) status.HAReadinessRow {
	s, err := surveyInstanceFiles(ctx, layout.RawInstanceDir(dataDir, rt.Host), rt.Host)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return status.HAReadinessRow{Replication: rt.Replication, Error: "timeout"}
	case err != nil:
		if ctx.Err() == nil {
			log.Printf("agent: ha readiness: %s: %v", rt.Host, err)
		}
		return status.HAReadinessRow{Replication: rt.Replication, Error: "failed"}
	}
	return status.HAReadinessRow{Replication: rt.Replication, Files: s.Files, Bytes: s.Bytes, Losses: s.Losses}
}

func surveyInstanceFiles(ctx context.Context, dir, host string) (hostfiles.Survey, error) {
	var s hostfiles.Survey
	d, err := instancefs.OpenDirBeneath(dir, ".")
	if err != nil {
		return s, err
	}
	defer d.Close()
	files, err := instancefs.OpenDirBeneath(dir, host)
	switch {
	case errors.Is(err, fs.ErrNotExist): // an app that keeps no files
	case errors.Is(err, instancefs.ErrSymlink):
		s.Lose(hostfiles.LossLink, host)
	case errors.Is(err, instancefs.ErrNotDir), errors.Is(err, syscall.ENOTDIR):
		s.Lose(hostfiles.LossSpecial, host)
	case errors.Is(err, os.ErrPermission):
		s.Lose(hostfiles.LossUnreadable, host)
	case err != nil:
		return s, err
	default:
		defer files.Close()
		if s, err = hostfiles.SurveyAt(ctx, files, pubclass.FilesDirSkip(pubclass.Nested, host)); err != nil {
			return s, err
		}
	}
	for _, rel := range activator.UnsealableSecrets(dir, host) {
		// Two of the three are in the files directory: when that is lost
		// itself, it is the reason to give.
		if files != nil || !strings.HasPrefix(rel, host+"/") {
			s.Lose(hostfiles.LossSecrets, rel)
		}
	}
	err = hostfiles.EachName(ctx, d, func(name string) error {
		if name != host && !layout.IsNestedPlatformName(host, name) {
			s.Lose(hostfiles.LossBeside, name)
		}
		return nil
	})
	return s, err
}
