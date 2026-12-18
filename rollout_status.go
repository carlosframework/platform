package main

// rollout_status.go is `carlos rollout status`: one read of the answer
// `carlos deploy` waits on, for a caller that is not holding that terminal.
// It asks the console and nothing else: a request to the instance's URL
// would wake an asleep one, so whatever only a URL can answer is reported as
// untracked rather than checked.
//
// Three rules hold it together, each in one place:
//   - The rollout has an outcome only when every instance was seen: a list
//     cut short is refused (readRolloutStatus), and one instance without a
//     report to read makes the whole answer unknown or untracked, whatever
//     the others say (unseen, summarizeRollout). Paul, 2026-12-14 (#1974).
//   - A status that could not be read is an error, exit 1, never an outcome
//     (exitCode).
//   - An answer that will not change on its own says so: final is true.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

// rolloutOutcome is the whole rollout's state; rolloutState is one
// instance's.
type rolloutOutcome string

const (
	outcomeSucceeded rolloutOutcome = "succeeded"
	outcomeFailed    rolloutOutcome = "failed"
	outcomeRunning   rolloutOutcome = "running"
	// outcomeUnknown is a report that has not come yet, and may.
	outcomeUnknown rolloutOutcome = "unknown"
	// outcomeNotCurrent is a build its channel does not serve: replaced, or
	// never promoted. The console does not say which, and a build's date
	// cannot (an old build can be promoted again), so neither does this.
	outcomeNotCurrent rolloutOutcome = "not_current"
	// outcomeUntracked is an instance no box will ever report on this way.
	outcomeUntracked rolloutOutcome = "untracked"
)

// The exit codes. 1 and 2 are the CLI's own, an error and a bad command
// line, so no outcome of a deploy is either of them.
const (
	rolloutExitSucceeded  = 0
	rolloutExitNoAnswer   = 1
	rolloutExitAskAgain   = 3
	rolloutExitNotCurrent = 4
	rolloutExitFailed     = 5
)

// What an instance's state says when classifyRollout has no report to read.
const (
	instanceUnreported = "unreported"
	instanceUntracked  = "untracked"
)

const (
	rolloutStatusUsage       = "usage: carlos rollout status --app <a> [--channel <c>] [--host <h>] [--json] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>] [<build>]"
	rolloutCopyNoConsole     = "this reads through a console: sign in with carlos auth login"
	rolloutCopyTruncated     = "%s has more instances than the console lists, so this cannot speak for all of them. Name one with --host"
	rolloutCopyNoChannel     = "%s has no channel %s"
	rolloutCopyChannelErr    = "the console could not read channel %s: %s"
	rolloutCopyNothing       = "%s serves no build yet"
	rolloutCopyNoInstance    = "no instance follows %s, so there is no rollout to report"
	rolloutCopyHostElsewhere = "%s does not follow %s"
	rolloutCopyNotCurrent    = "%s serves %s"
	rolloutCopyFailed        = "%d of %d instances failed or stayed on their last good build"
	rolloutCopyRunning       = "%d of %d instances are still rolling out"
	rolloutCopyUnknown       = "%d of %d instances have no rollout report"
	rolloutCopyUntracked     = "%d of %d instances cannot be followed from here. Check their URLs"
	rolloutCopyStatic        = "a static site has no rollout to report"
	rolloutCopyCopies        = "it runs as copies"
	rolloutCopyNoReport      = "its box does not report rollouts"
	rolloutCopyUnreported    = "its box has not reported on it"
)

// rolloutInstance is one instance in the answer. Host is its identity, what
// --host takes; PublicHost is the host as people see it, where that differs.
type rolloutInstance struct {
	Host       string `json:"host"`
	PublicHost string `json:"public_host,omitempty"`
	Box        string `json:"box,omitempty"`
	State      string `json:"state"`
	Reason     string `json:"reason,omitempty"`
	// busy is a box still working through this app's instances: the
	// instance may be done, the rollout is not.
	busy bool
}

