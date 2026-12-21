package provision

// pqCertKeysWriteCensusInventory is the record-write census for branch
// pq-cert-keys (P-384 wildcard keys and DNS-01 account keys), layered on
// offlineLandingParkWriteCensusInventory, main's newest. Reviewed by the
// branch author against the source.
//
// No record field, record writer or write site is new.
//
// Re-pinned, kinds and class unchanged (nonrecord, sel:Put):
// wildcardManager.obtain passes wildcardKeyCurve (P-384) to dns01Order as
// its new curve argument; it still Puts only the wildcard PEM under
// wildcardPEMKey(parent) in the cert cache. dns01AccountKey mints a fresh
// account key on P-384 instead of P-256 on a cache miss; it still Puts only
// that PEM under wildcardAccountKeyName, and a stored key loads unchanged.
// Neither writes a record.
func pqCertKeysWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), offlineLandingParkWriteCensusInventory()...)
	repins := map[[2]string]string{
		{"internal/edge/wildcard.go", "wildcardManager.obtain"}: "23a78ccc775867f92949ef230b4a14a9b0426453f8de3092cb66efc83ae6cd65",
		{"internal/edge/wildcard.go", "dns01AccountKey"}:        "2bcc309327839e4bcf23a7bcbe746b73830e5176aa4c881147373fb516cf4213",
	}
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("pq-cert-keys re-pins an unlisted unit")
	}
	return entries
}
