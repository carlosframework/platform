package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The serve-door build gate (platform mail submission plan, Task 6; spec
// decision 10, test 8.12): while an app's email submission is on, no console
// door may make one of its routes serve a build whose manifest does not
// declare --mail submit. Such a build has no SMTP credential to fall back on
// (the switch removed it), so it would boot unable to send.
//
// Waking is never refused: a box that starts an undeclared build of a
// switched app logs loudly and raises an event instead, at spawn, on every
// launch path (the activator, gap G7 as built; the adopt pass itself does
// not log). A direct-bucket promote with the root key bypasses every
// console door by design; that spawn-time log is the answer there too.

// submissionServeDoors is every console route that changes which build a
// route serves: it writes a channel pointer, an instance's channel, or an
// update pin, mode, major hold, install request or app update policy, or
// creates or rebinds an instance. Each calls judgeServing (the one
// judgement, ruled by Paul, 2026-11-14) under the app lock, immediately
// before it writes, with what the route would serve afterwards.
// TestSubmissionGateCoversEveryServeDoor drives each one, and fails when a
// route that reaches a serve writer is in neither this list nor
// submissionUngatedServeDoors.
var submissionServeDoors = []string{
	// A channel pointer: the promoted version.
	"POST /api/cli/apps/{account}/{app}/promote",
	"POST /a/{sqid}/apps/{app}/promote",
	// A new canary channel: the version it is created at. A route may
	// already follow canary/<name> (attach-then-create).
	"POST /a/{sqid}/apps/{app}/canary",
	// A rollback: History[0], judged under the pointer's own CAS read
	// (submissionSelectionGuard).
	"POST /api/cli/apps/{account}/{app}/rollback",
	"POST /a/{sqid}/apps/{app}/rollback",
	// A fast-track: the head whose bake it waives, which boxes then adopt at
	// once, judged under the pointer's CAS read.
	"POST /a/{sqid}/apps/{app}/fasttrack",
	// A confirmed proposal (promote, fast-track or route channel move): each
	// executor gates as its direct door does, at execution time, so a
	// proposal made before the switch went on is judged as it stands now.
	"POST /a/{sqid}/apps/{app}/pending/{id}/confirm",
	// An instance's channel: the new channel's head, or its pin when it has
	// one (a pin outlives a move).
	"POST /api/cli/apps/{account}/{app}/instances/{host}/channel",
	// An instance's pin, updates mode or major hold: the pin, else the
	// channel head (submissionUpdatesRefusal).
	"PUT /api/cli/apps/{account}/{app}/instances/{host}/updates",
	"POST /a/{sqid}/apps/{app}/instances/{host}/updates",
	// Install now: the channel head (an install request is refused on a
	// pinned instance before this gate is reached).
	"POST /api/cli/apps/{account}/{app}/instances/{host}/updates/install",
	"POST /a/{sqid}/apps/{app}/instances/{host}/updates/install",
	// The app's update policy: a default that releases a hold judges the
	// head of every channel the app's unpinned instances follow; a new
	// default channel judges its head.
	"PUT /api/cli/apps/{account}/{app}/updates",
	// The instances manifest's channel, which every minted route follows:
	// its head.
	"PUT /api/cli/apps/{account}/{app}/instances-manifest",
	// A new instance (and a seed or import, which create through it): its
	// channel's head, and the environment it binds.
	"POST /api/cli/apps/{account}/{app}/instances",
	// A rebind: the environment an instance is moved into (ruled by Paul,
	// 2026-11-14).
	"PATCH /api/cli/apps/{account}/{app}/instances/{host}",
}

// submissionUngatedServeDoors are routes that reach a serve writer and are
// deliberately not gated, each with its reason. The guard test treats them
// as decided; a route in neither list fails it.
var submissionUngatedServeDoors = map[string]string{
	"POST /a/{sqid}/apps/{app}/pipeline": "reaches the writers only through proposeThenExecute's " +
		"dispatch, and this door proposes kindPolicy (the pipeline), never a pointer, channel or pin; " +
		"the executors that do write are gated, behind the confirm door",
	"POST /a/{sqid}/apps/{app}/domains/attach": "a first route it declares is Kind static, which runs " +
		"no process, so no build it serves can send mail",
	"POST /api/cli/apps/{account}/{app}/domains": "a first route it declares is Kind static, which runs " +
		"no process, so no build it serves can send mail",
	// Pointing a bought domain (domainpoint.go) attaches its apex and www
	// through attachDomain, the attach doors' own core.
	"POST /a/{sqid}/apps/{app}/domains/point": "reaches the writers only through attachDomain, as the attach " +
		"door does: a first route it declares is Kind static, which runs no process, so no build it serves can send mail",
	"POST /api/cli/apps/{account}/{app}/domains/point": "reaches the writers only through attachDomain, as the attach " +
		"door does: a first route it declares is Kind static, which runs no process, so no build it serves can send mail",
	"POST /api/cli/apps/{account}/{app}/platform-host": "it builds the create body itself with Kind static " +
		"and refuses a channel whose head is not a static site, so the route it mints runs no process and " +
		"no build it serves can send mail; its write is the instance-create handler's, which still calls " +
		"judgeServing under the app lock, and that judgement passes a static record (servingRecord)",
}

// Not serve doors, and so in neither list (the guard finds none of them
// reaching a serve writer):
//   - channels/resign re-signs the pointer's own version and history; the
//     served build does not change.
//   - the replica coordinator, release and deploy doors re-arm or record a
//     deploy of the build the channel already names.
//   - system update and rollback move the platform's own components, never
//     an app's build.
//   - the demo publish and claim jobs promote demo apps from a background
//     job, not a route; a demo app has no declared mail.

func submissionUnreadable() *doorRefusal {
	return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.BuildUnreadable}
}

