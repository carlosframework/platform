package provision

// managedBoxPlacesWriteCensusInventory is the record-write census for paid
// places on managed fleets (#457), layered on
// singleBoxGenerationsWriteCensusInventory. No record write is added. The
// branch author's reading of the source, for the branch's reviewer to check:
//
//   - var routeDecls, re-pinned: two new routes, POST
//     /a/{sqid}/billing/boxes and /a/{sqid}/billing/boxes/stop. Their
//     handlers write the console's database and call the payment provider;
//     no instance, sidecar or host record is read or written.
func managedBoxPlacesWriteCensusInventory() []censusEntry {
	const unit = "internal/console/routedecls.go:var routeDecls"
	entries := append([]censusEntry(nil), singleBoxGenerationsWriteCensusInventory()...)
	for i, e := range entries {
		if e.File+":"+e.Unit == unit {
			entries[i].Digest = "e34ec51a4b97c13ce7ff0008697926684be392657d0efed444d24554fb7da7ca"
			return entries
		}
	}
	panic("managed-box-places re-pins an unlisted unit")
}
