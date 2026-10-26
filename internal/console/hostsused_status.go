package console

import (
	"log"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

// hostsUsedStatus is GET /api/cli/system/hosts-used/status: the history's
// mode, how many hostnames it has recorded (counted by listing the prefix,
// a page per 1,000 keys; an operator action, never polled), the closed
// fleets and the floor.
type hostsUsedStatus struct {
	Mode   string                `json:"mode"`
	Marks  int                   `json:"marks"`
	Closed []string              `json:"closed,omitempty"`
	Floor  *provision.HostsFloor `json:"floor,omitempty"`
}

// handleAPIHostsUsedStatus answers the status. apiSystemRoller, like the
// other system doors. It writes nothing.
func (s *Server) handleAPIHostsUsedStatus(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	ctx := r.Context()
	fail := func(msg string, err error) {
		log.Printf("console: hosts used status: %s (%v)", msg, err)
		jsonError(w, http.StatusBadGateway, msg)
	}
	st, err := s.hostsState(ctx)
	if err != nil {
		fail("could not read the hostname history's mode. Try again.", err)
		return
	}
	keys, err := s.cfg.Releases.List(ctx, provision.HostsUsedPrefix)
	if err != nil {
		fail("could not list the hostname history. Try again.", err)
		return
	}
	out := hostsUsedStatus{Mode: st.Mode, Closed: st.Closed}
	for _, k := range keys {
		if host, ok := strings.CutSuffix(strings.TrimPrefix(k, provision.HostsUsedPrefix), ".json"); ok && provision.HostsUsedKey(host) == k {
			out.Marks++
		}
	}
	if out.Floor, _, err = provision.ReadHostsFloor(ctx, s.cfg.Releases); err != nil {
		fail("could not read the hostname history's floor. Try again.", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
