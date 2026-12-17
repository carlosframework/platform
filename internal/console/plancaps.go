package console

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/schedule"
)

// Creation caps (plans-caps-packs spec §5.1, §8.1, §8.4; plans 3a). The
// daemon and always-on refusals on shared boxes (plans 3b) pass a
// sponsored account (planSponsored; Paul, 2026-10-31). Every
// check passes when plans are off (EffectiveLimits nil), so a deployment
// without a catalog sees no change. A refusal is a *planCapError carrying
// approved copy; JSON doors answer it 409 {"code":"cap"} and browser doors
// flash it. Creation refusals have no grace: the cap refuses what is new and
// never touches what already runs.

// planCapError is a plan refusal: the CLI's words, the browser's, and the
// way to a plan that lifts it (upgrade, the billing page's path) or, for a
// plan an operator assigned or sponsored, that the operator changes it.
type planCapError struct {
	msg, browser, upgrade string
	operator              bool
	used, limit           int // running things before the proposed change, under the same lock
}

func (e *planCapError) Error() string { return e.msg }

// Browser is the sentence-case wording for a browser door.
func (e *planCapError) Browser() string {
	if e.browser != "" {
		return e.browser
	}
	return e.msg
}

// capMessage formats approved copy by its review id (plancaps_copy.go).
func capMessage(id string, args ...any) string {
	format, ok := capCopy[id]
	if !ok {
		format = id
	}
	return fmt.Sprintf(format, args...)
}

// runningThings is how many of its plan's places the account uses:
// placesUsed over runningApps.
func (s *Server) runningThings(ctx context.Context, acct *Account) (int, error) {
	apps, err := s.runningApps(ctx, acct)
	if err != nil {
		return 0, err
	}
	return placesUsed(apps), nil
}

// appHosts is the hosts of each app's instances, by app; an app with none is
// there with an empty set. Hosts and not a number, so an instance that two
// sources name (its record and its unfinished create) is one instance.
type appHosts map[string]map[string]bool

// add puts app and these instances of it in the count. What is already
// counted is not counted again.
func (a appHosts) add(app string, hosts ...string) {
	if a[app] == nil {
		a[app] = map[string]bool{}
	}
	for _, h := range hosts {
		a[app][h] = true
	}
}

// placesUsed is how many places apps take under the running-things cap. An
// app's first instance comes with the app, so a plan of three apps holds
// three deployed apps; every further instance takes a place of its own
// (amadan #1936). The cap check, the hourly measure, the lapse turn-off and
// the keep page all count with it, so they cannot disagree.
func placesUsed(apps appHosts) int {
	n := 0
	for _, hosts := range apps {
		n += max(1, len(hosts))
	}
	return n
}

// runningApps is the account's live apps (temporary and restoring included)
// and their instances: those with a record, those whose create is
// unfinished, and what unfinished demo claims have reserved. Trashed apps
// and their instances do not count. One key-only list of each counted app's
// records prefix, all at once, readConcurrency at a time
// (console-slow-writes): the account's whole prefix, which it listed before,
// holds every release, channel and data object too, and its pages came one
// after another.
func (s *Server) runningApps(ctx context.Context, acct *Account) (appHosts, error) {
	live, err := s.store.LiveAppsCreated(acct.ID)
	if err != nil {
		return nil, err
	}
	apps := appHosts{}
	counted := slices.Sorted(maps.Keys(live))
	for _, app := range counted {
		apps.add(app)
	}
	type listed struct {
		hosts []string
		err   error
	}
	lists := make([]listed, len(counted))
	forEachLimit(len(counted), readConcurrency, func(i int) {
		hosts, err := s.instanceHosts(ctx, acct, counted[i])
		lists[i] = listed{hosts, err}
	})
	for i, app := range counted {
		if lists[i].err != nil {
			return nil, lists[i].err
		}
		apps.add(app, lists[i].hosts...)
	}
	return apps, s.store.addDemoClaimReservations(ctx, acct.ID, apps)
}

// addsApp is the change a new, adopted or restored app makes: the app, with
// the instances it brings. A demo claim's app has no name until room for it
// is found, so it passes "", which no app can be called.
func addsApp(app string, hosts ...string) func(appHosts) {
	return func(apps appHosts) { apps.add(app, hosts...) }
}

