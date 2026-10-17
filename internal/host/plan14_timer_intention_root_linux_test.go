//go:build linux && rootrunner

package host

import (
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/rootstate"
)

func TestPlan14TimerIntentionRootRunner(t *testing.T) {
	plan14TimerIntention(t, func(t *testing.T) rootstate.Store {
		state, err := rootstate.Open(filepath.Join(generationRootRunnerDir(t), "authority"), true, false)
		if err != nil {
			t.Fatal(err)
		}
		return state
	})
}

func TestPlan14TimerRetirementRootRunner(t *testing.T) {
	generationRootRunnerDir(t)
	TestPlan14GenerationTimerRetirement(t)
}
