package edge

import (
	"fmt"
	"log"
	"net"
	"os"
)

// listenAddr maps an empty listen flag to def (":http" or ":https"), as
// net/http's ListenAndServe and ListenAndServeTLS do for an empty Addr, and
// keeps any other value as given.
func listenAddr(flag, def string) string {
	if flag == "" {
		return def
	}
	return flag
}

// listen binds one of the edge's public listeners, the way ListenAndServe
// does before it serves. On failure the error names the listener and the
// flag as typed: "edge: http listener :80: listen tcp :80: ...".
func listen(name, flag, def string) (net.Listener, error) {
	ln, err := net.Listen("tcp", listenAddr(flag, def))
	if err != nil {
		return nil, fmt.Errorf("edge: %s listener %s: %w", name, flag, err)
	}
	return ln, nil
}

// publicListeners takes the edge's public listeners across a restart (S4,
// hub HA spec §3.6, ruling R12). carlos-edge.service keeps them in its
// file-descriptor store (FileDescriptorStoreMax=2): a listener the previous
// process stored comes back in inherited, by name, and is used as it is;
// any other is bound here and, on a hub only (ruling R16,
// storesListeners), handed to store, so the next process gets it.
// systemd keeps the store through a restart (manual or automatic) and
// releases it on a stop, so a stopped edge holds no port and nothing
// starts it on a connection.
//
// An inherited listener is used whatever the flag says: a changed address
// takes effect after a stop, not a restart.
type publicListeners struct {
	inherited map[string]net.Listener
	// store sends a listener this process bound to the unit's store; nil
	// where there is none (not under the edge unit) or where this box
	// keeps nothing there (not a hub, ruling R16).
	store  func(name string, ln net.Listener) error
	result map[string]string
	// notHub: the unit has a store, and this box does not use it.
	notHub bool
}

// listen returns the listener called name ("http" or "https"): systemd's,
// or else one bound from flag (def when empty).
func (p *publicListeners) listen(name, flag, def string) (net.Listener, error) {
	if p.result == nil {
		p.result = map[string]string{}
	}
	if ln, ok := p.inherited[name]; ok {
		delete(p.inherited, name)
		p.result[name] = "inherited from systemd"
		return ln, nil
	}
	ln, err := listen(name, flag, def)
	if err != nil {
		return nil, err
	}
	p.result[name] = "bound itself"
	if p.notHub {
		p.result[name] = "bound itself, not kept by systemd (not a hub)"
	}
	if p.store != nil {
		if err := p.store(name, ln); err != nil {
			// Serving matters more than the store: the next restart
			// is refused for a moment, as before S4.
			log.Printf("edge: %s listener: systemd will not keep it across a restart: %v", name, err)
			p.result[name] = "bound itself, not kept by systemd"
		} else {
			p.result[name] = "bound itself, kept by systemd"
		}
	}
	return ln, nil
}

// how says where listener name came from, for the startup line.
func (p *publicListeners) how(name string) string { return p.result[name] }

// closeUnused closes inherited listeners nobody asked for.
func (p *publicListeners) closeUnused() {
	for name, ln := range p.inherited {
		log.Printf("edge: systemd passed a listener named %q, which the edge does not use; closing it", name)
		ln.Close()
		delete(p.inherited, name)
	}
}

// fdStoreFromEnv is the store a process of carlos-edge.service writes to:
// the unit's NotifyAccess=main gives it NOTIFY_SOCKET. A unit without the
// store (an older release's) has no notify socket, and systemd 254 and
// later also say FDSTORE=0. Nil when there is no store. Read once, by
// TakeInheritedListeners, which then unsets NOTIFY_SOCKET.
func fdStoreFromEnv(getenv func(string) string) func(string, net.Listener) error {
	sock := getenv("NOTIFY_SOCKET")
	if sock == "" || getenv("FDSTORE") == "0" {
		return nil
	}
	return func(name string, ln net.Listener) error { return storeListener(sock, name, ln) }
}

// InheritedListeners are the listeners systemd passed this process (the
// unit's file-descriptor store), taken by TakeInheritedListeners.
type InheritedListeners struct {
	byName map[string]net.Listener
	err    error
	// store is the unit's file-descriptor store (fdStoreFromEnv), read
	// from NOTIFY_SOCKET when the listeners were taken; nil when none.
	store func(name string, ln net.Listener) error
}

// systemdHandoffVars are the variables systemd sets for the agent's own
// process only: the passed descriptors (LISTEN_*) and the notify socket
// (NotifyAccess=main). TakeInheritedListeners unsets them, and the
// activator never hands them to a tenant's process (childEnv).
var systemdHandoffVars = []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES", "NOTIFY_SOCKET"}