// submissionSwitched reads whether acct/app's email submission is on. A
// read error is a refusal, never "off".
//
// It reads the app sender object alone, as the agent's switch cache and
// the mailer do (mailwire.SenderKey, decoded as mailwire.SenderView): the
// switch is only ever written there, so an absent object is off. That is
// one GET a serve door, not mail.GetSender's two for an app with no
// sender object (its fallback to the legacy email.json; perf budget,
// Task 6 review).
func (s *Server) submissionSwitched(ctx context.Context, acct, app string) (bool, *doorRefusal) {
	if s.cfg.Releases == nil {
		return false, nil
	}
	key := mailwire.SenderKey(acct, app, mailwire.SenderAppID)
	body, _, err := s.cfg.Releases.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	var v mailwire.SenderView
	if err == nil {
		err = json.Unmarshal(body, &v)
	}
	if err != nil {
		log.Printf("console: submission gate %s/%s: read %s: %v", acct, app, key, err)
		return false, submissionUnreadable()
	}
	return v.Submission != nil && v.Submission.On, nil
}

// servingChange is what a serve, create or rebind door is about to write,
// as judgeServing reads it: any of the fields, each judged as below.
type servingChange struct {
	// version is a build a channel pointer is about to name (a promote, a
	// canary, a rollback's or fast-track's selected version).
	version string
	// channel is a channel a route is about to follow, or adopt the head
	// of (an instance install, the instances manifest's channel).
	channel *string
	// record is a record as it is about to be written (a create, a channel
	// move): the build it serves, its pin else its channel's head, and the
	// environment it binds. Only an instance (Kind instance) runs a process.
	record *provision.Record
	// updates is an update-settings change from updates[0] to updates[1],
	// judged only when it can make the route adopt a build (a new or
	// cleared pin, a release from manual, a different major).
	updates *[2]provision.Record
	// policy is an app update policy change and the instances manifest's
	// channel change.
	policy *servingPolicy
	// env is an environment an existing instance is about to be bound to (a
	// rebind).
	env *string
}

// servingPolicy is an app-wide policy change: the update policy from before
// to next, and the instances manifest's channel from channel to nextChannel.
type servingPolicy struct {
	before, next         provision.UpdatePolicy
	channel, nextChannel string
}

