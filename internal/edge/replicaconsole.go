package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/consolefleet"
	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/version"
)

// replicaConsoleAddrEnv names, in the hub's host.env, the loopback address
// of the console process the hub hands fleet boxes' replica calls to. It is
// operator configuration and wins over everything else. Route rows come
// from deployment records, and records are not a tenancy boundary (a legacy
// direct-S3 fleet box can write them), so no route field may choose,
// redirect or disable where those calls and their fleet bearer tokens go.
// Unset, the hub uses the console's fleet socket (consolefleet.Socket),
// which root's install gives console.service and only that unit's user can
// bind, while root's record says the console holds it alone; the platform's
// own hubs need nothing set. The setting stays the override for a console
// root's adopt pass does not install (Tito's, a self-hosted one).
// docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md
// has the argument. The route scan below the socket goes the release after
// the socket ships (Paul, 2026-11-24).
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
	return replicaConsoleProxy(addr, (&net.Dialer{Timeout: 5 * time.Second}).DialContext, false)
}

// newReplicaConsoleSocketProxy is newReplicaConsoleProxy for the console's
// fleet socket (consolefleet.Socket): every connection dials that one unix
// path, whatever the request names, through dialConsoleFleet, which proves
// the listener is the console's user before the proxy writes a byte. No
// connection is kept for reuse, so every call is a fresh dial and a fresh
// proof: a console that restarts, or a recorded user that changes, never
// meets a connection proved against the old one.
func newReplicaConsoleSocketProxy(socket string) http.Handler {
	return replicaConsoleProxy("console-fleet", func(ctx context.Context, _, _ string) (net.Conn, error) {
		uid, ok := ctx.Value(consoleFleetUIDKey{}).(int)
		if !ok {
			return nil, errors.New("console fleet socket: no recorded console user for this call")
		}
		return dialConsoleFleet(ctx, socket, uid)
	}, true)
}

// consoleFleetUIDKey carries, in a box call's context, the console user
// root recorded when the edge chose the socket for it.
type consoleFleetUIDKey struct{}

// dialConsoleFleet is the one place the edge connects to the console's
// fleet socket, and the one check that the process listening there is the
// console (Paul's cut 3, 2026-11-24, after task 3 review R2 P1): the
// kernel's credentials for the listening end (SO_PEERCRED, the uid that
// created the listener) must be uid, root's recorded console user. The
// directory's owner is not enough: systemd re-chowns an existing runtime
// directory, and whatever it holds, to the console's user at start, so a
// socket another process bound there before keeps listening under the
// console's ownership. A mismatch closes the connection before anything
// is written, and the proxy answers 502.
func dialConsoleFleet(ctx context.Context, socket string, uid int) (net.Conn, error) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	peer, err := unixPeerUID(c)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("console fleet socket: reading the listener's credentials: %w", err)
	}
	if peer != uid {
		c.Close()
		return nil, fmt.Errorf("console fleet socket: the listener runs as uid %d, not the console's (uid %d)", peer, uid)
	}
	return c, nil
}

