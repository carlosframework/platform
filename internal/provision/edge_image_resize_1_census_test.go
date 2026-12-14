package provision

// edgeImageResize1WriteCensusInventory is the record-write census for branch
// edge-image-resize-1 (edge image resizing, plan 1), layered on
// sleepingImageWriteCensusInventory. Reviewed by the branch author against
// the source.
//
// One record field is new, Record.ImageKeys, and one typed writer,
// SetRecordImageKeys, which the census's name list now knows, so its callers
// are sites:
//
//   - SetRecordImageKeys replaces an existing record's image keys through
//     updateRecord and no other field. The same keys again write nothing, and
//     a missing record is returned as missing, never created.
//   - Server.setRecordImageKeys is its one caller, and has two of its own:
//     Server.applyImageKeysLocked and Server.publishedImageKeysLocked. Each
//     reads the app's key state under the app lock and hands it on, so a
//     record's keys are always the state's. image_keys_witness_test.go fails
//     any other console code that gives a record keys.
//
// New, no record: writeImageKeyState compare-and-swaps the app's key state
// object (imageKeyStateKey), or deletes it at the ETag read.
//
// Re-pinned, kinds and class unchanged. Three creates give the record they
// have just published the app's keys, under the app lock they already hold,
// and stand whatever comes of it:
//
//   - Server.attachDomainAs, after CreateRecord;
//   - Server.createRecordMarkedLocked, after CreateRecord;
//   - Server.allocRecordLocked, after WriteRecord and before the commit. A
//     replay that finds its own record landed applies the state both ways.
//
// The rest write no record:
//
//   - Server.handleAPIAssetsStatus answers two more fields, from the records
//     it lists already, the box reports and the builds' manifests;
//   - linkedPolicies and routeDecls gain the three image key doors;
//   - Edge.serveDemoTraffic's guard check moved into guardServed.
func edgeImageResize1WriteCensusInventory() []censusEntry {
	repins := map[string]string{
		"internal/console/apiassets.go:Server.handleAPIAssetsStatus":    "8f923fb70862c29eca7f878f0f9b083647fcf9a318ec91e8f38dc420745d567a",
		"internal/console/domainattach.go:Server.attachDomainAs":        "c84a0043556a440045c3c23229b4d2264f093f4a04445399031119da5363c775",
		"internal/console/hostsused.go:Server.createRecordMarkedLocked": "ca01aab4231ce4f73e35158a27905f695ddaad112d994e53e5a29b049c9eb815",
		"internal/console/lifetimes_create.go:Server.allocRecordLocked": "b1c1a3d8b439383f992b6bb04e6ce15a3dfe3b9f8c15660f1cfef0a2ba1a344a",
		"internal/console/linkedpolicy.go:var linkedPolicies":           "a4aac0808a76e4c54c84b498ffb41d800a52ac592c6e11fbb525d0d80cdb1678",
		"internal/console/routedecls.go:var routeDecls":                 "8e1d881c060f7fe9945a299d6d3395dfc3aa1d1ac4ffdf53dd9fa32832f5cf6a",
		"internal/edge/demo_traffic.go:Edge.serveDemoTraffic":           "24dae5f8d21aeafc56e63c423393b969285c4020d6f6c79e5f017f7a4a1cb561",
	}
	const images = "internal/console/apiimages.go"
	entries := append([]censusEntry(nil), sleepingImageWriteCensusInventory()...)
	changed := 0
	for i, e := range entries {
		if digest, ok := repins[e.File+":"+e.Unit]; ok {
			entries[i].Digest = digest
			changed++
		}
	}
	if changed != len(repins) {
		panic("edge-image-resize-1: a changed unit is not in the census it is layered on")
	}
	return append(entries,
		censusEntry{"internal/provision/imagekeys.go", "SetRecordImageKeys", "record-writer", "key:SetRecordImageKeys,key:updateRecord", "8ec9f8380c2304680c0697d64ffef2f1ca6f2164bf3840aac39679273166bd16"},
		censusEntry{images, "Server.setRecordImageKeys", "record-writer", "key:SetRecordImageKeys,key:setRecordImageKeys", "b524a32d1e32a05ba28eb5656f07688db7cb9e41d07e82c66113b8dcadeb1438"},
		censusEntry{images, "Server.applyImageKeysLocked", "record-writer", "key:setRecordImageKeys", "f6f1da700b3399ea2089f4043ef0e578271f917810379d077d2b06e6e636a6cb"},
		censusEntry{images, "Server.publishedImageKeysLocked", "record-writer", "key:setRecordImageKeys", "5705d2ae66ad69ff9c54763b0528a580fbfaa9cbbc045636c0f0bba3f7dcb9ad"},
		censusEntry{images, "writeImageKeyState", "nonrecord", "sel:Put", "a8633a5339283424eb24d0b46e3da86edb9351a440d3bd614e5d076e4abe1c5f"},
	)
}