// judgeServing is the one judgement every serve, create and rebind door
// makes (ruled by Paul, 2026-11-14, the one-working-channel family: one
// invariant, enforced in one place), under the app lock, immediately before
// its write. While acct/app's email submission is on, every instance must
// keep a working mail channel: the build it would serve declares
// --mail submit, and an owned environment it binds holds the app's From.
// The app lock is the one the switch door holds (beginCopiesMutation), so
// no switch-on can land between this judgement and the write; a caller that
// does not hold it is refused (a programming error, logged), never judged.
// That assertion is a detector, not a proof: keyedLocks.held sees a hold by
// any request, not this one's (Go names no goroutine, and the doors take
// the lock without a context to carry a token), so it catches a caller
// without the lock whenever no other request holds it. The proof is the
// guard tests: TestServingJudgedUnderTheLockBeforeEveryWrite requires each
// door's judgement and write to share one hold.
//
// It answers nil when the switch is off, or when every part of c passes;
// otherwise the 409 that names the remedy, or a 502 when a read it needs
// fails: an unconfirmed build is never let through.
func (s *Server) judgeServing(ctx context.Context, acct, app string, c servingChange) *doorRefusal {
	if !s.appLocks.held(acct + "/" + app) {
		log.Printf("console: submission gate %s/%s: judged without the app lock", acct, app)
		return &doorRefusal{Status: http.StatusInternalServerError, Msg: submissionCopy.NotSerialised}
	}
	if s.servingJudged != nil {
		s.servingJudged(acct, app)
	}
	switched, ref := s.submissionSwitched(ctx, acct, app)
	if ref != nil || !switched {
		return ref
	}
	if c.version != "" {
		if ref := s.submissionDeclaredRefusal(ctx, acct, app, c.version); ref != nil {
			return ref
		}
	}
	if c.channel != nil {
		if ref := s.submissionHeadRefusal(ctx, acct, app, *c.channel); ref != nil {
			return ref
		}
	}
	if c.record != nil {
		if ref := s.servingRecord(ctx, acct, app, *c.record); ref != nil {
			return ref
		}
	}
	if u := c.updates; u != nil {
		rec, next := u[0], u[1]
		releases := next.Pin != rec.Pin ||
			(rec.Updates == release.UpdatesManual && next.Updates != release.UpdatesManual) ||
			!sameMajor(rec.Major, next.Major)
		if releases {
			if ref := s.servingRecord(ctx, acct, app, next); ref != nil {
				return ref
			}
		}
	}
	if p := c.policy; p != nil {
		if p.nextChannel != p.channel {
			if ref := s.submissionHeadRefusal(ctx, acct, app, p.nextChannel); ref != nil {
				return ref
			}
		}
		if (p.before.DefaultUpdates == release.UpdatesManual && p.next.DefaultUpdates != release.UpdatesManual) ||
			!sameMajor(p.before.DefaultMajor, p.next.DefaultMajor) {
			if ref := s.servingRoutes(ctx, acct, app); ref != nil {
				return ref
			}
		}
	}
	if c.env != nil {
		if ref := s.servingEnvironment(ctx, acct, app, *c.env); ref != nil {
			return ref
		}
	}
	return nil
}

// submissionDeclaredRefusal is judgeServing's manifest read: version's
// manifest must declare --mail submit ("" serves nothing).
func (s *Server) submissionDeclaredRefusal(ctx context.Context, acct, app, version string) *doorRefusal {
	if version == "" {
		return nil
	}
	m, err := release.GetManifest(ctx, s.cfg.Releases, acct, app, version)
	if err != nil {
		log.Printf("console: submission gate %s/%s: read manifest %s: %v", acct, app, version, err)
		return submissionUnreadable()
	}
	if m.Mail == "submit" {
		return nil
	}
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(submissionCopy.BuildUndeclared, app, app)}
}

// submissionSelectionGuard is judgeServing as a checkTarget for a pointer
// write that selects its target under its own CAS (a rollback's History[0],
// a fast-track's head): it judges the very version the write will sign,
// under the app lock the door holds. Its refusal is a
// *statelessSelectionError, which those doors already answer with the
// refusal's status and words.
func (s *Server) submissionSelectionGuard(ctx context.Context, acct, app string) func(string) error {
	return func(version string) error {
		if ref := s.judgeServing(ctx, acct, app, servingChange{version: version}); ref != nil {
			return &statelessSelectionError{ref}
		}
		return nil
	}
}

