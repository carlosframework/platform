package provision

// operatorQuotaWriteCensusInventory is the record-write census for branch
// operator-quota-tools, layered on appIconsWriteCensusInventory. No record
// write is added or changed. Reviewed by the branch author against the
// source:
//
//   - var routeDecls (internal/console/routedecls.go), re-pinned: one route,
//     an operator's read of a person's accounts and apps, from the console's
//     own database. key-site, as before.
//   - claimUnserializedApplyGrant (internal/mail/walk.go), re-pinned: it also
//     returns the grant it read under the write's etag. The same one Get and
//     one Put of the app's sender. reference, as before.
func operatorQuotaWriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/routedecls.go", "var routeDecls"}:     "9fd2151abe00f048f06fa663a71b9f0bdb1d6a4c52a95a16d1442dd7699b20d8",
		{"internal/mail/walk.go", "claimUnserializedApplyGrant"}: "8d2a658ff5e33d714624eaf282ff10106c9dc13b191f267298cba9c3ffd53943",
	}
	entries := append([]censusEntry(nil), appIconsWriteCensusInventory()...)
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("operator-quota-tools re-pins an unlisted unit")
	}
	return entries
}
