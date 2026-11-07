package console

import "github.com/carlosframework/platform/internal/edgesfile"

// dnsAddressSnapshot is member-aware: pool exclusions and the capacity
// observation's identity proof prevent disposable addresses reaching DNS.
// Routing and other box readers still use the original address. Membership
// proof uses the existing observation and performs no bucket reads here.
func (s *Server) dnsAddressSnapshot(snap edgesfile.Snapshot) edgesfile.Snapshot {
	files := append([]edgesfile.PlacementView(nil), snap.Files...)
	for i, f := range files {
		if (s.haRegion(f.Placement) && isFalse(f.ServesSharedPool)) || s.provenGroupTarget(snap, f.Placement, "box:"+f.Box) {
			files[i].EIP = ""
		}
	}
	snap.Files = files
	return snap
}
