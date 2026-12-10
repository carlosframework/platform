package provision

// attachNoSilentStaticWriteCensusInventory is the record-write census for
// branch attach-no-silent-static (discussion #1877), layered on
// logshipHourCutWriteCensusInventory (main's newest layer at ef59b8396, the
// branch's base). Reviewed by Astra (round 1, READY) against the diff. No
// record write is added or reclassified; one digest moves.
//
// Re-pinned, kinds and class unchanged:
//
//   - Server.attachDomainAs (console, domainattach.go): when this box's
//     registry has no route to alias, it now reads the app's instance
//     records (recordedRouteHost, a read-only listing under the request's
//     lifetime judge) and aliases a home, non-static instance instead of
//     declaring a static first route. A failed or incomplete listing with
//     no target refuses before any write. The first-route branch's single
//     CreateRecord and its key are unchanged. record-writer /
//     key:CreateRecord, as before.
func attachNoSilentStaticWriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/domainattach.go", "Server.attachDomainAs"}: "a0a4d1f626309174e9854fd73d59a00fef368c6dc28dfcb0a2b2a3d767d30426",
	}
	classes := map[[2]string]string{
		{"internal/console/domainattach.go", "Server.attachDomainAs"}: "record-writer",
	}
	base := logshipHourCutWriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("attach-no-silent-static re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("attach-no-silent-static re-pins an unlisted unit")
	}
	return entries
}