func replicaConsoleProxy(host string, dial func(ctx context.Context, network, addr string) (net.Conn, error), noReuse bool) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			setForwarded(pr)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = host
			pr.Out.Host = pr.In.Host
		},
		Transport: &http.Transport{
			DialContext:           dial,
			DisableKeepAlives:     noReuse,
			MaxIdleConns:          8,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set("X-Carlos-Version", version.Build)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if noReuse {
				log.Printf("edge: fleet replica call to the console socket failed: %v", err)
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// The edge's sources for a box call, as LastReplicaConsoleCall reports them.
const (
	ReplicaConsoleSourceEnv       = "env"
	ReplicaConsoleSourceSocket    = "socket"
	ReplicaConsoleSourceRouteScan = "route-scan"
)

// ReplicaConsoleCall is the last box call the edge handed on: the source it
// chose, its result ("ok" for a 2xx, otherwise the status code it answered,
// the console's or its own) and when.
type ReplicaConsoleCall struct {
	Source string
	Result string
	At     time.Time
}

// LastReplicaConsoleCall is the edge's last box call, nil before the first.
func (e *Edge) LastReplicaConsoleCall() *ReplicaConsoleCall { return e.lastReplicaCall.Load() }

// ConsoleFleetSocketReady is whether a box call would go to the console's
// fleet socket now, were the operator's endpoint unset: nil, or why not.
func (e *Edge) ConsoleFleetSocketReady() error {
	_, err := e.consoleFleet.ready()
	return err
}

// consoleFleetSource is where the edge finds the console's fleet socket and
// root's word that the console holds its directory alone (hub console spec
// §6). Production values come from productionConsoleFleet; a test sets its
// own with withConsoleFleet.
type consoleFleetSource struct {
	record func() (consolefleet.Record, error)
	dir    string
	socket string
}

func productionConsoleFleet() consoleFleetSource {
	return consoleFleetSource{record: readConsoleFleetRecord, dir: consolefleet.Dir, socket: consolefleet.Socket}
}

// readConsoleFleetRecord reads root's record as spec §6 says: through
// rootstate.OpenTrustedFile (every directory from / and the file
// root-owned, not group- or other-writable, the file regular) and
// rootstate.CheckPublicConfig (root:root, exactly 0644, one link), at most
// consolefleet.MaxRecord. Nothing but root can write a record this accepts.
func readConsoleFleetRecord() (consolefleet.Record, error) {
	return readConsoleFleetRecordIn(consolefleet.StatusDir)
}

func readConsoleFleetRecordIn(dir string) (consolefleet.Record, error) {
	f, err := rootstate.OpenTrustedFile(filepath.Join(dir, consolefleet.StatusFile))
	if err != nil {
		return consolefleet.Record{}, err
	}
	defer f.Close()
	if err := rootstate.CheckPublicConfig(f); err != nil {
		return consolefleet.Record{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, consolefleet.MaxRecord+1))
	if err != nil {
		return consolefleet.Record{}, err
	}
	rec, err := consolefleet.DecodeRecord(raw)
	if err != nil {
		return consolefleet.Record{}, err
	}
	// Root writes its reload-pending marker before it touches the drop-in
	// and removes it only after daemon-reload succeeds (task 3 review R1
	// P2-2): while it is there, the record describes a configuration that
	// may not be the one in effect. The directory passed the trust walk
	// above, so only root can have made or removed it.
	if _, err := os.Lstat(filepath.Join(dir, consolefleet.ReloadPending)); err == nil {
		return consolefleet.Record{}, errors.New("a change to " + consolefleet.Unit + "'s drop-in is waiting for a daemon-reload")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return consolefleet.Record{}, err
	}
	return rec, nil
}

// ready is the console's recorded uid when a box call may go to the socket: root's record says
// the console holds its runtime directory alone, the directory is a real
// directory only its owner can write, and the socket is a socket. Only root
// can create /run/carlos-console and only its owner can place a socket in
// it, so what passes here was put there by console.service.
func (c consoleFleetSource) ready() (int, error) {
	if c.record == nil {
		return 0, errors.New("no console fleet source")
	}
	rec, err := c.record()
	if err != nil {
		return 0, fmt.Errorf("root's console fleet record: %w", err)
	}
	if !rec.Exclusive {
		return 0, fmt.Errorf("root's console fleet record is not exclusive: %s", rec.Reason)
	}
	fi, err := os.Lstat(c.dir)
	if err != nil {
		return 0, err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 {
		return 0, fmt.Errorf("%s is not a directory that only its owner can write (%v)", c.dir, fi.Mode())
	}
	// The directory must still be the console's: root recorded its user,
	// and a process that held the directory before root looked would own
	// it under another uid (task 3 review R1 P1).
	if owner, ok := fileOwner(fi); !ok || owner != rec.ConsoleUID {
		return 0, fmt.Errorf("%s belongs to uid %d, not the console user (uid %d)", c.dir, owner, rec.ConsoleUID)
	}
	si, err := os.Lstat(c.socket)
	if err != nil {
		return 0, err
	}
	if si.Mode().Type() != fs.ModeSocket {
		return 0, fmt.Errorf("%s is not a socket (%v)", c.socket, si.Mode())
	}
	return rec.ConsoleUID, nil
}

// withConsoleFleet sets the edge's socket source and its proxy together.
func (e *Edge) withConsoleFleet(c consoleFleetSource) {
	e.consoleFleet = c
	e.consoleFleetProxy = newReplicaConsoleSocketProxy(c.socket)
}

// noteConsoleFleet logs why the socket was not used, once per distinct
// reason, so a hub that answers from the route scan says why without a
// line per call.
func (e *Edge) noteConsoleFleet(err error) {
	reason := err.Error()
	if prev := e.consoleFleetReason.Swap(&reason); prev == nil || *prev != reason {
		log.Printf("edge: fleet replica calls do not use the console socket: %v", err)
	}
}

// replicaCallStatus records the status a box call was answered with.
type replicaCallStatus struct {
	http.ResponseWriter
	code int
}

func (w *replicaCallStatus) WriteHeader(code int) {
	// An informational answer (100 Continue, 103 Early Hints) precedes the
	// final one and is not the call's result (task 4 review R1 P2-2); 101
	// Switching Protocols is final.
	if w.code == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection's writer, so
// the proxy's flushes and upgrades work through this wrapper (task 4 review
// R1 P2-1).
func (w *replicaCallStatus) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *replicaCallStatus) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *replicaCallStatus) result() string {
	code := w.code
	if code == 0 {
		code = http.StatusOK
	}
	if code >= 200 && code < 300 {
		return "ok"
	}
	return strconv.Itoa(code)
}

// serveReplicaConsole hands a box's replica call to the console. Only POSTs
// on the reserved tunnel host enter here; other methods keep the hub's 404.
// Authentication remains the console's fleetIdentityOK. It records the
// source and the result for LastReplicaConsoleCall.
func (e *Edge) serveReplicaConsole(w http.ResponseWriter, r *http.Request) {
	rec := &replicaCallStatus{ResponseWriter: w}
	source := e.routeReplicaConsole(rec, r)
	e.lastReplicaCall.Store(&ReplicaConsoleCall{Source: source, Result: rec.result(), At: time.Now()})
}

// routeReplicaConsole picks the console, in order (hub console spec §6):
//
//  1. replicaConsoleAddrEnv set: that endpoint, and route data plays no
//     part.
//  2. The console's fleet socket, when consoleFleetSource.ready: root's
//     record and the directory's ownership decide, never route data.
//  3. The route scan (to be deleted the release after the socket ships,
//     Paul 2026-11-24): the one route for app console with unit
//     console.service and no account (the platform console's shape), on a
//     loopback TCP upstream (never a socket route), not an alias,
//     regional, via a tunnel or activator-owned, and its proxy (with its
//     version header) is reused.
func (e *Edge) routeReplicaConsole(w http.ResponseWriter, r *http.Request) string {
	if e.replicaConsole != nil {
		e.replicaConsole.ServeHTTP(w, e.withForwardKey(r))
		return ReplicaConsoleSourceEnv
	}
	if uid, err := e.consoleFleet.ready(); err == nil {
		// The listener's own user is proved at the dial (dialConsoleFleet).
		// A later failure for the same reason as before is news again.
		e.consoleFleetReason.Store(nil)
		r = r.WithContext(context.WithValue(r.Context(), consoleFleetUIDKey{}, uid))
		e.consoleFleetProxy.ServeHTTP(w, e.withForwardKey(r))
		return ReplicaConsoleSourceSocket
	} else {
		e.noteConsoleFleet(err)
	}
	var console http.Handler
	for host, up := range e.table().hosts {
		rt := up.route
		if host != rt.Host || up.alias || up.regional != 0 || up.viaTunnel || rt.Account != "" || rt.App != "console" || rt.Unit != "console.service" || rt.ActivatorOwned() {
			continue
		}
		// Loopback TCP only, never a socket route (Paul's cut after task 3
		// review round 4, 2026-11-24): a socket path from a route row can
		// lead, by a symlink or a relative bind, to the console's fleet
		// socket, which box calls reach only through dialConsoleFleet's
		// proof of the listener's user. This scan goes the next release.
		if rt.Socket != "" {
			continue
		}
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
		if console != nil {
			UnavailableHeader(w, "replica-console-ambiguous", 2)
			return ReplicaConsoleSourceRouteScan
		}
		console = up.proxy
	}
	if console == nil {
		UnavailableHeader(w, "replica-console-missing", 2)
		return ReplicaConsoleSourceRouteScan
	}
	console.ServeHTTP(w, e.withForwardKey(r))
	return ReplicaConsoleSourceRouteScan
}
