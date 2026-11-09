package provision

// Record-write census entries for the CLI command registry, step 1 (branch
// cli-registry-words), layered on regionHAHeldWriteCensusInventory (main's
// newest at 197cc40c). No record write is added or removed and no class or
// kind changes: the CLI's word dispatch moves, unchanged, from main's switch
// and runInstances's subcommand switch into clireg nodes, and the nodes
// carry the literals the switches carried. None of these units writes a
// record; each handler's own writes stay listed under the handler.
//   - main (main.go): its `case "instances"` and `case "sidecars"` arms
//     became the Name of the instances and sidecars nodes; it walks the
//     tree built by buildCommandRoot (commands.go), which names no record
//     literal itself. main has no write site left to list.
//   - runInstances (cli.go): its subcommand word switch became
//     instancesCommand; what is left is its bare listing form, body
//     unchanged, with the flag.NewFlagSet("instances") literal that made it
//     a key-site. Same name, kind and literal; re-digested.
//   - instancesCommand (cli.go, new): the instances node, Name "instances"
//     (main's case literal); key-site, lit:instances. Writes nothing.
//   - sidecarsCommand (sidecars_cli.go, new): the sidecars node, Name
//     "sidecars" (main's case literal), its children runSidecars's
//     subcommand switch (runSidecars, which held no write site, is
//     deleted); key-site, lit:sidecars. Writes nothing.
func cliRegistryWordsWriteCensusInventory() []censusEntry {
	removed := []struct{ file, unit string }{
		{"main.go", "main"},
		{"cli.go", "runInstances"}, // re-listed below with its new digest
	}
	entries := append([]censusEntry(nil), regionHAHeldWriteCensusInventory()...)
	for _, r := range removed {
		found := false
		for i, entry := range entries {
			if entry.File == r.file && entry.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("cli registry words removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	added := []censusEntry{
		// The instances node: Name "instances", main's case literal moved; writes nothing.
		{"cli.go", "instancesCommand", "key-site", "lit:instances", "88c4bccb335987374d0223e7c8217fd255d6e2801410d2b3fb19c9b53bac7f9d"},
		// runInstances, now only its bare listing: flag.NewFlagSet("instances"); writes nothing.
		{"cli.go", "runInstances", "key-site", "lit:instances", "0e8d39df0878db72cb54395cb836d12ab648f54317e560bf927f930cd1d60297"},
		// The sidecars node: Name "sidecars", main's case literal moved; writes nothing.
		{"sidecars_cli.go", "sidecarsCommand", "key-site", "lit:sidecars", "2c0a42691bc3172ca86e71df4faa5afc85df14adff006b9f9224419a5382851e"},
	}
	for _, a := range added {
		for _, e := range entries {
			if e.File == a.File && e.Unit == a.Unit {
				panic("cli registry words addition of a listed unit " + a.File + ":" + a.Unit)
			}
		}
	}
	return append(entries, added...)
}
