package host

import (
	"strings"

	"github.com/carlosframework/platform/internal/status"
)

// systemChannelEnv is the box's platform channel: canary or stable. Set in
// host.env, read through the getenv seam like every other CARLOS_* value;
// the ROOT apply reads it from its own unit environment, never from the
// agent's request (spec §6 step 2).
const systemChannelEnv = "CARLOS_SYSTEM_CHANNEL"

func systemChannel(getenv func(string) string) string {
	if c := strings.TrimSpace(getenv(systemChannelEnv)); c != "" {
		return c
	}
	return "stable"
}

// systemStateProbe is root's result.json as the heartbeat carries it, or nil
// when this box has never been asked to update.
func systemStateProbe(optDir string) *status.SystemState {
	r, err := readSystemResult(optDir)
	if err != nil || r == nil {
		return nil
	}
	return &status.SystemState{Channel: r.Channel, Version: r.Version, PromotedAt: r.PromotedAt, Outcome: r.Outcome, Reason: r.Reason, At: r.At}
}
