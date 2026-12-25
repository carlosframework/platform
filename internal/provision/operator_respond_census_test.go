package provision

// operatorRespondWriteCensusInventory is the record-write census for the
// operator doors that act (suspend, take down and restore, #2120), layered on
// quickMoves1WriteCensusInventory. No record write is added. The branch
// author's reading of the source, for the branch's reviewer to check:
//
//   - var routeDecls, re-pinned: seven new routes under /api/cli/operator/,
//     and an Off class on the doors that differ from the default for a
//     suspended account. The new handlers write the console's database, the
//     account's published plan row, and the email and push pause objects; an
//     instance record is only read. key-site, as before.
//   - var linkedPolicies, re-pinned: one entry, the takedown's. key-site, as
//     before.
//   - Server.putPushPause (internal/console/apipush.go), renamed
//     Server.swapPushPause: what to write is asked for after each read, so a
//     hold and a person's pause can't overwrite each other. The same one Put of
//     apps/<acct>/<app>/push/pause.json under the etag read. nonrecord, as
//     before.
//   - const#2 (internal/console/opactions_holds.go), new: the kinds of
//     operator_holds row. "instances" is a database column's value there and
//     is never part of a key. key-site for the literal.
func operatorRespondWriteCensusInventory() []censusEntry {
	repins := map[string]censusEntry{
		"internal/console/routedecls.go:var routeDecls":       {"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "6e510847f50867d85c49b6a2e7596664c4e1921f0aa407864e419c815e74dfd5"},
		"internal/console/linkedpolicy.go:var linkedPolicies": {"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "e340944e84a7b21b95a4320a07a3031ceadb318bedbe8ebfd4afc6bdb8adb13e"},
		"internal/console/apipush.go:Server.putPushPause":     {"internal/console/apipush.go", "Server.swapPushPause", "nonrecord", "sel:Put", "a6c08d04ef34e8b5992b17818b67e22aca4729877ab695d4de81432f3476de1c"},
	}
	entries := append([]censusEntry(nil), quickMoves1WriteCensusInventory()...)
	for i, e := range entries {
		id := e.File + ":" + e.Unit
		if r, ok := repins[id]; ok {
			entries[i] = r
			delete(repins, id)
		}
	}
	if len(repins) != 0 {
		panic("operator-respond re-pins an unlisted unit")
	}
	return append(entries, censusEntry{"internal/console/opactions_holds.go", "const#2", "key-site", "lit:instances",
		"28db6f69a6a4b0d4b0ab12e97c7139b292c9131640210f4810075d071f8ff2fb"})
}
