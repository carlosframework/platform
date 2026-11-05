package provision

// Record-write census entry for demo-api-site-route, layered on
// regionHAG3B10WriteCensusInventory. No record write is added, moved or
// reclassified: NewServer keeps its key site. It now validates
// CONSOLE_DEMO_API_ORIGIN once into the server's read-only config. It writes
// nothing.
func demoAPISiteRouteWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionHAG3B10WriteCensusInventory()...)
	replacement := censusEntry{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "480ff98cbcd0ae3d4fc7cb9151d3f4a363a545860853dfdcb5e80b33230a5910"}
	for i, e := range entries {
		if e.File == replacement.File && e.Unit == replacement.Unit {
			entries[i] = replacement
			return entries
		}
	}
	panic("demo-api-site-route replacement of an unlisted unit " + replacement.File + ":" + replacement.Unit)
}
