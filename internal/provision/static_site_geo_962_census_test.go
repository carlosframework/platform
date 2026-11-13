package provision

// staticSiteGeo962WriteCensusInventory is the static-site geo review
// (discussion #962) of the record-write census, layered on
// memberBackups2aWriteCensusInventory.
//
// One unit is re-digested; no record write is added and no class or kind
// changes:
//   - Edge.serveDemoTraffic: a demo request for /.carlos/geo is answered by
//     serveGeoAnswer (the visitor's country from the request's geo answer,
//     no-store JSON) after the demo's admission, import-gate and lapse
//     refusals, and skips the observer defer and the guard state. It writes
//     nothing to any store. Its one sel:Put is still the gzip writer going
//     back to sync.Pool, not a record store. nonrecord / sel:Put, as before.
func staticSiteGeo962WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessReplicas4Drill1WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/edge/demo_traffic.go", "Edge.serveDemoTraffic", "nonrecord", "sel:Put", "da278b352dc5a3a7bcf00e894a6b2e2cf16415584ee704c2555f90e9e66614d1"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("static-site-geo-962 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("static-site-geo-962 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
