package provision

// linkedDeploymentsSlice1WriteCensusInventory is the linked deployments
// slice 1 review of the record-write census, layered on
// billingOverviewSpeedWriteCensusInventory. Later tasks of the slice add
// their re-pins here.
//
// Task 2 (provision leaves link rows alone) re-digests one unit; no record
// write is added and no class or kind changes:
//   - Reconcile: where a forward row holds an in-scope record's host and
//     that row is placed on a link (registry.LinkPlacement over the listed
//     row's Region), the pass logs its own line saying no pass here retires
//     a link's row, and skips the record as it already did for any forward
//     row. It reads the registry row it already listed; it writes no record
//     and no registry row. key-site / key:RecordKey, as before.
//
// Task 3 (hub edge: link channels) re-digests one unit; no record write is
// added and no class or kind changes:
//   - Edge.serveDemoTraffic: the demo route's header scrub also deletes
//     tunnelclient.LinkAppHeader (Carlos-Link-App), the hub-set link
//     publication header, from the client's request, beside the tunnel
//     markers it already deletes. A header delete on the request; the gzip
//     pool Put is unchanged. nonrecord / sel:Put, as before.
//
// Tasks 5 and 6 (serving console: link API, linked apps, the linked-app
// guard, and the Fleet tab's Linked deployments) re-digest five units and
// add one; no record write is added and no class or kind changes:
//   - Server.handleBrowserRestart, Server.handleInstanceRetry and
//     Server.updatesFormGate (Task 5): each consults the linked-app guard
//     (refuseLinkedPage) after resolving the app and returns on a refusal,
//     before anything else it did. A refusal only; the instances literal
//     and every write after it are unchanged. key-site / lit:instances.
//   - Server.finishDemoClaimAbort (Task 5): the transfer's apps DELETE also
//     requires an empty linked_link_id (a linked app's row goes only by
//     unpublish and unlink). A narrower delete; the record-key check is
//     unchanged. key-site / key:IsRecordKey.
//   - var routeDecls: Task 5's five kindLink doors (/api/link) and Task 6's
//     three person doors (POST /a/{sqid}/links/{id}/unlink,
//     GET /api/cli/links/{account}, DELETE /api/cli/links/{account}/{id});
//     declarations only, no record path. key-site /
//     lit:instances,lit:sidecars, as before.
//   - var linkedPolicies (new, Task 5): the linked-app guard's table of
//     {app} route patterns (some under instances/ and sidecars/) to a
//     policy; a map literal of patterns, no record path built from it.
//     key-site / lit:instances,lit:sidecars, as routeDecls.
//
// Task 7 (home console: link state and the home link API) re-digests one
// unit; no record write is added and no class or kind changes:
//   - var routeDecls: six home link doors (POST /api/cli/link/start,
//     GET /api/cli/link, POST /api/cli/link/publications,
//     DELETE /api/cli/link/publications/{name}, POST /api/cli/link/rotate,
//     DELETE /api/cli/link); declarations only, no record path. key-site /
//     lit:instances,lit:sidecars, as before.
//
// The final review fix round re-digests three units; no record write is
// added and no class or kind changes:
//   - Server.attachDomainAs (Fable final review, Important 1): after the
//     bucket refusal, refuses a linked app with LD-C12 (linkedRefusalFor,
//     the apps row's link), before any record or claim is built. A refusal
//     only; the CreateRecord path after it is unchanged. record-writer /
//     key:CreateRecord, as before.
//   - Server.placeAppTarget (same review): after the demo refusal, refuses
//     a linked app with LD-C11, before the hosts mode, the registry or any
//     record. A refusal only; the RecordsPrefix and SetRecordRegion path
//     after it is unchanged. record-writer /
//     key:RecordsPrefix,key:SetRecordRegion, as before.
//   - page.AppLinks (same review, Important 3): a linked app's page offers
//     only Overview, Analytics and Protection tabs; an ordinary app's list
//     is unchanged. Navigation links only, no record path. key-site /
//     lit:instances, as before.
func linkedDeploymentsSlice1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), billingOverviewSpeedWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:RecordKey", "d9c22f68fbe887332e505c7c44ff36492678c939f7a5b6a69b9f26520f42a048"},
		{"internal/edge/demo_traffic.go", "Edge.serveDemoTraffic", "nonrecord", "sel:Put", "e967e257733b9d3afe3c2cf256b9ff2156b9b1b593ef37fe97df6f132abfd77e"},
		{"internal/console/browserrestart.go", "Server.handleBrowserRestart", "key-site", "lit:instances", "31fc89c5b5bf51f508fc9bc2ea620e3bc456ef684be51a22dcac91651d2d7579"},
		{"internal/console/browserretry.go", "Server.handleInstanceRetry", "key-site", "lit:instances", "bd226a89ac4bb225085c77da1584fd83918b0dc8fcbc13d6eaed39f5199ed64f"},
		{"internal/console/browserupdates.go", "Server.updatesFormGate", "key-site", "lit:instances", "d210ef3a33e8b0582adbe857edc808c935e1df89d5fbd98e54db4c3105ce86e3"},
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaimAbort", "key-site", "key:IsRecordKey", "72f672cee02f1f4c5c327990a9e2d712565382631a3a5e52d74258c3deaf8093"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "31e9a63318b2fe40e7752b430ecc085e694e36a11ae58501c3b30a187a68c71c"},
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "66eba55ac40beda4c12c17a116658a1cdf80d2479783103a017c5c88e1e1f947"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "f27171602b5f5ab775c299fe925c3eb2db1848370c8b67bbb41ba6f436cac850"},
		{"internal/console/mobilenav.go", "page.AppLinks", "key-site", "lit:instances", "a3eeda76ba64799e34df9f96c3b21d388d13eb7ea983a4184ae7b7b3bb714b6b"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("linked-deployments-slice1 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("linked-deployments-slice1 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries, censusEntry{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "0924f764529bc4f94e16273f54d4ce4d22c967b105d833ec37b86caa4e58eee6"})
}
