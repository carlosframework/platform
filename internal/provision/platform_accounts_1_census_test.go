package provision

// platformAccounts1WriteCensusInventory is the platform accounts slice 1
// review of the record-write census (branch design-platform-accounts),
// layered on mediaConversionWriteCensusInventory (main's tip when main was
// merged in; namedUnitsParamWriteCensusInventory before). No record write
// is added, moved or reclassified. The account manifest's create-only mint
// moves into a shared helper, a rename of the manifest is added, and three
// declaration lists and one handler change.
//
// Removed:
//   - MintAccount (internal/domains/mint.go): its allocation loop moved,
//     unchanged in what it writes, into mint (below), which it now calls
//     with an unlinked template. It has no write site of its own.
//
// Added (nonrecord, the account manifest, accounts/<sqid>/account.json):
//   - mint (internal/domains/mint.go): the create-only Put of an account
//     manifest at domains.AccountManifestKey, the loop MintAccount held,
//     shared with MintLinkedAccount. It writes the template with its ID,
//     Sqid and CreatedAt filled in; with a match function it first returns
//     a live manifest carrying the same platform and mint id, writing
//     nothing; free, when set, may refuse the id before the write. Never a
//     record key. nonrecord / sel:Put, as MintAccount was.
//   - RenameAccountManifest (internal/domains/mint.go): a CAS overwrite of
//     an account manifest's name, every other field kept, one retry on a
//     lost race, nothing written when the name is unchanged. Same key and
//     shape as TombstoneAccount. nonrecord / sel:Put.
//   - capLabel (platform_cli.go): the plan-cap id "sidecars" in a switch
//     that picks a cap's display label in the `carlos platform` customer
//     views. A cap id, not a record path; nothing is written. key-site /
//     lit:sidecars, as plangrace.go's cap ids.
//
// Re-pinned (no class or kind changes):
//   - Server.instanceManifest (internal/console/apiinstances.go): on an
//     absent manifest, answers the platform-host door's in-memory default
//     manifest through admitDefaultManifest when the request carries one,
//     before the existing 409. A read only; the manifest is never written,
//     and the instances literal is unchanged. key-site / lit:instances.
//   - var linkedPolicies (internal/console/linkedpolicy.go): one row,
//     POST .../platform-host refused for a linked app as the instances
//     create it delegates to is. A map of patterns, no record path built
//     from it. key-site / lit:instances,lit:sidecars.
//   - var routeDecls (internal/console/routedecls.go): Publish added to the
//     instance list's roles; the platform-host door; the five platform
//     customer and credential doors; the three platform grant doors; and
//     two comments. Declarations only, no record path; each handler's own
//     writes are listed under the handler. key-site /
//     lit:instances,lit:sidecars.
//
// The linkedPolicies and routeDecls digests are of the merge with main's
// media conversion (f359ec13), whose own rows (four linkedRefuse entries,
// five route declarations) sit beside this branch's unchanged.
func platformAccounts1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), mediaConversionWriteCensusInventory()...)
	removed := []struct{ file, unit string }{
		{"internal/domains/mint.go", "MintAccount"},
	}
	for _, r := range removed {
		found := false
		for i, e := range entries {
			if e.File == r.file && e.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("platform-accounts-1 census: removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	repins := []censusEntry{
		{"internal/console/apiinstances.go", "Server.instanceManifest", "key-site", "lit:instances", "b4a490bed99214b21615cbb3341e2a5915107f46244594f853c5679605619789"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "d874e241c5f183f7612cea0d35bce03b3e9ce22012f32a5ae3a07d31db57906e"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "eb2cf53a022e61292e057701fc551a09df6a5f1e9d97cc1b0f4530cc5530a3e3"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("platform-accounts-1 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("platform-accounts-1 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/domains/mint.go", "mint", "nonrecord", "sel:Put", "0d4ffeaea33b710ee54077a4c8d9b2612f6bad6486e970e13dfbefb7259ea5ac"},
		censusEntry{"internal/domains/mint.go", "RenameAccountManifest", "nonrecord", "sel:Put", "12f16b7e914868897ee0b63ffe42292c9cebbe3eb2a05fda5b5afec12feaa986"},
		censusEntry{"platform_cli.go", "capLabel", "key-site", "lit:sidecars", "f221788a1492a131570821c9c915d1fec42df1eaefeb5f421c5345ad69bd3cc0"},
	)
}
