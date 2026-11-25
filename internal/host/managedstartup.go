package host

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/hostenv"
)

// agentStartup is RunAgent's one managed/BYO decision (Astra R2 P2-2),
// made at the entry before any fatal group preflight. A managed box has a
// join and never reads group configuration: any group configuration on it
// (a marker present or uninspectable, CARLOS_BOX_REFERENCE=group,
// CARLOS_GROUP_ADMISSION=1) is the refused path, so the edge, status and
// probes stay up with every admission predicate closed. A BYO box keeps
// the existing group validation and its fatal behaviour exactly.
type agentStartup struct {
	join      *managedJoin         // nil: BYO
	groupBoot *hostenv.GroupConfig // BYO only
}

// armedAgentStartup carries RunAgent's decision into runAgent.
var armedAgentStartup atomic.Pointer[agentStartup]

// agentManaged reports whether this agent process decided, at its entry,
// that it runs on a managed box. Group-configuration consumers ask it so
// the one decision governs them as well (groupReferenced,
// groupMarkerPresent): on a managed box any group configuration is the
// refused path's business alone. False outside the agent (no decision).
func agentManaged() bool {
	s := armedAgentStartup.Load()
	return s != nil && s.join != nil
}

// decideAgentStartup is that decision for the box at root, with the group
// marker at marker. An error is BYO group preflight's, which the caller
// treats as fatal exactly as before; a managed box never returns one.
func decideAgentStartup(ctx context.Context, root, marker string, getenv func(string) string, door managedAdmissionDoor, logf func(string, ...any)) (agentStartup, error) {
	if j := newManagedJoinAt(ctx, root, door, logf); j != nil {
		if why := managedGroupConfiguration(getenv, marker); why != "" {
			j.refuse(why)
		}
		return agentStartup{join: j}, nil
	}
	g, err := loadGroupConfigurationAt(getenv, marker)
	if err != nil {
		return agentStartup{}, err
	}
	if g != nil {
		if _, _, _, err = groupBootEvidence(*g); err != nil {
			return agentStartup{}, err
		}
	}
	return agentStartup{groupBoot: g}, nil
}

// managedGroupConfiguration names the group configuration a managed box
// carries, or "" for none. Nothing is parsed: on a managed box any of it
// is refused, never validated.
func managedGroupConfiguration(getenv func(string) string, marker string) string {
	var found []string
	if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
		found = append(found, "a group marker at "+marker)
	}
	// The raw value, not groupReferenced: this is the decision itself.
	if strings.TrimSpace(getenv(hostenv.BoxReference)) == hostenv.GroupReference {
		found = append(found, hostenv.BoxReference+"="+hostenv.GroupReference)
	}
	if getenv("CARLOS_GROUP_ADMISSION") == "1" {
		found = append(found, "CARLOS_GROUP_ADMISSION=1")
	}
	if len(found) == 0 {
		return ""
	}
	return "this managed box carries group configuration (" + strings.Join(found, ", ") + "), which managed boxes do not support. remove it from host.env and /etc/carlos"
}

// managedEntryEnv hides the group box reference from the agent entry on a
// managed box, which never waits for a group reference to resolve.
func managedEntryEnv(getenv func(string) string) func(string) string {
	return func(k string) string {
		if k == hostenv.BoxReference {
			return ""
		}
		return getenv(k)
	}
}
