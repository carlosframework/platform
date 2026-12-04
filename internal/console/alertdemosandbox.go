package console

// demo_sandbox (gVisor flagship plan, slice 2.3): every demo box runs the
// sandbox the console's intent names (demo_sandbox_intent.go), and says so
// in a fresh report.
//
// The boxes expected are the demo fleet's (the console's CARLOS_DEMO_FLEET)
// as the registry lists them, detached ones left out. Each one's report is
// read by the key its label names, fleets/<fleet>/status/boxes/<label>.json,
// conditionally and with no listing, so a steady pass costs one GET per
// attached box; a report the mailer pass read this pass is not read again.
// The registry is the authority on which boxes there are, so
// a box that should report and does not is a box this alert names. Unknown
// is not quiet: a registered box with no report (deleted, or never
// written), a report older than three heartbeats, one with no sandbox
// report, and one that could not be read all fire. So does a box whose
// mode is unset, whose gVisor is blocked, or whose effective sandbox is not
// the intent. When the intent or the registry cannot be read, the fleet
// itself (subject fleets/<fleet>) fires, however many boxes it has, and
// every box keeps its state.
//
// Quiet is never proof: slice 4's witness asks for a fresh positive report
// of its own.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

const demoSandboxRule = "demo_sandbox"

// demoSandboxInputs is what one pass read for demo_sandbox. unknown is an
// intent or registry read that failed; unread the attached boxes whose
// report could not be read.
type demoSandboxInputs struct {
	fleet, intent string
	expected      []registry.FleetBox
	reports       map[string]status.Box
	unread        map[string]bool
	unknown       bool
}

// demoSandboxPass reads the intent, the demo fleet's boxes and each
// attached box's report, and adds demo_sandbox. A console with no demo
// fleet adds nothing. Each failed read is logged and fails the run; a
// report that is not there is not a failed read, only a box unconfirmed.
// It records in keep, for the pass's forget, the attached boxes' report
// keys, or, when the boxes could not be listed, the fleet's reports held.
func (s *Server) demoSandboxPass(ctx context.Context, now time.Time, sig *alertSignals, keep *fleetKeep) {
	in := demoSandboxInputs{fleet: s.cfg.Demo.Fleet}
	if in.fleet == "" {
		return
	}
	r := &s.alertEngine.reads
	prefix := "fleets/" + in.fleet + "/" + alertStatusBoxesPrefix
	var err error
	if in.intent, err = s.store.DemoSandboxIntent(ctx); err != nil {
		alertReadFailed(ctx, fmt.Errorf("demo sandbox intent: %w", err))
		in.unknown = true
	}
	if !in.unknown {
		var reg consoleRegistry
		if reg, err = s.openPassRegistry(); err == nil {
			in.expected, err = reg.ListFleetBoxesContext(ctx, in.fleet)
		}
		if err != nil {
			alertReadFailed(ctx, fmt.Errorf("list fleet %s boxes for demo_sandbox: %w", in.fleet, err))
			in.unknown = true
		}
	}
	if in.unknown {
		demoSandboxSignals(in, now, sig)
		keep.hold(prefix)
		return
	}
	var keys []string
	in.reports, in.unread = map[string]status.Box{}, map[string]bool{}
	for _, b := range in.expected {
		if b.Status == "detached" {
			continue
		}
		if !registry.ValidTunnelName(b.Label) {
			in.unread[b.Label] = true
			continue
		}
		key := prefix + b.Label + ".json"
		keys = append(keys, key)
		report, err := r.boxReport(ctx, s.cfg.Releases, key)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			alertReadFailed(ctx, err)
			in.unread[b.Label] = true
		default:
			report.Label = b.Label
			in.reports[b.Label] = report
		}
	}
	demoSandboxSignals(in, now, sig)
	keep.read(prefix, keys)
}

// demoSandboxSignals adds demo_sandbox for the fleet and for each attached
// box it expects, firing (value 1) or clear (value 0).
func demoSandboxSignals(in demoSandboxInputs, now time.Time, sig *alertSignals) {
	add := func(subject string, firing bool) {
		value := 0.0
		if firing {
			value = 1
		}
		sig.add(alertSignal{Key: alertKey{alertScopeFleet, demoSandboxRule, subject}, Level: alertRuleLevel(demoSandboxRule),
			Firing: firing, Value: value, At: now})
	}
	add("fleets/"+in.fleet, in.unknown)
	sig.cover(demoSandboxRule, nil)
	if in.unknown {
		sig.keepMissing[demoSandboxRule] = true
		return
	}
	for _, b := range in.expected {
		if b.Status == "detached" {
			continue
		}
		report, ok := in.reports[b.Label]
		confirmed := ok && !in.unread[b.Label] && demoSandboxConfirmed(report, in.intent, now)
		add("fleets/"+in.fleet+"/"+b.Label, !confirmed)
	}
}

// demoSandboxConfirmed is whether b is a fresh report of the intended
// sandbox: a mode the box states, effective as intended, and, for gVisor,
// ready.
func demoSandboxConfirmed(b status.Box, intent string, now time.Time) bool {
	if status.BoxStale(b, now, status.SnapshotPeriod) || b.Metrics == nil || b.Metrics.Layout == nil || b.Metrics.Layout.ExecSandbox == nil {
		return false
	}
	e := b.Metrics.Layout.ExecSandbox
	if e.Configured != string(execsandbox.Systemd) && e.Configured != string(execsandbox.GVisor) {
		return false
	}
	if e.Effective != intent {
		return false
	}
	return e.Effective != string(execsandbox.EffectiveGVisor) || e.Ready
}

// demoSandboxLevel is the rule's level: a demo box outside its intended
// sandbox runs anonymous code under the wrong guard.
const demoSandboxLevel = alerting.LevelIncident
