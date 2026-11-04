package edge

import (
	"encoding/json"
	"github.com/carlosframework/platform/internal/edgesfile"
)

// GroupReaderSnapshot reads the deployment-wide cache, without cloud I/O or
// serving filters. A failed refresh invalidates completeness, not routing.
func (e *Edge) GroupReaderSnapshot() edgesfile.ReaderSnapshot {
	m := e.homes.Load()
	if m == nil {
		return edgesfile.ReaderSnapshot{}
	}
	s := m.snapshot()
	out := edgesfile.ReaderSnapshot{Self: m.self, Complete: s.readerComplete, CheckedAt: s.readerCheckedAt, GroupObserved: s.groupObserved}
	for key, f := range s.files {
		p := edgesfile.PlacementView{Key: key, Box: f.Box, Region: f.Region, Placement: f.Placement, AdmissionFields: f.AdmissionFields}
		if key != edgesfile.Key(f.Box) {
			out.Complete = false
		}
		var caps []json.RawMessage
		valid := placementField(f.Capabilities, &caps)
		for _, raw := range caps {
			var cap string
			valid = placementField(raw, &cap) && valid
			p.Capabilities = append(p.Capabilities, cap)
		}
		if !valid {
			out.Complete = false
		}
		// A retained group file counts even with no host or dial. No per-host
		// copy is needed for this whole-publisher capability check.
		out.Files = append(out.Files, p)
	}
	return out
}
