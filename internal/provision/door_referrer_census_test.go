package provision

// Record-write census (Plan 9 B8) for the console's doorway cards, over
// importNameCheckWriteCensusInventory, main's newest. Reviewed by the branch
// author against the source.
//
// No record field, record writer or write site is new.
//
// Re-pinned, kinds and class unchanged (nonrecord, sel:Put):
// Server.writeTemplate calls doorReferrer, which only sets the response's
// Referrer-Policy header on a doorway page. Its one Put still returns the
// render buffer to a sync.Pool. It writes no record.
func doorReferrerWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), importNameCheckWriteCensusInventory()...)
	repins := map[[2]string]string{
		{"internal/console/server.go", "Server.writeTemplate"}: "801303ef5911fe4f7002b3f99192f118bafff9db0538b650948da49adf9ab8ea",
	}
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("door-referrer re-pins an unlisted unit")
	}
	return entries
}
