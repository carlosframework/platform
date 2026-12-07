package edge

// The edge-local door (#175 P7): a second listener, on a box-local unix
// socket, through which an app's own processes reach any of the app's
// instances, on this box or another, with an app-scoped door key.
//
// A door request is a request from this box (the P7 plan's Security model,
// Paul's ruling of 2026-09-28). The door believes no caller-supplied visitor
// address: it deletes every header that claims one and presents the box's own
// public address, the one its edges file publishes. That is what the app would
// see if the calling process requested the instance's public URL, since that
// request would leave the box and come back through an edge from the same
// address. So the door grants nothing a public request from this box lacks.
// The key says which app is calling and confines it to that app's hosts; it
// confers no privilege.
//
// The enforcement lives in ServeHTTP (edge.go), keyed on the door mark this
// file puts on the request context:
//
//   - the tunnel and steering-probe hostnames are unknown hosts to a door
//     caller, in any spelling, and their handlers never run;
//   - a host this box does not serve is dialled only when the owner its home
//     box published is the caller's app; substitutions keep that owner;
//   - a host this box serves is checked against the FINAL upstream, after
//     the gate's login re-resolution, before the gate, the cache and the
//     dispatch.
//
// The mark itself never crosses a hop. A backhauled door request carries
// only a signed X-Carlos-Hop-Door saying it is a door call (signHopDoor,
// mesh.go), which keeps it out of the home box's rate limit and nothing more.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/doorkey"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// doorCallerKey marks a request that came through the door. A context value
// and never a header, for hopVerifiedKey's reason: nothing outside serveDoor
// can put it on a request.
type doorCallerKey struct{}

// doorCaller is the app a door key admitted.
type doorCaller struct{ Account, App string }

func doorCallerFrom(ctx context.Context) (doorCaller, bool) {
	c, ok := ctx.Value(doorCallerKey{}).(doorCaller)
	return c, ok
}

// doorOwnsRoute is the whole ownership rule: the route's account and app are
// the caller's.
func doorOwnsRoute(c doorCaller, rt registry.Route) bool {
	return release.RouteAccount(rt) == c.Account && rt.App == c.App
}

// doorReservedHost reports whether host names one of the handlers ServeHTTP
// answers ahead of the route lookup: the tunnel hub (and the store door on
// its hostname) and the steering probe. Compared lower-cased with one
// trailing dot stripped, the normalization steeringProbe and
// canonicalizeHopHost use, so a door caller cannot reach either through a
// spelling the public branches would not match and a wildcard route would.
func (e *Edge) doorReservedHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if e.tunnels != nil && h == strings.ToLower(strings.TrimSuffix(e.tunnels.Host(), ".")) {
		return true
	}
	return e.steeringHost != "" && h == strings.ToLower(strings.TrimSuffix(e.steeringHost, "."))
}

// doorAddressHeaders are the client-address headers beyond the four
// stripForwardedHeaders deletes, each read as the visitor's address by some
// framework (Rails reads Client-IP; python-ipware reads X-Forwarded and
// Forwarded-For among others).
var doorAddressHeaders = []string{"X-Forwarded", "Forwarded-For", "Client-IP", "X-Real-IP", "True-Client-IP",
	"CF-Connecting-IP", "Fastly-Client-IP", "X-Client-IP", "X-Cluster-Client-IP", "X-Originating-IP"}

// serveDoor is the door's handler: authenticate, rewrite, and hand the
// request to ServeHTTP marked as a door caller.
func (e *Edge) serveDoor(w http.ResponseWriter, r *http.Request) {
	in, ok := e.doorRequest(r)
	if !ok {
		doorRefused(w)
		return
	}
	e.ServeHTTP(w, in)
}

// doorRequest is serveDoor's first half, split out so a test can read the
// request ServeHTTP will see. It always strips the key and the mesh's
// headers; ok is false when the key is not admitted.
func (e *Edge) doorRequest(r *http.Request) (*http.Request, bool) {
	raw := r.Header.Get(doorkey.Header)
	r.Header.Del(doorkey.Header)
	// The mesh's vocabulary is never a door caller's to speak.
	r.Header.Del(hopHeader)
	r.Header.Del(hopAuthHeader)
	r.Header.Del(hopDoorHeader)
	tok, err := doorkey.ParseToken(raw)
	if err != nil {
		return nil, false
	}
	rec, ok := e.doorKeys.Record(tok.Account, tok.App)
	if !ok || !rec.Admits(tok) {
		return nil, false
	}
	// No visitor address is believed: every header that claims one goes,
	// and the request comes from this box's own public address, exactly as
	// it would through the public URL.
	stripForwardedHeaders(r)
	for _, h := range doorAddressHeaders {
		r.Header.Del(h)
	}
	r.RemoteAddr = net.JoinHostPort(e.doorAddr, "0")
	return r.WithContext(context.WithValue(r.Context(), doorCallerKey{}, doorCaller{Account: tok.Account, App: tok.App})), true
}

