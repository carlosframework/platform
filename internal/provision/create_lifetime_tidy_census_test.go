package provision

// Census re-pin for the instance create core: the deciding restore proof's
// verdict now supplies one more field of the record it allocates. Reviewed:
//   - Server.createRecordWithLifetimeLocked: an assignment to the record in
//     memory, before it is marshalled. No new read or write site, and the
//     record still reaches the store only through the allocation's body and
//     WriteRecord. Kinds unchanged.
func createLifetimeTidyWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), edgeImageResize2WriteCensusInventory()...)
	for i, e := range entries {
		if e.File == "internal/console/lifetimes_create.go" && e.Unit == "Server.createRecordWithLifetimeLocked" {
			entries[i].Digest = "b2e09fb31d4c2fe5dcdbe35795f32495abeea50da3a57f9261267ab53b253d19"
			return entries
		}
	}
	panic("create-lifetime-tidy re-pins an unlisted unit")
}
