// Package rolloutwords holds every member-facing phrase about a rollout:
// the causes of an attempt (zero-downtime spec §6.3), the reasons a build
// failed, the short states `carlos instances list` and the console show
// (§9.1, §9.2), and the events a box writes to the platform log stream
// (§9.4). One home, so the CLI, the console and the box never word one fact
// two ways. Every string here is approved copy, pinned by the zero-downtime
// copy record (docs/superpowers/plans/2026-10-07-zero-downtime-deploys-6-copy.json).
//
// A leaf: it imports nothing of this repo's, so the rollout manager and the
// activator can use it without an import cycle.
package rolloutwords

import (
	"fmt"
	"sort"
)

// causes are the attempt causes of spec §6.3, as a member reads them.
var causes = map[string]string{
	"release": "new release",
	"install": "installed by hand",
	"retry":   "retry",
	"restart": "carlos restart",
	"config":  "config change",
}

// Cause renders an attempt's cause. One this binary does not know is shown
// as its own word, never dropped.
func Cause(c string) string {
	if p, ok := causes[c]; ok {
		return p
	}
	return c
}

// reasons are the box's failure words, read after "because".
var reasons = map[string]string{
	"health":  "it did not answer its health check within 30 seconds",
	"settle":  "it stopped within 10 seconds of answering its health check",
	"exit":    "it exited before it was ready",
	"staging": "the copy on the box did not match the release",
	"reused":  "this version name was shipped twice with different content, so ship it under a new name",
	// Rootfs apps Plan 3, Group R: a build whose release command failed,
	// and one whose release command ran past its timeout.
	"release":         "its release command failed",                 // RFS-3-C01
	"release-timeout": "its release command did not finish in time", // RFS-3-C02
}

const reasonUnknown = "it failed (%s)"

// Reason renders a failure word. One this binary does not know still says
// the build failed, and carries the box's own word for it.
func Reason(r string) string {
	if p, ok := reasons[r]; ok {
		return p
	}
	return fmt.Sprintf(reasonUnknown, r)
}

// Known reports whether r is a failure word this binary words itself, so a
// caller that must not show the box's own word can tell (signin gate census
// finding 3).
func Known(r string) bool {
	_, ok := reasons[r]
	return ok
}