type rolloutStatus struct {
	App        string            `json:"app"`
	Build      string            `json:"build"`
	Channel    string            `json:"channel"`
	State      rolloutOutcome    `json:"state"`
	Final      bool              `json:"final"`
	Reason     string            `json:"reason,omitempty"`
	Serving    string            `json:"serving"`
	PromotedAt string            `json:"promoted_at,omitempty"`
	CheckedAt  string            `json:"checked_at"`
	Instances  []rolloutInstance `json:"instances"`
}

// exitCode is the one mapping from an outcome to its exit status.
func (o rolloutOutcome) exitCode() int {
	switch o {
	case outcomeSucceeded:
		return rolloutExitSucceeded
	case outcomeFailed:
		return rolloutExitFailed
	case outcomeNotCurrent:
		return rolloutExitNotCurrent
	case outcomeRunning, outcomeUnknown:
		return rolloutExitAskAgain
	}
	return rolloutExitNoAnswer
}

// final is whether a caller should stop asking about this rollout: every
// outcome but the two that ask for another look. It is advice, not a promise
// that a later read, of boxes the console can no longer reach, says the same.
func (o rolloutOutcome) final() bool { return o.exitCode() != rolloutExitAskAgain }

func rolloutCommand() *clireg.Node {
	return &clireg.Node{
		Name:     "rollout",
		Audience: clireg.Customer,
		Children: []*clireg.Node{
			noHint(rawErr("status", clireg.Customer, runRolloutStatus)),
		},
		Default:     "status",
		DefaultOn:   clireg.OnAbsent | clireg.OnFlag,
		FallbackErr: func(_, _ []string) error { return &exitError{code: 2, err: errors.New(rolloutStatusUsage)} },
	}
}

func runRolloutStatus(args []string) error {
	fs := flag.NewFlagSet("rollout status", flag.ContinueOnError)
	appName := appFlag(fs, "")
	channel := channelFlag(fs, "the channel the build was promoted to (default: the one carlos deploy would pick)")
	host := fs.String("host", "", "only this instance")
	asJSON := fs.Bool("json", false, "print the status as JSON")
	consoleFlag := consoleOption(fs, "console origin to read through (default: the only logged-in one)")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	fs.Usage = flagUsage(fs, rolloutStatusUsage)
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return exitCode(2)
	}
	if fs.NArg() > 1 {
		return &exitError{code: 2, err: errors.New(rolloutStatusUsage)}
	}
	// Before the session is resolved: at a terminal that may offer a login,
	// which prints.
	out := stdout
	if *asJSON {
		var restore func()
		out, restore = servicesJSONStdout()
		defer restore()
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New(rolloutCopyNoConsole)
	}
	if !*asJSON {
		printUsing(stdout, sess)
	}
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app := resolvedApp(sess, acct, *appName, rolloutStatusUsage)
	st, err := readRolloutStatus(context.Background(), consoleRollout{sess, acct}, rolloutQuery{app: app, build: fs.Arg(0), channel: *channel, host: *host}, time.Now())
	if err != nil {
		return err
	}
	if *asJSON {
		if err := json.NewEncoder(out).Encode(st); err != nil { // one line, as deploy --json's
			return err
		}
	} else {
		printRolloutStatus(out, st)
	}
	if code := st.State.exitCode(); code != 0 {
		return exitCode(code)
	}
	return nil
}

// rolloutSource is what a status is read from: the console in production.
type rolloutSource interface {
	instances(ctx context.Context, app string) (watchList, error)
	channels(ctx context.Context, app string) (apiChannelsResult, error)
	// shipped is nil when build is a release of app.
	shipped(ctx context.Context, app, build string) error
}

type consoleRollout struct {
	sess *apiSession
	acct apiAcct
}

func (r consoleRollout) instances(ctx context.Context, app string) (watchList, error) {
	return r.sess.watchInstanceList(ctx, r.acct, app)
}

func (r consoleRollout) channels(ctx context.Context, app string) (apiChannelsResult, error) {
	return r.sess.channels(ctx, r.acct, app)
}