// addsInstance is the change an instance of app at host makes.
func addsInstance(app, host string) func(appHosts) { return addsApp(app, host) }

// addsNothing asks whether the account is within its cap as it stands.
func addsNothing(appHosts) {}

// checkRunningThings refuses when the account, changed by adding, would use
// more places than its plan has. An account already past its cap is refused
// whatever it adds, an app's first instance included.
func (s *Server) checkRunningThings(ctx context.Context, acct *Account, adding func(appHosts)) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return err
	}
	apps, err := s.runningApps(ctx, acct)
	if err != nil {
		return err
	}
	used := placesUsed(apps)
	adding(apps)
	if placesUsed(apps) > l.RunningThings {
		return &planCapError{used: used, limit: l.RunningThings, msg: capMessage("cli.cap.running_things", l.RunningThings), browser: capMessage("browser.cap.running_things", l.RunningThings)}
	}
	return nil
}

// checkRestore is checkRunningThings for restoring app, with the restore
// wording.
func (s *Server) checkRestore(ctx context.Context, acct *Account, app string) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return err
	}
	// Restoring brings back the app and its retained instance records
	// (Astra plans-3a finding 1).
	hosts, err := s.instanceHosts(ctx, acct, app)
	if err != nil {
		return err
	}
	err = s.checkRunningThings(ctx, acct, addsApp(app, hosts...))
	if !isPlanCap(err) {
		return err
	}
	return &planCapError{msg: capMessage("cli.cap.restore", app, l.RunningThings), browser: capMessage("browser.cap.restore", app, l.RunningThings)}
}

// checkSidecars refuses a new worker when app already has as many as the
// plan allows.
func (s *Server) checkSidecars(ctx context.Context, acct *Account, app string) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return err
	}
	if s.cfg.Releases == nil {
		return nil
	}
	keys, err := s.cfg.Releases.List(ctx, provision.SidecarsPrefix(acct.Sqid, app))
	if err != nil {
		return err
	}
	n := 0
	for _, k := range keys {
		if strings.HasSuffix(k, ".json") {
			n++
		}
	}
	if n >= l.SidecarsPerApp {
		return &planCapError{msg: capMessage("cli.cap.sidecars", app, l.SidecarsPerApp)}
	}
	return nil
}

// checkNewFreeAccount refuses a person a further account on a free plan once
// they own the catalog's allowance of them (spec §8.1; creation only).
// Owning the exempt account (planExempt) is not owning a free one, and its
// owners have no allowance at all (opsOwner): the platform owner makes
// accounts for the platform's own sites. Those accounts still start on the
// default plan. Owning a linked account is not owning a free one either:
// its plan is its platform's (platform accounts spec §8). Both doors that
// create an account (the CLI's and the browser's) come here.
func (s *Server) checkNewFreeAccount(addr string) error {
	cat := s.cfg.PlanCatalog
	if cat == nil || cat.FreeAccountsPerPerson <= 0 || s.opsOwner(addr) {
		return nil
	}
	if p, ok := cat.Plans[cat.DefaultPlan]; ok && p.Paid {
		return nil // new accounts start on a paid plan here: nothing to cap
	}
	accts, err := s.store.AccountsFor(addr)
	if err != nil {
		return err
	}
	free := 0
	for _, a := range accts {
		if a.Role != RoleOwner || s.store.planExempt(a.ID) {
			continue
		}
		// No context reaches here (both create doors call with addr alone).
		platform, _, err := s.store.AccountPlatform(context.Background(), a.ID)
		if err != nil {
			return err
		}
		if platform != "" {
			continue
		}
		plan := cat.DefaultPlan
		row, err := s.store.AccountPlan(a.ID)
		if err != nil {
			return err
		}
		if row != nil {
			plan = row.Plan
		}
		if p, ok := cat.Plans[plan]; !ok || !p.Paid {
			free++
		}
	}
	if free >= cat.FreeAccountsPerPerson {
		return &planCapError{msg: capMessage("cli.cap.free_account"), browser: capMessage("browser.cap.free_account")}
	}
	return nil
}

