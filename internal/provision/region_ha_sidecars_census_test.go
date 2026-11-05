package provision

// B6 keeps ReconcileSidecars a key-site: the same sidecar record key parser
// and claim-install reference, with no bucket record writes. The new work
// reads manifest policy into departure entries and the in-memory lifetime
// index before minting or converging the record's sticky HA bit.
//
// B6 fix round 2 re-pins Server.createSidecarMarked after reviewing fix
// round 1's manifestETag argument and recheckSidecarHAManifest call under
// the existing app lock. The check only refuses stale, unreadable or
// non-hibernating HA manifests before any write. The same SidecarRecord
// is still written create-only through CreateSidecarRecord/WriteRecord
// at apps/<account>/<app>/sidecars/<name>.json, after the existing
// hostname-history mark. No new write, record shape or write authority
// is introduced; the record-writer class and key sites are unchanged.
func regionHASidecarsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), agentStartDemo2WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/provision/sidecar_reconcile.go", "ReconcileSidecars", "key-site", "key:ParseSidecarKey,key:SidecarRecordKey,lit:sidecars", "6e5e0ac9d95dd6d1da61bbe6cda9175e18d53cad4016b083340522f32c92b7f3"},
		{"internal/console/hostsused.go", "Server.createSidecarMarked", "record-writer", "key:CreateSidecarRecord,key:SidecarRecordKey", "4abdd39ce67219e0e0bbbffb65043c335864599f4b2c7d7d6d40b2de6db1add1"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("sidecar census re-pin changes class or sites of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("sidecar census re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