// TakeInheritedListeners takes the listeners systemd passed this process
// and the unit's file-descriptor store, and unsets LISTEN_PID, LISTEN_FDS,
// LISTEN_FDNAMES and NOTIFY_SOCKET. Call it first thing at process entry,
// before anything can start a child: systemd passes descriptors 3 and on
// without close-on-exec, so a child started earlier would inherit the
// public sockets, and closing the parent's copies later would not take
// them back; and no child is meant to talk to the unit's notify socket.
// The listeners it keeps are net.FileListener's close-on-exec copies; the
// inherited descriptors are closed. A second call finds nothing (the
// variables are gone).
func TakeInheritedListeners() *InheritedListeners {
	m, err := activatedListeners(os.Getenv, os.Getpid(), os.NewFile)
	store := fdStoreFromEnv(os.Getenv)
	for _, k := range systemdHandoffVars {
		os.Unsetenv(k)
	}
	return &InheritedListeners{byName: m, err: err, store: store}
}

// Close closes every listener still held: for a process that serves none
// of them (dev mode). Nil-safe.
func (l *InheritedListeners) Close() {
	if l == nil {
		return
	}
	for name, ln := range l.byName {
		log.Printf("edge: systemd passed a listener named %q, which dev mode does not use; closing it", name)
		ln.Close()
		delete(l.byName, name)
	}
}

// devListener is dev mode's one plain-HTTP listener, bound from flag
// (":http" when empty), after closing every inherited listener, which dev
// mode never serves: one still open on the same port would make the bind
// fail.
func devListener(flag string, inherited ...*InheritedListeners) (net.Listener, error) {
	for _, l := range inherited {
		l.Close()
	}
	return listen("http", flag, ":http")
}

// storesListeners reports whether this box keeps the public listeners it
// binds in the unit's file-descriptor store (ruling R16): only a hub,
// where tunnels are armed (TunnelsArmed) and the box is not a group
// member (its admission's GroupMember; an admission without it is not a
// member). Every other box binds its listeners itself and stores nothing,
// so a connection to its dead edge is refused at once, as before S4, and
// region HA's fallbacks keep their timing. Listeners a box inherits are
// used wherever it runs.
func storesListeners(tunnelsArmed bool, admission HAAdmission) bool {
	if !tunnelsArmed {
		return false
	}
	g, ok := admission.(interface{ GroupMember() bool })
	return !ok || !g.GroupMember()
}

// WithInheritedListeners hands RunWithActivatorReady the listeners the
// agent took at its entry (TakeInheritedListeners).
func WithInheritedListeners(l *InheritedListeners) RunOption {
	return func(e *Edge) { e.inherited = l }
}

// PublicListeners takes the agent's :80 and :443 listeners (flags as the
// edge's -http and -https, empty meaning the default ports): from
// inherited (TakeInheritedListeners; nil takes them now) when the
// previous process stored them, bound here otherwise, and, when store is
// true (a hub, storesListeners), stored for the next process. The second
// return is the startup line saying which. RunWithActivatorReady uses it,
// and the root runner's witness runs it under the real unit.
func PublicListeners(inherited *InheritedListeners, httpFlag, httpsFlag string, store bool) (httpLn, httpsLn net.Listener, line string, err error) {
	if inherited == nil {
		inherited = TakeInheritedListeners()
	}
	if inherited.err != nil {
		return nil, nil, "", inherited.err
	}
	p := &publicListeners{inherited: inherited.byName}
	if store {
		p.store = inherited.store
	} else {
		p.notHub = inherited.store != nil
	}
	defer p.closeUnused()
	httpLn, err = p.listen("http", httpFlag, ":http")
	if err != nil {
		return nil, nil, "", err
	}
	httpsLn, err = p.listen("https", httpsFlag, ":https")
	if err != nil {
		httpLn.Close()
		return nil, nil, "", err
	}
	return httpLn, httpsLn, listenersLine(httpLn, httpFlag, p.how("http"), httpsLn, httpsFlag, p.how("https")), nil
}

// listenersLine is the one startup line that says both listeners are
// ready. It gives each listener's actual address (so a ":0" flag shows the
// allocated port), where it came from (inherited from systemd, or bound
// itself), and the flags. httpsLn nil is the dev form: plain HTTP only.
func listenersLine(httpLn net.Listener, httpFlag, httpHow string, httpsLn net.Listener, httpsFlag, httpsHow string) string {
	if httpsLn == nil {
		return fmt.Sprintf("edge: listeners: http %s %s (dev mode; flag %q)", httpLn.Addr(), httpHow, httpFlag)
	}
	return fmt.Sprintf("edge: listeners: http %s %s, https %s %s (flags %q %q)",
		httpLn.Addr(), httpHow, httpsLn.Addr(), httpsHow, httpFlag, httpsFlag)
}
