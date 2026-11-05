package provision

// Record-write census entry for region-ha-g3-b10 (spec §23: born HA only in
// a named HA pool), layered on regionHASidecarsWriteCensusInventory (main's
// newest at ddbc0297). No record write is added, moved or reclassified:
//   - Server.attachDomainAs keeps its one CreateRecord. Its HA capacity
//     check now asks haCreate("", "") instead of haRegion(""), so a home
//     region scoped to named pools treats a first route as legacy. The
//     record it writes is unchanged (static, never stamped).
//   - NewServer keeps its key site. It now parses CONSOLE_HA_CAPACITY_CONFIG
//     once into the server's read-only haPools / haScopeInvalid fields. It
//     writes nothing.
func regionHAG3B10WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionHASidecarsWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "70d8b7582b91887b6bffbcc969dff5229ca58b97c76d2328f7efcbe46906960c"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "584fd507f4fdd6ccf54c78e5b830b58e893597ab4881555b9930a75965d29597"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("region-ha-g3-b10 replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
