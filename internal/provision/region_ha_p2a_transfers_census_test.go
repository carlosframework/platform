package provision

// P2a transfer refusals re-pin three console writers on the existing chain.
// Classes and key sites stay unchanged. handleAPIImportStopped now checks
// the immutable HA flag as well as the region before SetRecordSeed.
// handleAPIInstanceMoveRequest checks both regional boundaries before
// SetRecordMove. placeAppTarget checks changed-region records before writes
// and skips SetRecordRegion only for normalized no-ops proved by its strict
// preflight. Newly listed records still take SetRecordRegion and its CAS.
// The controller owns the independent production-storage review.
func regionHAP2aTransfersWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consoleFiestaWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/apiinstanceimport.go", "Server.handleAPIImportStopped", "record-writer", "key:SetRecordSeed", "b0550afea33c698c078b3d9f1827863dd394ad4d216bff94533d9975cac7a9e3"},
		{"internal/console/apiinstancemove.go", "Server.handleAPIInstanceMoveRequest", "record-writer", "key:SetRecordMove,lit:instances", "4a07702975e10b18618e4b2fd39c432becefde154b1e0275990d25ec689b5086"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "df6e58f30a40915825bb803fa3aacc8c1ee81041c9f66b6db5aff9158571719e"},
	} {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("region-ha-p2a re-pin changes class or kinds: " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("region-ha-p2a re-pin of an unlisted unit: " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
