package edge

import "net/netip"

// ArmProxyIngressForTest arms e for PROXY protocol as Serve does with
// CARLOS_INGRESS_PROXY_SOURCES naming trusted, its barrier file under
// dataDir. TEST SEAM: it exists so other packages' tests (the agent's drain
// socket and trust metric, internal/host) can drive a real armed *Edge
// without Serve. Production arms only through Serve (loadProxyIngress).
func (e *Edge) ArmProxyIngressForTest(trusted []netip.Addr, dataDir string) error {
	return e.armProxyIngress(trusted, dataDir)
}