// submissionHeadRefusal judges channel's head: the version a route on it
// serves. A channel with no pointer serves nothing, so there is nothing to
// refuse.
func (s *Server) submissionHeadRefusal(ctx context.Context, acct, app, channel string) *doorRefusal {
	if channel == "" {
		return nil // a channel-less record is skipped by reconcile, never served
	}
	head, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct, app, channel)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		log.Printf("console: submission gate %s/%s: read channel %s: %v", acct, app, channel, err)
		return submissionUnreadable()
	}
	return s.submissionDeclaredRefusal(ctx, acct, app, head.Version)
}

// servingRecord judges a record as it is about to be written, for a
// switched app: the build it would serve once a box applies it (its pin,
// else its channel's head; under a major hold the root picks the newest
// build inside the major, which the console cannot name, so the head, the
// build that hold releases to, is judged and the box's loud log covers an
// older one), and the environment it binds. A record that runs no process
// (a static or service route) sends no mail and passes.
func (s *Server) servingRecord(ctx context.Context, acct, app string, rec provision.Record) *doorRefusal {
	if rec.KindOrDefault() != "instance" {
		return nil
	}
	if rec.Pin != "" {
		if ref := s.submissionDeclaredRefusal(ctx, acct, app, rec.Pin); ref != nil {
			return ref
		}
	} else if ref := s.submissionHeadRefusal(ctx, acct, app, rec.Channel); ref != nil {
		return ref
	}
	return s.servingEnvironment(ctx, acct, app, rec.Environment)
}

// servingRoutes judges the head of every channel the app's unpinned
// instances follow: the builds an app-wide policy change that releases a
// hold lets them adopt. Unreadable records refuse.
func (s *Server) servingRoutes(ctx context.Context, acct, app string) *doorRefusal {
	recs, unreadable, err := s.listRecordsStrict(ctx, acct, app, submissionRecordMax)
	if err != nil || len(unreadable) > 0 {
		if err != nil {
			log.Printf("console: submission gate %s/%s: records: %v", acct, app, err)
		}
		return submissionUnreadable()
	}
	seen := map[string]bool{}
	for _, rec := range recs {
		if rec.Pin != "" || seen[rec.Channel] {
			continue
		}
		seen[rec.Channel] = true
		if ref := s.submissionHeadRefusal(ctx, acct, app, rec.Channel); ref != nil {
			return ref
		}
	}
	return nil
}

// servingEnvironment judges an environment an instance of a switched app
// is about to bind (P2-4, ruled 2026-11-14): an owned environment's bundle
// stands alone (it inherits nothing from the default bundle), so it must
// hold the app's From for an instance there to send; one created while the
// From could not be delivered does not, and the door refuses with the
// remedy. The default bundle (env "") and an unowned environment, which
// inherits the default's, get their From from the switch itself. A read
// that fails refuses.
func (s *Server) servingEnvironment(ctx context.Context, acct, app, env string) *doorRefusal {
	if env == "" {
		return nil
	}
	m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, acct, app, env)
	if err != nil {
		log.Printf("console: submission gate %s/%s: read environment %s: %v", acct, app, env, err)
		return submissionEnvironmentUnreadable()
	}
	if !found || !m.Owned() {
		return nil
	}
	sn, _, err := mail.GetSender(ctx, s.cfg.Releases, acct, app, mail.SenderAppID)
	if err != nil || sn == nil || sn.Declared == nil {
		log.Printf("console: submission gate %s/%s: read sender: %v", acct, app, err)
		return submissionEnvironmentUnreadable()
	}
	mf, err := mail.MailFromName(sn.Declared.EnvPrefix)
	if err != nil {
		return submissionEnvironmentUnreadable()
	}
	if v, ok := m.Vars[mf]; ok && v.Kind == "env" && v.Value == sn.Declared.From {
		return nil
	}
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(submissionCopy.EnvironmentNoFrom, app, env, app)}
}

// submissionEnvironmentUnreadable is servingEnvironment's answer when it
// could not read what it judges.
func submissionEnvironmentUnreadable() *doorRefusal {
	return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.EnvironmentUnreadable}
}