// shipped asks for the one release. The releases list stops at the newest
// twenty, so a build missing from it may still exist.
func (r consoleRollout) shipped(ctx context.Context, app, build string) error {
	_, err := r.sess.releaseManifestRaw(ctx, r.acct, app, build)
	return err
}

type rolloutQuery struct{ app, build, channel, host string }

// readRolloutStatus answers q from one read of the console. An error is a
// question it could not answer; everything else is in the status.
//
// One gap is the console's: a record it cannot read is left off the list
// without a word, here as in carlos deploy's own watch.
func readRolloutStatus(ctx context.Context, src rolloutSource, q rolloutQuery, now time.Time) (rolloutStatus, error) {
	list, err := src.instances(ctx, q.app)
	if err != nil {
		return rolloutStatus{}, err
	}
	// Before anything is resolved from it: a list cut short can hide an
	// instance, a channel, or the host that was asked for.
	if list.truncated && !listsHost(list, q.host) {
		return rolloutStatus{}, fmt.Errorf(rolloutCopyTruncated, q.app)
	}
	chans, err := src.channels(ctx, q.app)
	if err != nil {
		return rolloutStatus{}, err
	}
	channel, hosts, _, err := deployTargets(list.recs, "binary", q.channel, q.host,
		func() (apiChannelsResult, error) { return chans, nil })
	if err != nil {
		return rolloutStatus{}, err
	}
	ch, err := servingChannel(chans, q.app, channel)
	if err != nil {
		return rolloutStatus{}, err
	}
	st := rolloutStatus{App: q.app, Build: q.build, Channel: channel, Serving: ch.Version, PromotedAt: ch.PromotedAt,
		CheckedAt: now.UTC().Format(time.RFC3339), Instances: []rolloutInstance{}}
	if st.Build == "" {
		st.Build = ch.Version
	}
	// The question first, then the build: a --host on another channel is a
	// mistake whichever build was asked about.
	switch {
	case len(hosts) == 0 && q.host != "":
		return rolloutStatus{}, fmt.Errorf(rolloutCopyHostElsewhere, q.host, channel)
	case len(hosts) == 0:
		return rolloutStatus{}, fmt.Errorf(rolloutCopyNoInstance, channel)
	case ch.Version != st.Build:
		if err := src.shipped(ctx, q.app, st.Build); err != nil {
			return rolloutStatus{}, fmt.Errorf("%s: %w", st.Build, err)
		}
		st.State, st.Reason = outcomeNotCurrent, fmt.Sprintf(rolloutCopyNotCurrent, channel, ch.Version)
	default:
		targeted := make(map[string]bool, len(hosts))
		for _, h := range hosts {
			targeted[h] = true
		}
		for _, rec := range list.recs {
			if targeted[rec.Host] {
				st.Instances = append(st.Instances, readRolloutInstance(rec, st.Build, list.incomplete))
			}
		}
		st.State, st.Reason = summarizeRollout(st.Instances)
	}
	st.Final = st.State.final()
	return st, nil
}

func listsHost(l watchList, host string) bool {
	for _, r := range l.recs {
		if host != "" && r.Host == host {
			return true
		}
	}
	return false
}

// servingChannel is the named channel's row, or why there is none to read.
func servingChannel(res apiChannelsResult, app, channel string) (apiChannel, error) {
	for _, c := range res.Channels {
		switch {
		case c.Channel != channel:
			continue
		case c.Err != "":
			return c, fmt.Errorf(rolloutCopyChannelErr, channel, c.Err)
		case c.Version == "":
			return c, fmt.Errorf(rolloutCopyNothing, channel)
		}
		return c, nil
	}
	return apiChannel{}, fmt.Errorf(rolloutCopyNoChannel, app, channel)
}

