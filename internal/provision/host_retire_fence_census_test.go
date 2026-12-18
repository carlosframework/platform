package provision

// #1985 guards fresh local route inserts. These three key sites still
// consume the same record keys and introduce no bucket writes.
func hostRetireFenceWriteCensusInventory() []censusEntry {
	entries := regionSecretsKeyWriteCensusInventory()
	repins := map[[2]string]string{
		{"internal/provision/reconcile.go", "Reconcile"}:                 "c258694eacbad21256f2cef47383576b0a12063f2a0ec3b575a5d416ba56d4be",
		{"internal/provision/reconcile.go", "mintHeld"}:                  "40495984c4da4e85282aec7c93c910a9897298b433e1f10355f54e3f9866b601",
		{"internal/provision/sidecar_reconcile.go", "ReconcileSidecars"}: "03c097aa5cbe62fcf5b4c0adbb9fb66c208c32f14191e1e9c8a550d75129a8f3",
	}
	for i, e := range entries {
		key := [2]string{e.File, e.Unit}
		if digest, ok := repins[key]; ok {
			entries[i].Digest = digest
			delete(repins, key)
		}
	}
	if len(repins) != 0 {
		panic("host retire fence re-pins an unlisted unit")
	}
	return entries
}
