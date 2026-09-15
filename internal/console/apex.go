package console

// An app's platform apex is <app>.<sqid>.<AppsDomain>, and it is that app's.
// Two things can put somebody else there. The instances create door is one:
// a sibling registering an instance at another app's apex, which that door
// refuses (live or trashed — apiinstances.go). The other is the name arriving
// AFTER the instance: an app created, renamed or moved to a name whose apex a
// sibling already registered while the name was free. Nothing mints a route
// over a host that already has one (the domains pass defers to byHost for
// ever), so the new app would never have its own URL — and `carlos email
// events push` would post its recipients' addresses to the sibling. This file
// is the check those doors share, and a startup report for anything that got
// there before the check existed.

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

// apexHost is the platform apex app would have in the account with this
// sqid, or "" on a deployment with no apps domain (there is no apex space to
// collide in).
func (s *Server) apexHost(sqid, app string) string {
	domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	if domain == "" {
		return ""
	}
	return app + "." + sqid + "." + domain
}

// apexHolder names the app, other than name, that already holds the platform
// apex name would have in acct — "" when nobody does. It looks where a holder
// could be: a route at the host (whatever put it there), and an instance
// record at the host under any other app of the account, live or trashed,
// which the provisioning reconciler would turn into a route.
//
// It fails CLOSED: an error is an error, never "free".
func (s *Server) apexHolder(ctx context.Context, acct *Account, name string) (string, error) {
	host := s.apexHost(acct.Sqid, name)
	if host == "" {
		return "", nil
	}
	if s.cfg.Registry != "" {
		reg, err := openRegistry(s.cfg.Registry)
		if err != nil {
			return "", err
		}
		rt, err := reg.Get(host)
		if err != nil {
			return "", err
		}
		if rt != nil && rt.App != name {
			return rt.App, nil
		}
	}
	if s.cfg.Releases == nil {
		return "", nil
	}
	live, err := s.store.AppsIn(acct.ID)
	if err != nil {
		return "", err
	}
	trashed, err := s.store.TrashedAppsIn(acct.ID)
	if err != nil {
		return "", err
	}
	apps := live
	for _, t := range trashed {
		apps = append(apps, t.App)
	}
	for _, other := range apps {
		if other == name {
			continue
		}
		rec, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, other, host)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if rec != nil {
			return other, nil
		}
	}
	return "", nil
}

// apexHeldSentence is the refusal, in one voice for every door that gives it.
func apexHeldSentence(host, holder string) string {
	return host + " — this app's platform address — is already an instance of " + holder +
		"; remove that instance first, or choose another name"
}

// ReportApexSquats logs, once, every route that sits at an app's platform apex
// but belongs to a different app — the state the checks above now prevent,
// left over from before they existed. It reports and repairs nothing: which
// app is in the wrong place is a person's call, and moving a live route is
// not something to do quietly at boot. Started from cmd/console, never from
// NewServer.
func (s *Server) ReportApexSquats(ctx context.Context) {
	for _, line := range s.apexSquats(ctx) {
		log.Printf("console: apex squat: %s", line)
	}
}

// apexSquats is ReportApexSquats' finding, one line per squat.
func (s *Server) apexSquats(ctx context.Context) []string {
	domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	if domain == "" || s.cfg.Registry == "" {
		return nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: apex squat check: open registry: %v", err)
		return nil
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: apex squat check: list routes: %v", err)
		return nil
	}
	var out []string
	for _, rt := range routes {
		rest, ok := strings.CutSuffix(rt.Host, "."+domain)
		if !ok {
			continue
		}
		label, sqid, ok := strings.Cut(rest, ".")
		if !ok || strings.Contains(sqid, ".") || label == rt.App {
			continue
		}
		acct, err := s.store.AccountBySqid(sqid)
		if err != nil || acct == nil {
			continue
		}
		live, trashed, err := s.store.AppNameState(acct.ID, label)
		if err != nil || (!live && !trashed) {
			continue
		}
		state := "live"
		if trashed {
			state = "in the trash"
		}
		out = append(out, rt.Host+" is app "+label+"'s platform apex ("+label+" is "+state+"), but the route belongs to "+rt.App+" in account "+rt.Account)
	}
	return out
}
