package host

import (
	"context"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/egressname"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// egressStatusTimeout bounds the status tick's GET /egress to root.
const egressStatusTimeout = 5 * time.Second

// egressStatusReader is root's GET /egress; *instancectl.Client satisfies it.
type egressStatusReader interface {
	EgressStatus(context.Context) (instancectl.EgressStatus, error)
}

// egressStatusErrs counts the status tick's failed GET /egress in a row,
// so a root that stays unreachable logs once and then hourly.
var egressStatusErrs atomic.Int64

// egressStatusProbe is the box snapshot's per-host egress read-back (#328,
// spec §4.4): root's last report for each host this box lists, as root
// read it back from systemd, so the console shows what is in force.
//
// Before claims the agent is the one that verifies an app's policy (plan
// 1), and on a policy it cannot use it empties the row's column, so root
// only ever sees no allow. agentStates (provision.PolicyReadStates) puts
// the agent's word back: an instance row whose "<account>/<app>" has an
// entry, and whose root report has no State, gets State "unreadable",
// "unverifiable" or "expired". Root's own State and Detail stand as root
// sent them.
//
// Under claims (ruling 9) root reports under_claims for every slice it
// asserts; that is published only for a row that carries an allow, so an
// operator who granted one sees why it is not in force and a box with no
// policy publishes nothing new. A host with nothing to say (no address
// held, none refused, no state) is left out, and so is a host the box no
// longer lists.
//
// Root keeps a host's last report after the host stops, and a host name can
// be given to another tenant (final review F3). So a report root asserted
// from a row of another account or app than the host's row now is dropped
// here, as if root had none; a report with no tenant (root read no row, or
// claims are on) is published with no tenant, which operator views show and
// members never see. Every other entry carries the row's tenant
// (release.RouteAccount, as the rollout report does) for the console to
// check against the instance it shows.
//
// A nil c (no control channel on this box), or a failed read, is nil: not
// reported, which is not the same as nothing allowed. The read is root's
// local socket, with a 5 s timeout: no store request.
func egressStatusProbe(c egressStatusReader, rows []registry.Route, agentStates map[string]string) map[string]status.HostEgress {
	if c == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), egressStatusTimeout)
	defer cancel()
	st, err := c.EgressStatus(ctx)
	if err != nil {
		if n := egressStatusErrs.Add(1); n == 1 || n%12 == 0 {
			log.Printf("agent: status tick: egress read-back (#%d): %v", n, err)
		}
		return nil
	}
	egressStatusErrs.Store(0)
	names := egressNameStates(rowNames(rows))

	var out map[string]status.HostEgress
	for _, rt := range rows {
		rep := st.Hosts[rt.Host]
		attributed := rep.Account != "" || rep.App != ""
		if attributed && (rep.Account != rt.Account || rep.App != rt.App) {
			rep = instancectl.EgressReport{} // an earlier holder's: pruned
		}
		h := status.HostEgress{Allowed: rep.Allowed, Refused: rep.Refused, State: rep.State, Detail: rep.Detail}
		if h.State == instancectl.EgressUnderClaims && strings.TrimSpace(rt.EgressAllow) == "" {
			continue
		}
		rootSaid := h.State != "" || h.Detail != "" || len(h.Allowed) > 0 || len(h.Refused) > 0
		if h.State == "" && rt.Kind == "instance" && rt.Account != "" && rt.App != "" {
			h.State = agentPolicyState(agentStates[rt.Account+"/"+rt.App])
		}
		h.Names = rowEgressNames(rt, names)
		if h.State == "" && h.Detail == "" && len(h.Allowed) == 0 && len(h.Refused) == 0 && len(h.Names) == 0 {
			continue
		}
		if !rootSaid || (attributed && rep.Account == rt.Account && rep.App == rt.App) {
			h.Account, h.App = release.RouteAccount(rt), rt.App
		}
		if out == nil {
			out = map[string]status.HostEgress{}
		}
		out[rt.Host] = h
	}
	return out
}

// agentPolicyState maps provision.PolicyReadStates' value to the status
// word: "policy unreadable" to "unreadable", and so on. Anything else is "".
func agentPolicyState(v string) string {
	switch v {
	case "policy unreadable":
		return instancectl.EgressUnreadable
	case "policy unverifiable":
		return "unverifiable" // the agent's alone: root never reports it
	case "policy expired":
		return instancectl.EgressExpired
	}
	return ""
}

// rowEgressNames is the names rt's allow grants (#1732), each with the
// addresses its token holds and the names loop's word on it (states, the
// loop's state by name; a name it does not know is pending). nil for a
// row with no name token.
func rowEgressNames(rt registry.Route, states map[string]egressname.State) []status.EgressName {
	if !nameRow(rt) {
		return nil
	}
	var out []status.EgressName
	for _, tok := range strings.Fields(rt.EgressAllow) {
		name, addrs, ok := egressaddr.SplitNameToken(tok)
		if !ok {
			continue
		}
		e := status.EgressName{Name: name, Addrs: addrs, Pending: true}
		if st, ok := states[name]; ok {
			e.Pending = !st.Resolved
			e.Error, e.Notes = st.Error, st.Notes
			if !st.FailingSince.IsZero() {
				e.FailingSince = st.FailingSince.UTC().Format(time.RFC3339)
			}
		}
		out = append(out, e)
	}
	return out
}
