package edge

import "net/http"

// serveReplicaConsole reuses the local console route, including its version
// header. Only POSTs on the reserved tunnel host enter here; other methods
// keep the hub's 404. Authentication remains the console's fleetIdentityOK.
func (e *Edge) serveReplicaConsole(w http.ResponseWriter, r *http.Request) {
	var console http.Handler
	for host, up := range *e.upstreams.Load() {
		rt := up.route
		if host != rt.Host || up.alias || up.regional != 0 || up.viaTunnel || rt.Account != "" || rt.App != "console" || rt.Unit != "console.service" || rt.ActivatorOwned() {
			continue
		}
		if rt.Socket == "" {
			addrs := rt.AddrList()
			if len(addrs) == 0 {
				continue
			}
			local := true
			for _, addr := range addrs {
				local = local && isLocalUpstream(addr)
			}
			if !local {
				continue
			}
		}
		if console != nil {
			UnavailableHeader(w, "replica-console-ambiguous", 2)
			return
		}
		console = up.proxy
	}
	if console == nil {
		UnavailableHeader(w, "replica-console-missing", 2)
		return
	}
	console.ServeHTTP(w, e.withForwardKey(r))
}
