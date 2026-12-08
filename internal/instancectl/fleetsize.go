package instancectl

import (
	"net/http"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
)

// FleetEnv names the fleet a box belongs to in /etc/carlos/host.env, which
// carlos-instance-control.service loads (#892 S2, ruling P2). Root-owned
// and written at provisioning: neither a tenant nor the agent sets it. Set,
// root takes fleet sizes within the box's budget (Server.Fleet).
const FleetEnv = "CARLOS_FLEET"

// productionFleetGate is root's fleet gate from its own environment.
func productionFleetGate(getenv func(string) string) cgroup.FleetGate {
	return cgroup.FleetGate{Fleet: getenv(FleetEnv) != "", MemTotal: hostMemTotal}
}

// gvisorUnits is whether this box's units run in the gVisor family, as
// setTier and writeGenDropIn decide it: such a unit takes no fleet size.
func (s *Server) gvisorUnits() bool {
	return s.effectiveSandbox() == execsandbox.EffectiveGVisor
}

// tierAllowed is Server.Fleet's answer for one unit's (or generation's)
// tier on this box.
func (s *Server) tierAllowed(tier cgroup.Limit) error {
	return s.Fleet.GenAllowed(tier, s.gvisorUnits())
}

// parseTierRequest is parseRequest with the tier judged by this box's
// fleet gate: a fleet size the box cannot run is a 400 before any write,
// as a tier that is no size is. A capped worker's own size
// (worker_memory_max) is judged the same way.
func (s *Server) parseTierRequest(r *http.Request, v verbShape) (request, error) {
	req, err := parseRequest(r, v)
	if err != nil {
		return request{}, err
	}
	if v.tier {
		if err := s.tierAllowed(req.tier); err != nil {
			return request{}, err
		}
		if req.workerTier != (cgroup.Limit{}) {
			if err := s.tierAllowed(req.workerTier); err != nil {
				return request{}, err
			}
		}
	}
	return req, nil
}