// unseen is why rec has no report to judge it by, or "" when it has one. It
// is the one place that decides: untracked is for good, unreported is for
// now. What it calls untracked or unreported is what the deploy watch would
// ask the URL about, or keep undecided.
func unseen(rec apiInstanceRecord, incomplete bool) (state, reason string) {
	r := rec.Rollout
	switch {
	case rec.Kind == "static":
		return instanceUntracked, rolloutCopyStatic
	case rec.DesiredCopies > 1 || len(rec.Copies) > 0:
		return instanceUntracked, rolloutCopyCopies // one report cannot speak for every copy
	case follows(r):
		return "", ""
	case incomplete:
		// The console could not read every box, so a box that declined, or
		// no box at all, may not be the last word on this host.
		return instanceUnreported, watchPendingUnread
	case r != nil:
		return instanceUntracked, rolloutwords.Unavailable(r.Unavailable)
	case rec.Kind != "" && rec.Kind != "instance":
		return instanceUntracked, rolloutCopyNoReport
	}
	return instanceUnreported, rolloutCopyUnreported // a new instance its box has not seen yet
}

// readRolloutInstance is one instance's place in the rollout of build, from
// its box's report, with the deploy watch's own classifyRollout.
func readRolloutInstance(rec apiInstanceRecord, build string, incomplete bool) rolloutInstance {
	in := rolloutInstance{Host: rec.Host}
	if rec.PublicHost != rec.Host {
		in.PublicHost = rec.PublicHost
	}
	r := rec.Rollout
	if r != nil {
		in.Box = r.Box
	}
	if in.State, in.Reason = unseen(rec, incomplete); in.State != "" {
		return in
	}
	state := classifyRollout(r, build)
	in.State, in.busy = string(state), !rolloutSettled(state, r)
	switch state {
	case rolloutFailed:
		in.Reason = rolloutwords.Reason(r.Reason)
	case rolloutHeld:
		in.Reason = fmt.Sprintf(watchHeldTail, stayedOn(r), build)
	case rolloutPending:
		// A pin or a hold on updates is why the build is not installed.
		if r.Installed != build {
			in.Reason = updatesReason(rec.Updates, rec.SettingsDefault)
		}
		if in.Reason == "" {
			in.Reason = pendingReason(r, build)
		}
	}
	return in
}

// summarizeRollout is the whole rollout's outcome. The instances that were
// not seen decide first: untracked, which no later read will change, then
// unreported. Only then is there an outcome to speak of, and it waits for
// the last box. A failure already seen is still in its instance's row.
func summarizeRollout(in []rolloutInstance) (rolloutOutcome, string) {
	running, failed, unreported, untracked := 0, 0, 0, 0
	for _, i := range in {
		switch {
		case i.State == instanceUnreported:
			unreported++
		case i.State == instanceUntracked:
			untracked++
		case i.busy:
			running++
		case i.State == string(rolloutFailed), i.State == string(rolloutHeld):
			failed++
		}
	}
	switch n := len(in); {
	case untracked > 0:
		return outcomeUntracked, fmt.Sprintf(rolloutCopyUntracked, untracked, n)
	case unreported > 0:
		return outcomeUnknown, fmt.Sprintf(rolloutCopyUnknown, unreported, n)
	case running > 0:
		return outcomeRunning, fmt.Sprintf(rolloutCopyRunning, running, n)
	case failed > 0:
		return outcomeFailed, fmt.Sprintf(rolloutCopyFailed, failed, n)
	}
	return outcomeSucceeded, ""
}

func printRolloutStatus(w io.Writer, st rolloutStatus) {
	c := colorFor(w)
	word := strings.ReplaceAll(string(st.State), "_", " ")
	switch st.State {
	case outcomeSucceeded:
		word = c.ok(word)
	case outcomeFailed, outcomeNotCurrent, outcomeUntracked:
		word = c.warn(word)
	}
	fmt.Fprintf(w, "%s %s %s on %s\n", word, st.App, st.Build, st.Channel)
	if st.Reason != "" {
		mutedf(w, "%s\n", st.Reason)
	}
	if len(st.Instances) == 0 {
		return
	}
	t := newTable(w)
	fmt.Fprintln(t, "INSTANCE\tBOX\tSTATE\tREASON")
	for _, in := range st.Instances {
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", cmp.Or(in.PublicHost, in.Host), in.Box, in.State, in.Reason)
	}
	t.Flush()
}
