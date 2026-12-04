package provision

// h3m2BulkBindWriteCensusInventory is the bulk bind's review of the
// record-write census (#1684, hunt H3-M2 option B). None of it is a
// provision record:
//
//   - Signer.claimRawBindRecord (bindrecords.go) re-signs a promotion record
//     with the root key: one Put of PromotionRecordKey, conditional on the
//     etag of its own read, of the record's own payload. It is the same
//     foreign key, written the same way, as Signer.WritePromotionRecord.
//   - planRecordBind (bindrecords.go) only reads PromotionRecordKey.
//   - ReadPromotionRecord (promotion.go): its check moves into
//     verifyRecord, unchanged; it still only reads the key.
//   - var routeDecls and var linkedPolicies gain the two
//     /releases/unbound route patterns, never a record key.
func h3m2BulkBindWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), interactiveBusySinceWriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "6b872e489f9ac97225c17e65b5592b41ebaed3e661a269ee12fcd2509deb9a20"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "6a93fa44f0806eafffa23cd372b624040092670777bbc2a165f81f80661c9e25"},
		{"internal/release/promotion.go", "ReadPromotionRecord", "key-site", "key:PromotionRecordKey", "33e7c4ee1c494a86aac68f42025b16b109f67216aa4f78151d99f56dddd8b55f"},
		{"internal/release/bindrecords.go", "Signer.claimRawBindRecord", "foreign-recordkey", "key:PromotionRecordKey,sel:Put", "b5b48db66a4814cd8f9765366774badf511ef99a45b2a9c1fc447c50e9d602d7"},
		{"internal/release/bindrecords.go", "planRecordBind", "key-site", "key:PromotionRecordKey", "4700b1c4e6e662b8527604e2fd94184a5b78092d1b3cd1aae28e2ef798648661"},
	}
	for _, r := range reviewed {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