// checkFleets refuses a fleet on a plan without fleets.
func (s *Server) checkFleets(acct *Account) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil || l.Fleets {
		return err
	}
	return &planCapError{msg: capMessage("cli.cap.fleets")}
}

// checkCustomDomains refuses a custom domain on a plan without them.
// Platform hostnames are not custom domains; callers check those first.
func (s *Server) checkCustomDomains(acct *Account) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil || l.CustomDomains {
		return err
	}
	e := &planCapError{msg: capMessage("cli.cap.custom_domain"), browser: capMessage("browser.cap.custom_domain")}
	e.upgrade, e.operator = s.planChange(acct)
	// The CLI reader has no link to follow, so the words name the page. A
	// console with no Origin configured cannot name it, and says only no.
	if origin := strings.TrimRight(s.cfg.Origin, "/"); e.upgrade != "" && origin != "" {
		e.msg += ". " + capMessage("cli.cap.upgrade", origin+e.upgrade)
	}
	if e.operator {
		e.msg += ". " + capMessage("cli.cap.operator")
	}
	return e
}

func isPlanCap(err error) bool {
	var c *planCapError
	return errors.As(err, &c)
}

// planLock takes the account lock around a capped door's count and write,
// so two concurrent creates cannot both pass. With plans off it takes
// nothing, leaving those deployments exactly as they were. Never call it
// from a door that already holds lockAccount (/new-temporary, restore).
func (s *Server) planLock(acct *Account) func() {
	if s.cfg.PlanCatalog == nil {
		return func() {}
	}
	return s.lockAccount(acct.Sqid)
}

// customDomain reports whether host is a customer's own domain, the kind a
// free plan may not attach: an open host outside the deployment's apps
// domain. The account's own <sqid>.<apps-domain> addresses and the
// operator's platform zones are not custom domains.
//
// The zero namespace view (sqids and config only): every host under the
// apps domain is not a custom domain whatever its label, so held names
// cannot change the answer.
func (s *Server) customDomain(host, account string) bool {
	if s.domainHostPolicy(namespaceView{}, host, account) != hostOpen {
		return false
	}
	if domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain)); domain != "" && strings.HasSuffix(host, "."+domain) {
		return false
	}
	return true
}

// customDomainRefusal is checkCustomDomains as a door refusal, for the
// shared attach paths; nil when the attach may go ahead.
func (s *Server) customDomainRefusal(acct *Account, host string) *doorRefusal {
	if !s.customDomain(host, acct.Sqid) {
		return nil
	}
	if err := s.checkCustomDomains(acct); err != nil {
		if isPlanCap(err) {
			return &doorRefusal{Status: http.StatusConflict, Msg: err.Error(), cause: err}
		}
		return &doorRefusal{Status: http.StatusBadGateway, Msg: planCheckFailedCopy}
	}
	return nil
}

// capOrError is a door refusal as a JSON body, with "code":"cap" when it is
// a plan cap (the only 409 customDomainRefusal returns).
func capOrError(ref *doorRefusal) map[string]any {
	body := map[string]any{"error": ref.Msg}
	if ref.Status == http.StatusConflict || isPlanCap(ref.cause) {
		body["code"] = "cap"
	}
	return body
}

// checkCreateApp is the running-things check for creating (or adopting) app.
func (s *Server) checkCreateApp(ctx context.Context, acct *Account, app string) error {
	// Adopting an app whose objects already exist brings its instance records
	// with it (Astra plans-3a finding 3); a brand-new name has none.
	hosts, err := s.instanceHosts(ctx, acct, app)
	if err != nil {
		return err
	}
	return s.checkRunningThings(ctx, acct, addsApp(app, hosts...))
}

