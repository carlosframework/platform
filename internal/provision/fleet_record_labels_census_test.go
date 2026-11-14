package provision

// fleetRecordLabelsM2WriteCensusInventory is the fleet record labels M2
// review (#1008 option B, spec §5) of the record-write census, layered on
// g6PoolWriteCensusInventory (main's newest at the M1 merge, 5b9f77a9).
// Self-review only; the independent #280 verdict is the controller's.
//
// censusKeyExact gains setrecordfirstfleetbox, the new typed writer, beside
// setrecordfleetbox.
//
// Two units are re-digested; no record write is added and no class or kind
// changes:
//   - instancesCommand (T5): one more leaf, raw("label", cust,
//     runInstancesLabel), beside retry. A command table; the instances
//     literal is unchanged. key-site / lit:instances, as before.
//   - var routeDecls (T4): one door, POST
//     /api/cli/apps/{account}/{app}/instances/{host}/label, kindCLI, the
//     zero svcrole.Set (closed to every service role), handled by
//     Server.handleAPIInstanceLabel. A declaration only, no record path
//     built. key-site / lit:instances,lit:sidecars, as before.
//
// Five units are new:
//   - SetRecordFirstFleetBox (T4, fleetbox.go): the typed first-label
//     writer. Through updateRecord (the shared CAS read-modify-write with its
//     protected-field checks), each attempt refuses, writing nothing, an
//     invalid label, a retired record, a region or CreatedAt other than
//     want's, a non-empty want.Label, a record already labelled, one with a
//     replica assignment, a move, a seed that blocks a move, or an unexpired
//     coordinator naming another box; otherwise it sets FleetBox, FleetBoxAt
//     and FleetBoxMoved and nothing else. record-writer /
//     key:SetRecordFirstFleetBox,key:updateRecord, as SetRecordFleetBox.
//   - Server.handleAPIInstanceLabel (T4, instancelabel.go): the owner door.
//     Owner gate, the app in this account, linked-app and rate refusals,
//     host-claim and no-bucket refusals, a judged record read
//     (readRecord), the fleet's owner, then under the fleet's lock the
//     evidence and the registry mark (MarkFleetBoxLabelled), and the one
//     record write through provision.SetRecordFirstFleetBox. It builds no
//     record key and Puts nothing directly. record-writer /
//     key:SetRecordFirstFleetBox.
//   - const#1 (instancelabel.go): the door's why_not codes; "sidecars" is
//     a refusal code, not a path. key-site / lit:sidecars, as
//     plangrace.go's const#1.
//   - apiSession.instanceLabel (T5, instances_cli.go): the CLI's HTTPS POST
//     to the door's .../instances/{host}/label path on the console. A URL
//     path, no record key and no store. key-site / lit:instances, as
//     apiSession.instanceRetry.
//   - labelRefusal (T5, instances_cli.go): maps the door's why_not codes
//     ("sidecars" among them) to the CLI's copy. Strings only. key-site /
//     lit:sidecars.
//
// No other unit: with the key added, the census at b1f135f8 rejects these
// seven alone.
//
// The M2 review fix wave (bd71618a..ffcb5d59) re-digests three of the new
// units; no record write is added and no class or kind changes:
//   - SetRecordFirstFleetBox: the live-coordinator refusal returns a
//     *FleetBoxCoordinatedError naming the coordinator's box (it unwraps to
//     ErrFleetBoxCoordinated). Still inside the updateRecord mutation; it
//     still only refuses or sets FleetBox, FleetBoxAt and FleetBoxMoved.
//   - Server.handleAPIInstanceLabel: read failures answer 503 with C37
//     (was 502); the writer's ErrFleetBoxNotFirst answers labelled_first;
//     a coordinated refusal names the box from the typed error; a CAS
//     conflict or ErrRecordMigrating answers changed. Refusal mapping only;
//     the one write is still provision.SetRecordFirstFleetBox.
//   - const#1: one more why_not code, labelled_first; codes only.
//     key-site / lit:sidecars, as before.
//
// The M2 re-review (37d1000b) re-digests Server.handleAPIInstanceLabel
// once more: an exhausted CAS conflict is no longer "changed" and falls to
// the unknown outcome (502, C38); ErrRecordMigrating stays "changed" (C35).
// Refusal mapping only; record-writer, kinds as before.
//
// c958a182 re-digests var linkedPolicies: one more pattern, POST
// /api/cli/apps/{account}/{app}/instances/{host}/label, as linkedRefuse,
// beside retry. A map literal of patterns, no record path built from it.
// key-site / lit:instances,lit:sidecars, as before.
func fleetRecordLabelsM2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), g6PoolWriteCensusInventory()...)
	repins := []censusEntry{
		{"cli.go", "instancesCommand", "key-site", "lit:instances", "9a8fa5c9006089fdb9216af4ccc3479120c42078f8ec2dcd44bbd9fdd41b008f"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "8b1dc68670eeea9f6ec35b48be89b1053e7f1e891da300146094b3d9f3fdf0dc"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "80d47792933c4974f143722437d8e40d729d72b798db5191d7a101aa4e6773d2"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-record-labels-m2 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("fleet-record-labels-m2 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/provision/fleetbox.go", "SetRecordFirstFleetBox", "record-writer", "key:SetRecordFirstFleetBox,key:updateRecord", "b0435a1118ed0030924cf9f7c2237b69da81c2812a8143b54b4bbe3a3504d846"},
		censusEntry{"internal/console/instancelabel.go", "Server.handleAPIInstanceLabel", "record-writer", "key:SetRecordFirstFleetBox", "9bd11fdb852f0863cad1f9729f0e980e6fc7a97b270c88c49efc5b295160a881"},
		censusEntry{"internal/console/instancelabel.go", "const#1", "key-site", "lit:sidecars", "334bfd116a2d382aaa5e888a4aa2e886e5cbe594258f75f9a8391389d713fc9d"},
		censusEntry{"instances_cli.go", "apiSession.instanceLabel", "key-site", "lit:instances", "a992fad34e129b61a6f0cd2d8ce3d9076afb2f6321b2dea6baacc6a5b6702a9b"},
		censusEntry{"instances_cli.go", "labelRefusal", "key-site", "lit:sidecars", "9a35dc620c892fa05d3b17e9fd8fff189c1fe0f716b6aad0df1317c64cf4c996"},
	)
}
