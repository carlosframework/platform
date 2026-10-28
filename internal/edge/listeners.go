package edge

import (
	"fmt"
	"net"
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

// listenersLine is the one startup line that says both binds succeeded. It
// gives each listener's actual address (so a ":0" flag shows the allocated
// port) beside the flag. httpsLn nil is the dev form: plain HTTP only.
func listenersLine(httpLn net.Listener, httpFlag string, httpsLn net.Listener, httpsFlag string) string {
	if httpsLn == nil {
		return fmt.Sprintf("edge: listeners: bound http %s itself (dev mode; flag %q)", httpLn.Addr(), httpFlag)
	}
	return fmt.Sprintf("edge: listeners: bound http %s and https %s itself (flags %q %q)",
		httpLn.Addr(), httpsLn.Addr(), httpFlag, httpsFlag)
}