// instanceHosts is the hosts of app's instances, whether or not the app has
// a live console row: those whose create is unfinished, and those with a
// record in the bucket (key-only). Recovery writes an unfinished create's
// record later and asks no door, so it counts now; it is read first, so one
// that settles in between is in the listing.
func (s *Server) instanceHosts(ctx context.Context, acct *Account, app string) ([]string, error) {
	if s.cfg.Releases == nil {
		return nil, nil
	}
	pending, err := s.store.PendingLifetimesForApp(acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	hosts, err := provision.RecordHosts(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	for _, a := range pending {
		hosts = append(hosts, a.Host)
	}
	return hosts, nil
}

// planPersonLock serialises a person's account creates when plans are on,
// so concurrent requests cannot each see room for one more free account
// (Astra plans-3a finding 2). The key cannot collide with an account sqid.
func (s *Server) planPersonLock(addr string) func() {
	if s.cfg.PlanCatalog == nil {
		return func() {}
	}
	return s.acctLocks.lock("person:" + addr)
}

// checkDaemon refuses a release that declares the daemon capability, which
// keeps an app running all the time (plans 3b; spec §5.2).
func (s *Server) checkDaemon(acct *Account, app string) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return err
	}
	if sp, err := s.planSponsored(acct); err != nil || sp {
		return err
	}
	if own, err := s.onOwnBoxes(acct, app); err != nil || own {
		return err
	}
	return &planCapError{msg: capMessage("cli.cap.daemon")}
}

// checkDaemonRelease is checkDaemon for a release already shipped: a
// daemon release shipped before plans were on must not be promoted onto
// shared boxes under one (Astra plans-3b finding 2). A release without the
// capability passes.
func (s *Server) checkDaemonRelease(acct *Account, app string, m *release.Manifest) error {
	if m == nil || m.Capabilities == nil || !m.Capabilities.Daemon {
		return nil
	}
	return s.checkDaemon(acct, app)
}

// checkDaemonVersion is checkDaemonRelease for a version named by its
// channel history, as a rollback target is (Astra plans-3b round 2
// finding 2). It reads the manifest only when a plan applies to an app on
// shared boxes, so with plans off a rollback depends on nothing it did not
// before (round 3 finding 1).
func (s *Server) checkDaemonVersion(ctx context.Context, acct *Account, app, version string) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return err
	}
	if sp, err := s.planSponsored(acct); err != nil || sp {
		return err
	}
	if own, err := s.onOwnBoxes(acct, app); err != nil || own {
		return err
	}
	m, err := release.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app, version)
	if err != nil {
		return err
	}
	if m.Capabilities == nil || !m.Capabilities.Daemon {
		return nil
	}
	return &planCapError{msg: capMessage("cli.cap.daemon")}
}

// planGuardError is a rollback guard that could not read what it checks.
// Rollback wraps every hook failure in an AuthorizationError, so the doors
// tell this apart from a deploy-scope refusal and answer it as a failed
// plan check (round 3 finding 2).
type planGuardError struct{ err error }

func (e *planGuardError) Error() string { return e.err.Error() }
func (e *planGuardError) Unwrap() error { return e.err }

// rollbackDaemonGuard is the authorize hook a rollback door passes so the
// daemon rule holds for the version the rollback actually writes. The door
// checked the target it read, but the pointer can move before the write.
// The hook runs after Rollback's own pointer read and before its
// conditional write, so a pointer that moved in between fails that write,
// and one that did not has the History[0] this re-read sees. nil when plans
// are off or the app is on its own fleet.
func (s *Server) rollbackDaemonGuard(ctx context.Context, acct *Account, app, channel string) (func(*release.Pipeline) error, error) {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return nil, err
	}
	if sp, err := s.planSponsored(acct); err != nil || sp {
		return nil, err
	}
	if own, err := s.onOwnBoxes(acct, app); err != nil || own {
		return nil, err
	}
	return func(*release.Pipeline) error {
		cur, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, channel)
		if err != nil {
			return &planGuardError{err}
		}
		if len(cur.History) == 0 {
			return nil // Rollback refuses this itself
		}
		m, err := release.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app, cur.History[0])
		if err != nil {
			return &planGuardError{err}
		}
		if m.Capabilities == nil || !m.Capabilities.Daemon {
			return nil
		}
		return &planCapError{msg: capMessage("cli.cap.daemon")}
	}, nil
}

// bothAuthorize runs a then b, either of which may be nil.
func bothAuthorize(a, b func(*release.Pipeline) error) func(*release.Pipeline) error {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return func(p *release.Pipeline) error {
		if err := a(p); err != nil {
			return err
		}
		return b(p)
	}
}