// doorRefused answers a missing, malformed, unknown or revoked key. The body
// is the same for all four, so the answer says nothing about which keys or
// apps exist.
func doorRefused(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "door key refused", http.StatusUnauthorized)
}

// usableDoorAddr reports whether addr can stand for this box on the public
// internet: a global unicast address that is not private. Loopback, a
// private address or a placeholder would read as local or trusted to some
// framework, which is the one thing the door must never present.
func usableDoorAddr(addr string) bool {
	ip := net.ParseIP(addr)
	return ip != nil && ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// openDoor listens on path and serves the door there until closeDoor. It
// refuses with no key mirror (every key would be refused, and a door that
// answers nothing but 401 hides a wiring fault) and with no usable public
// address. The socket is 0660; its group comes from /run/carlos's setgid
// carlos-sockets (bootstrap.go), so nothing here changes group.
func (e *Edge) openDoor(path string) (closeDoor func(), err error) {
	d, err := e.stageDoor(path)
	if err != nil {
		return nil, err
	}
	closeDoor, err = d.publish()
	if err != nil {
		d.abort()
		return nil, err
	}
	return closeDoor, nil
}

// stagedDoor is a door socket bound and chmodded in its private staging
// directory, not yet at its path and not yet served: nothing can connect to
// it. publish puts it in place and serves it; abort discards it.
type stagedDoor struct {
	e           *Edge
	ln          net.Listener
	stage, path string
	staged      string
}

// stageDoor is openDoor up to the publication: the checks, the stale
// socket's removal, and the bind in a private (0700) directory beside the
// target, chmodded there, so the socket is never reachable at the umask's
// mode (Fable's final review). The rename stays on one filesystem, and the
// directory's setgid group still applies because the socket is created
// under /run/carlos.
func (e *Edge) stageDoor(path string) (*stagedDoor, error) {
	if e.doorKeys == nil {
		return nil, errors.New("no door-key mirror")
	}
	if !usableDoorAddr(e.doorAddr) {
		return nil, fmt.Errorf("%q is not a public address", e.doorAddr)
	}
	// A socket left by a previous run is replaced. Anything else at the
	// path is not ours to remove.
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(path), ".door-")
	if err != nil {
		return nil, err
	}
	staged := filepath.Join(stage, "s")
	ln, err := net.Listen("unix", staged)
	if err != nil {
		os.RemoveAll(stage)
		return nil, err
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		// The listener unlinks its own path on Close; after the rename that
		// path is gone, and closeDoor removes the real one itself.
		ul.SetUnlinkOnClose(false)
	}
	if err := os.Chmod(staged, 0o660); err != nil {
		ln.Close()
		os.RemoveAll(stage)
		return nil, err
	}
	return &stagedDoor{e: e, ln: ln, stage: stage, path: path, staged: staged}, nil
}

// abort discards a staged door that was never published.
func (d *stagedDoor) abort() {
	d.ln.Close()
	os.RemoveAll(d.stage)
}

// publish renames the staged socket into place and serves it, and returns
// the func that closes it and removes the socket.
func (d *stagedDoor) publish() (closeDoor func(), err error) {
	if err := os.Rename(d.staged, d.path); err != nil {
		return nil, err
	}
	os.RemoveAll(d.stage)
	// ReadHeaderTimeout and IdleTimeout for the public listeners' reasons;
	// no Read/WriteTimeout, which would cut long-lived streams.
	srv := &http.Server{Handler: http.HandlerFunc(d.e.serveDoor), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: publicIdleTimeout}
	path, ln := d.path, d.ln
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("edge: edge-local door on %s stopped: %v", path, err)
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
			_ = os.Remove(path)
		})
	}, nil
}

