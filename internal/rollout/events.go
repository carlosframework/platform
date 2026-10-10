package rollout

import (
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/status"
)

// EventCode is a rollout event's stable internal name (spec §9.4). The codes
// are what the journal and tests key on. The member-facing texts below are
// DRAFTS: plan 6 rewrites every one of them through copy review, and the
// CARLOS_SWAP flag stays off outside dev until it has.
type EventCode string

const (
	EvSwapping       EventCode = "swap.started"
	EvSwapped        EventCode = "swap.done"
	EvSwapFailed     EventCode = "swap.failed"
	EvSwapDown       EventCode = "swap.down"
	EvCohortHalted   EventCode = "cohort.halted"
	EvFallbackServed EventCode = "fallback.served"
	EvConfigPending  EventCode = "config.pending"
	EvStagingRefused EventCode = "staging.refused"
)

// reasonWord turns an attempt's diagnostic text (SwapResult.Reason, an error)
// into one of status's reason words (status.Reason*, the one vocabulary the
// events and the status report share), so no free text, which can name paths
// and internals, reaches a member-facing surface. The raw text goes to the
// operator log instead. Anything unrecognised is a failed health check: the
// swap's checks are the health check, the settle and the exit watch, and the
// health check is the one a spawn or start error also fails.
func reasonWord(text string) string {
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "reused"):
		return status.ReasonReused
	case strings.Contains(t, "staging"), strings.Contains(t, "staged"), strings.Contains(t, "digest"):
		return status.ReasonStaging
	case strings.Contains(t, "settle"):
		return status.ReasonSettle
	case strings.Contains(t, "exited"):
		return status.ReasonExit
	}
	return status.ReasonHealth
}

func textSwapping(build string, cause activator.Cause) string {
	return "swapping to build " + build + " (" + string(cause) + ")"
}

// textSwapped carries the retiring generation's drain time (spec §9.4).
func textSwapped(build string, drain time.Duration) string {
	return "swapped to build " + build + ". the previous build drained in " + drain.Round(100*time.Millisecond).String()
}

// textSwapFailed's reason is a reason word (reasonWord), never raw text.
func textSwapFailed(build, serving, reason string) string {
	return "swap to build " + build + " failed: " + reason + ". still serving build " + serving
}

func textSwapDown(build string) string {
	return "build " + build + " failed in hold mode. the instance stays down until it is rolled back with carlos rollback"
}

// textCohortHalted names the box (spec §9.4); the event sink already
// carries the account, the app and the host. reason is a reason word.
func textCohortHalted(build, box, reason string) string {
	return "rollout of build " + build + " halted on box " + box + ": " + reason
}

func textFallback(failed, good string) string {
	return "build " + failed + " failed to start. served build " + good + " instead"
}

// textConfigPending's reason is a reason word.
func textConfigPending(reason string, wait time.Duration) string {
	return "config delivered, not active: " + reason + ". trying again in " + wait.String()
}

func textStagingRefused(build string) string {
	return "build " + build + " is not staged correctly on this box. asked for it to be staged again"
}