// Phrases is every failure word's phrase this binary knows, sorted: the
// closed set a sign-in watch may print as a failure (signin gate ruling R22).
func Phrases() []string {
	out := make([]string, 0, len(reasons))
	for _, p := range reasons {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Event formats (spec §9.4), one per text function in internal/rollout/events.go
// plus the bounce. TestVerbsAreWhereTheCallersPutThem pins each verb count.
const (
	// Emitted for every attempt, overlap, hold and a socketless worker's
	// stop-then-start alike (rollout's execute and executeWorker), so it
	// says nothing about the mode (Astra plan 6 R1 #8).
	EventSwapping       = "starting build %s (%s)"
	EventSwapped        = "now serving build %s. The previous build finished its requests and stopped in %s"
	EventSwapFailed     = "build %s did not take over, because %s. Still serving build %s"
	EventHoldDown       = "build %s failed and nothing is serving. This app swaps in hold mode, so nothing falls back by itself. Roll back with carlos rollback"
	EventCohortHalted   = "rollout of build %s stopped on box %s, because %s. Instances on that box that have not served it stay on their last good build"
	EventFallbackServed = "build %s failed to start, so the last good build, %s, is serving instead"
	EventConfigPending  = "new config reached this box but is not in use yet, because %s. Trying again in %s"
	EventStagingRefused = "build %s is not staged correctly on this box, so the box asked for it to be staged again"
	EventBounceInstance = "instance restarting (%s)"
	EventBounceSidecar  = "sidecar restarting (%s)"
)

// The rootfs refusal event (rootfs apps Plan 3 Task 7), approved in the
// rootfs copy deck (docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md):
// a rootfs instance this box refused before its lease. The event is filled
// with one of the reasons below.
const (
	EventRootfsRefused   = "this box cannot run the instance: %s" // RFS-3-C12
	RootfsRefusedUnarmed = "overlap swaps are not armed here"     // RFS-3-C14, fills RFS-3-C12
)

// The resident restart event (rootfs apps Plan 3 Task 8), approved in the
// same deck: an always-on rootfs instance whose process exited or lost its
// lease, filled with the delay before it is started again.
const EventResidentExited = "instance exited. starting it again in %s" // RFS-3-C11

// The release command's events (rootfs apps Plan 3, Group R), approved in
// the same deck: a rootfs build's release process (a database migration)
// run on this box from the new image before the build serves. Each is
// filled with the build first. C05 to C07 are also ReleaseError's text,
// the reason a failed wake or swap carries.
const (
	EventReleaseStarted   = "running the release command of build %s"                                                                                      // RFS-3-C03
	EventReleaseDone      = "the release command of build %s finished in %s"                                                                               // RFS-3-C04
	EventReleaseFailed    = "the release command of build %s exited with status %d"                                                                        // RFS-3-C05
	EventReleaseSignal    = "the release command of build %s was ended by signal %s"                                                                       // RFS-3-C06
	EventReleaseTimedOut  = "the release command of build %s did not finish within %s, so it was stopped"                                                  // RFS-3-C07
	EventReleaseLeaseLost = "the release command of build %s was stopped because this box no longer holds the instance. it runs again on the next attempt" // RFS-3-C29
)

// A rootfs instance's worker events (rootfs apps Plan 3, Group W),
// approved in the same deck: a worker the build declares beside web,
// filled with the worker's name first. C09's status is the exit code, or
// 128 plus the signal's number for a signal's end; its delay is the wait
// before the restart, formatted as C11's is. C35 (approved 2026-10-30,
// Task 11 end-to-end) is C09 for an exit with no status to tell.
const (
	EventWorkerStarted       = "worker %s started"                                          // RFS-3-C08
	EventWorkerExited        = "worker %s exited with status %d. starting it again in %s"   // RFS-3-C09
	EventWorkerCrashLoop     = "worker %s keeps exiting. it is started again once a minute" // RFS-3-C10
	EventWorkerExitedUnknown = "worker %s exited. starting it again in %s"                  // RFS-3-C35
)

// States: the REASON column of `carlos instances list` (spec §9.1).
// StateHeldBecause is StateHeld when the box says why, filled with
// Reason's phrase (zdd.state.held-because, approved 2026-10-30).
const (
	StateHeld          = "held: build %s failed on this box"
	StateHeldBecause   = "held: build %s failed on this box, because %s"
	StateRollingOut    = "rolling out"
	StateAsleep        = "starts %s on its next request"
	StateConfigPending = "config delivered, not active"
)

const unavailableDeclined = "its box cannot run two builds side by side, so it restarts instances the old way"

// unavailablePhrases are the member-facing reasons a box cannot run zero-downtime deploys,
// keyed by the codes in status.RolloutReport.Unavailable.
var unavailablePhrases = map[string]string{
	"no-cgroup-delegation":    unavailableDeclined,
	"no-generation-control":   unavailableDeclined,
	"generations-off":         unavailableDeclined,
	"host-claims-on":          unavailableDeclined,
	"cgroup-placement-failed": unavailableDeclined,
	"no-deploy-store":         "its box cannot start instances: the deploy store is unavailable",
	"no-release-key":          "its box cannot start instances: the release key is unavailable",
	"failure-book-unreadable": "its box cannot start instances: its record of failed builds cannot be read",
}

const unavailableUnknown = "its box reports a rollout problem (%s)"

// Unavailable is the member-facing phrase for a box's
// RolloutReport.Unavailable code. An unknown code (a newer box) reads
// through unavailableUnknown with the code itself.
func Unavailable(code string) string {
	if p, ok := unavailablePhrases[code]; ok {
		return p
	}
	return fmt.Sprintf(unavailableUnknown, code)
}

// UnavailableDeclines reports whether code is one under which the box
// declined CARLOS_SWAP=overlap and runs today's stop-then-start paths. An
// unknown code (a newer box) is not: a reader must not assume its instances
// are safe to wake.
func UnavailableDeclines(code string) bool {
	switch code {
	case "no-cgroup-delegation", "no-generation-control", "generations-off", "host-claims-on", "cgroup-placement-failed":
		return true
	default:
		return false
	}
}

// UnavailableRefuses reports whether code is one under which the box
// refuses every managed start (as opposed to running today's paths).
func UnavailableRefuses(code string) bool {
	switch code {
	case "no-deploy-store", "no-release-key", "failure-book-unreadable":
		return true
	default:
		return false
	}
}