// checkAlwaysOnCreate refuses a new sidecar that would never sleep (its
// app's manifest says hibernate:false) on shared boxes (plans 3b; Astra
// plans-3b finding 3). A new sidecar of an app on its own fleet lands there.
func (s *Server) checkAlwaysOnCreate(acct *Account, app string) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return err
	}
	if sp, err := s.planSponsored(acct); err != nil || sp {
		return err
	}
	if own, err := s.onOwnBoxes(acct, app); err != nil || own {
		return err
	}
	return &planCapError{msg: capMessage("cli.cap.always_on")}
}

// checkAlwaysOn refuses settings that would keep an app's sidecars awake
// for good (plans 3b; spec §5.2). On its own fleet an app may, but only once
// every existing sidecar runs there too: placing an app does not move its
// sidecar records (Astra plans-3b finding 4).
func (s *Server) checkAlwaysOn(ctx context.Context, acct *Account, app string) error {
	if err := s.checkAlwaysOnCreate(acct, app); !isPlanCap(err) {
		if err != nil {
			return err
		}
		if s.cfg.Releases == nil {
			return nil
		}
		l, _ := s.EffectiveLimits(acct)
		if l == nil {
			return nil
		}
		if sp, err := s.planSponsored(acct); err != nil || sp {
			return err
		}
		recs, err := provision.ListSidecarRecordsStrict(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			return err
		}
		if len(recs) == 0 {
			return nil
		}
		reg, err := openRegistry(s.cfg.Registry)
		if err != nil {
			return err
		}
		for _, rec := range recs {
			own, err := ownsFleet(reg, acct, rec.Region)
			if err != nil {
				return err
			}
			if !own {
				return &planCapError{msg: capMessage("cli.cap.always_on")}
			}
		}
		return nil
	}
	return &planCapError{msg: capMessage("cli.cap.always_on")}
}

// checkSchedule refuses a schedule that would run more often than the
// plan's minimum interval (plans 3b; spec §5.2). Cron lines are held to
// their shortest gap between firings.
func (s *Server) checkSchedule(acct *Account, app string, sc schedule.Schedule) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil || l.MinScheduleSeconds <= 0 {
		return err
	}
	if own, err := s.onOwnBoxes(acct, app); err != nil || own {
		return err
	}
	shortest, err := sc.ShortestInterval()
	if err != nil {
		return err
	}
	if shortest < time.Duration(l.MinScheduleSeconds)*time.Second {
		return &planCapError{msg: capMessage("cli.cap.schedule", l.MinScheduleSeconds/60)}
	}
	return nil
}

// onOwnBoxes reports whether app is placed on one of the account's own
// fleets. Always-on work there costs the deployment nothing, so the
// never-sleep and schedule checks pass for it (Paul, 2026-10-24: always-on
// on your own boxes). New sidecars of a placed app inherit its fleet region;
// existing ones keep theirs, which checkAlwaysOn reads. A console with no
// registry has no fleets, so nothing it serves is on own boxes.
func (s *Server) onOwnBoxes(acct *Account, app string) (bool, error) {
	placement, err := s.store.AppPlacement(acct.ID, app)
	if err != nil {
		return false, err
	}
	if s.cfg.Registry == "" {
		return false, nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return false, err
	}
	if placement == "" {
		if placement, err = s.appPlacement(reg, acct, app); err != nil {
			return false, err
		}
	}
	return ownsFleet(reg, acct, placement)
}

// ownsFleet reports whether placement names a fleet acct itself owns. The
// "fleet/<name>" shape alone proves nothing: fleet names are one namespace
// across accounts, so an unknown or foreign fleet is shared boxes as far as
// a plan is concerned (Astra plans-3b finding 5).
func ownsFleet(reg consoleRegistry, acct *Account, placement string) (bool, error) {
	name, ok := registry.FleetPlacement(placement)
	if !ok {
		return false, nil
	}
	f, err := reg.GetFleet(name)
	if err != nil {
		return false, err
	}
	return f != nil && f.Account == acct.Sqid, nil
}
