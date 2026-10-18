package provision

// plan14BoxPublishRecordWriteCensusInventory is the record-write inventory
// with carlos system box publish-record's one write site, under
// census-ruling-box-publish-record (platform-1e, R1-R4;
// docs/superpowers/notes/census-proposal-box-publish-record.md).
//
// boxRecordStore.Put is the store publish-record hands publishBoxRecord. It
// writes control/boxes/<box>.json, a box's identity record, never an
// instance or sidecar record, and only create-only: a Put on any other key,
// or with an etag, is refused before the store. Hence nonrecord, on R4's
// condition that boxRecordStore is the only store the verb hands
// publishBoxRecord.
func plan14BoxPublishRecordWriteCensusInventory() []censusEntry {
	return append(plan14ActivationToolsWriteCensusInventory(), censusEntry{
		"internal/host/boxpublish.go", "boxRecordStore.Put", "nonrecord", "def:Put,sel:Put", "866978d6c6786a351bbeaf6f9e5382df0b3fd08cbb47aed0c01738f7c5120d7a",
	})
}
