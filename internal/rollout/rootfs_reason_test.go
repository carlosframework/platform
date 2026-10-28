package rollout

// Rootfs apps Plan 3, Group R, R2 [pf R2.7]: a release command's failure
// before an overlap swap reaches the scheduler as SwapFailed with a reason
// that starts "release: " (or "release timed out: "). reasonWord reads it
// as the release's own word before its other arms, so the swap.failed
// event and the REASON column say why (RFS-3-C01, C02) with no new code.

import (
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/rolloutwords"
	"github.com/carlosframework/platform/internal/status"
)

func TestReasonWordRelease(t *testing.T) {
	exit := &activator.ReleaseError{Build: "v2", Exit: 1}
	signal := &activator.ReleaseError{Build: "v2", Signal: "9"}
	timeout := &activator.ReleaseError{Build: "v2", TimedOut: true, Took: 10 * time.Minute}
	for text, want := range map[string]string{
		// The texts swap.go's releaseSwapResult builds from a ReleaseError.
		"release: the release command of build v2 exited with status 1": status.ReasonRelease,
		"release: " + exit.Error():                                      status.ReasonRelease,
		"release: " + signal.Error():                                    status.ReasonRelease,
		"release timed out: " + timeout.Error():                         status.ReasonReleaseTimeout,
		"Release: " + exit.Error():                                      status.ReasonRelease,
		// The other arms are unchanged.
		"health check failed":                                               status.ReasonHealth,
		"swap: successor exited during its settle":                          status.ReasonSettle,
		"exited within 10s of becoming healthy":                             status.ReasonExit,
		"staging: digest mismatch":                                          status.ReasonStaging,
		"staging: staged copy no longer matches the digest":                 status.ReasonStaging,
		"version name reused with different content, ship under a new name": status.ReasonReused,
		"GET / answered 500":                                                status.ReasonHealth,
		"":                                                                  status.ReasonHealth,
		// Only a reason that starts with the release's prefix is the
		// release's: an exit that mentions a release elsewhere is an exit.
		"spawn: exited before the release": status.ReasonExit,
	} {
		if got := reasonWord(text); got != want {
			t.Errorf("reasonWord(%q) = %q, want %q", text, got, want)
		}
	}
	// The member-facing phrases (RFS-3-C01, C02), read after "because" in
	// the existing swap.failed event.
	for word, phrase := range map[string]string{
		status.ReasonRelease:        "its release command failed",
		status.ReasonReleaseTimeout: "its release command did not finish in time",
	} {
		if got := rolloutwords.Reason(word); got != phrase {
			t.Errorf("Reason(%q) = %q, want %q", word, got, phrase)
		}
		ev := textSwapFailed("v2", "v1", word)
		if !strings.Contains(ev, phrase) {
			t.Errorf("swap.failed for %q = %q, missing %q", word, ev, phrase)
		}
	}
	if got := textSwapFailed("v2", "v1", reasonWord("release timed out: "+timeout.Error())); !strings.Contains(got, "did not finish in time") {
		t.Errorf("a timed-out release's swap.failed = %q", got)
	}
}
