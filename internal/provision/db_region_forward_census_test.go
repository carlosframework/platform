package provision

// Record-write census entries for db region forward plan 1, layered on
// plans2WriteCensusInventory. Accepted by the census owner on #280,
// 2026-10-22 (census-ruling-db-region-forward-1). Every new Put is a
// conditional create under db-reads/ in the deployment bucket (picked, the
// sealed chunks, result.json), never an instance or sidecar record:
// nonrecord. There is no Delete site.
//   - dbreadstest.Submit is test support (internal/dbreads/dbreadstest,
//     imported only by _test.go files): the console's two creates for a
//     test with no console. testsupport, as leasetest's are.
func dbRegionForward1WriteCensusInventory() []censusEntry {
	return append(append([]censusEntry(nil), plans2WriteCensusInventory()...),
		censusEntry{"internal/dbreads/agent.go", "Agent.elect", "nonrecord", "sel:Put", "ca90940a4810e1ba705b661a0908d55527f7e3521efd246f992dbeb0bff3d65e"},
		censusEntry{"internal/dbreads/chunks.go", "putCreateOnly", "nonrecord", "sel:Put", "4fe92949f63c56079185683fd54d6bc1dc01f95a9f188e654a4332a575b6fe7a"},
		censusEntry{"internal/dbreads/dbreadstest/dbreadstest.go", "Submit", "testsupport", "sel:Put", "3afa4467aae4a9b2487537d92c737ae62082d73b924269eece2411c38d30c1d9"},
	)
}
