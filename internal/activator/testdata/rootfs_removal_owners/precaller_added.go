// A pre-start caller of the one-look proof added: refused.
package instancectl

var preStartCallers = map[string]bool{"startRootfs": true, "startRootfsCmd": true, "stopRootfs": true}
