package edge

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/version"
)

// replicaConsoleAddrEnv names, in the hub's host.env, the loopback address
// of the console process the hub hands fleet boxes' replica calls to. It is
// operator configuration, and the only source trusted for that endpoint:
// route rows come from deployment records, and records are not a tenancy
// boundary (a legacy direct-S3 fleet box can write them), so no route field
// may choose, redirect or disable where those calls and their fleet bearer
// tokens go. A self-hosted deployment whose console is installed into its
// operator account sets it (Tito: 127.0.0.1:8090); the platform's own hubs
// need not.
const replicaConsoleAddrEnv = "CARLOS_REPLICA_CONSOLE_ADDR"

// WithReplicaConsoleAddr configures the replica console endpoint (tests;
// the process reads replicaConsoleAddrEnv in enableTunnelsFromEnv). addr
// must already have passed parseReplicaConsoleAddr.
func WithReplicaConsoleAddr(addr string) RunOption {
	return func(e *Edge) { e.replicaConsole = newReplicaConsoleProxy(addr) }
}

// parseReplicaConsoleAddr checks replicaConsoleAddrEnv's value: unset is ""
// and no error; otherwise a literal loopback IP and a port, so the endpoint
// is always this box's own process. A host name (localhost included) or any
// other address fails the boot, naming the variable.
func parseReplicaConsoleAddr(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		return "", fmt.Errorf("%s: %q is not ip:port: %v", replicaConsoleAddrEnv, raw, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return "", fmt.Errorf("%s: %q must be a loopback IP address, such as 127.0.0.1:8090", replicaConsoleAddrEnv, raw)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("%s: %q has no valid port", replicaConsoleAddrEnv, raw)
	}
	return net.JoinHostPort(ip.String(), port), nil
}

// newReplicaConsoleProxy forwards replica calls to the configured console
// endpoint. Nothing in it comes from route data: the upstream is addr, and
// X-Carlos-Version, which the box reads only as proof that the console
// answered (internal/host replicaCoordinatorAPI.post), is this hub's own
// build. A failed dial answers 502 with no version, which the box reads as
// the console unreachable.
func newReplicaConsoleProxy(addr string) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			setForwarded(pr)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = addr
			pr.Out.Host = pr.In.Host
		},
		Transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			MaxIdleConns:          8,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set("X-Carlos-Version", version.Build)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// serveReplicaConsole hands a box's replica call to the console. Only POSTs
// on the reserved tunnel host enter here; other methods keep the hub's 404.
// Authentication remains the console's fleetIdentityOK.
//
// With replicaConsoleAddrEnv set, the call goes to that endpoint and route
// data plays no part. Unset, the console is the one route for app console
// with unit console.service and no account (the platform console's shape),
// on a loopback upstream or a socket, not an alias, regional, via a tunnel
// or activator-owned, and its proxy (with its version header) is reused.
func (e *Edge) serveReplicaConsole(w http.ResponseWriter, r *http.Request) {
	if e.replicaConsole != nil {
		e.replicaConsole.ServeHTTP(w, e.withForwardKey(r))
		return
	}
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

// boxConsolePath: the box doors the hub hands to the local console, POST
// only, with a clean path and no raw path: /api/fleet/replicas/ and
// /api/fleet/seeds/ (the seeds door, a box's placed and failed reports).
func boxConsolePath(r *http.Request) bool {
	p := r.URL.Path
	if r.Method != http.MethodPost || r.URL.RawPath != "" || path.Clean(p) != p {
		return false
	}
	return strings.HasPrefix(p, "/api/fleet/replicas/") || strings.HasPrefix(p, "/api/fleet/seeds/")
}