// armDoor builds the key mirror, lands one refresh, starts its loop and opens
// the door. RunWithActivatorReady calls it once the home map is stored and
// running, so the first door request meets both mirrors. A door that cannot
// open says why in the journal and returns the reason; with no door path it
// does nothing.
func (e *Edge) armDoor(ctx context.Context) error {
	if e.doorPath == "" {
		return nil
	}
	var why error
	switch {
	case e.staticStore == nil:
		why = errors.New("no deployment store to read door keys from")
	case len(e.staticPub) == 0:
		why = errors.New("no release public key to verify door keys against")
	case !usableDoorAddr(e.doorAddr):
		why = fmt.Errorf("no usable public address for this box (%q)", e.doorAddr)
	}
	if why != nil {
		log.Printf("edge: edge-local door off: %v", why)
		return why
	}
	keys := newDoorKeyMirror(e.staticStore, e.staticPub)
	rctx, cancel := context.WithTimeout(ctx, doorKeyTimeout)
	if err := keys.Refresh(rctx); err != nil {
		log.Printf("edge: first door-key refresh failed: %v. Every door key is refused until a later poll lands", err)
	}
	cancel()
	e.doorKeys = keys
	stop := make(chan struct{})
	go keys.run(stop)
	staged, err := e.stageDoor(e.doorPath)
	if err != nil {
		close(stop)
		e.doorKeys = nil
		log.Printf("edge: edge-local door off: cannot open %s: %v", e.doorPath, err)
		return err
	}
	// Published (renamed into place and served) under the shutdown's
	// handoff lock (ArmUnlessStopping, #1734 R9): once the shutdown has
	// begun no door appears, even if the lookup or the key refresh returned
	// late; one published before it is closed by the shutdown. The rename
	// is the one I/O done under that lock, and it is one local call.
	var pubErr error
	armed := e.ArmUnlessStopping(func() {
		closeSrv, err := staged.publish()
		if err != nil {
			pubErr = err
			return
		}
		var once sync.Once
		e.closeDoor = func() {
			once.Do(func() {
				closeSrv()
				close(stop)
			})
		}
	})
	if !armed || pubErr != nil {
		staged.abort()
		close(stop)
		if !armed {
			log.Printf("edge: edge-local door not opened: the shutdown has begun")
			return errDoorShutdown
		}
		e.doorKeys = nil
		log.Printf("edge: edge-local door off: cannot open %s: %v", e.doorPath, pubErr)
		return pubErr
	}
	log.Printf("edge: edge-local door open on %s. Door requests arrive from %s", e.doorPath, e.doorAddr)
	return nil
}

// errDoorShutdown is armDoor and the address wait giving up because the
// edge's shutdown began.
var errDoorShutdown = errors.New("the edge is shutting down")

// doorLookupBackoff is how long the door waits after the n-th failed lookup
// of this box's public address (n from 1): a second, doubling, at most a
// minute.
func doorLookupBackoff(n int) time.Duration {
	d := time.Second
	for ; n > 1 && d < time.Minute; n-- {
		d *= 2
	}
	return min(d, time.Minute)
}

// armDoorAfterServing arms the door once the public listeners serve (#1734,
// D5): the public-address lookup (EC2 IMDS, through WithEdgeDoorLookup) and
// the first door-key refresh are off the road to the bind. A lookup that
// answers nothing usable is asked again with backoff until it does, then
// the door arms once; the wait ends when the shutdown begins. The returned
// channel closes when the arming is over: armed, off, or given up. With no
// door path it does nothing and the channel is already closed.
func (e *Edge) armDoorAfterServing() <-chan struct{} {
	done := make(chan struct{})
	if e.doorPath == "" {
		close(done)
		return done
	}
	e.OnServing(func() {
		defer close(done)
		if e.doorLookup != nil {
			addr, ok := e.awaitDoorAddr()
			if !ok {
				return
			}
			e.doorAddr = addr
		}
		_ = e.armDoor(context.Background())
	})
	return done
}

// awaitDoorAddr asks doorLookup until it answers a usable public address,
// waiting doorBackoff(n) after the n-th failure; false once the shutdown
// has begun.
func (e *Edge) awaitDoorAddr() (string, bool) {
	stopping := e.shutdownBegun()
	backoff := e.doorBackoff
	if backoff == nil {
		backoff = doorLookupBackoff
	}
	for n := 1; ; n++ {
		select {
		case <-stopping:
			return "", false
		default:
		}
		addr := strings.TrimSpace(e.doorLookup())
		if usableDoorAddr(addr) {
			if n > 1 {
				log.Printf("edge: edge-local door: this box's public address is %s (after %d lookup(s))", addr, n)
			}
			return addr, true
		}
		wait := backoff(n)
		if n == 1 || n%10 == 0 {
			log.Printf("edge: edge-local door waits for this box's public address: lookup #%d answered %q; asking again in %s", n, addr, wait)
		}
		t := time.NewTimer(wait)
		select {
		case <-stopping:
			t.Stop()
			return "", false
		case <-t.C:
		}
	}
}
