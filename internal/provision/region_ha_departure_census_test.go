package provision

func regionHADepartureWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), domainsBuyNosubWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "37d5667975fa7758531ad6f52b2be7949278901cde220e142d01d994f2710d14"},
		{"internal/provision/sidecar_reconcile.go", "ReconcileSidecars", "key-site", "key:ParseSidecarKey,key:SidecarRecordKey,lit:sidecars", "7034611ff98f1713408761f02796a0dd0e0763942d0f87beb4865094a7d3fe35"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("departure census classification changed")
				}
				entries[i] = r
				found = true
			}
		}
		if !found {
			panic("departure census unit missing")
		}
	}
	return entries
}
