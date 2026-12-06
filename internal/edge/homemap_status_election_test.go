package edge

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/edgesfile"
)

// TestStatusElectsTheSameHomeAsTheEdge: the console's status door elects a
// host's home through edgesfile.ElectHomesForEveryReader, over the files
// edgesfile's ReadSnapshot reads (#396). For every row and every reader, one
// store holds the edges files and the reader's own file; a real homeMap for
// that reader refreshes from it and folds them (foldHomes); the door's
// election runs over a ReadSnapshot of the same store. The door must show
// the edge's answer (the same winning box and block, or no winner) or
// unknown, and never another home's answer. Each row also pins which of
// the two the door shows, so a door that said unknown everywhere fails.
//
// The readers are four edges that home nothing, so the fold's own-box
// exclusion plays no part: one on the eu-west-1/ie network 10.0.0.0/16
// with region HA on and off, and one in us-east-1 with region HA on and
// off. Only the first can dial a private address on that network, so a
// row with a private-only box is where they differ, and the door, which
// has no reader of its own, says unknown there.
//
// Not acceptance: the files are written by hand, not by the box's
// edgesFilePass.
func TestStatusElectsTheSameHomeAsTheEdge(t *testing.T) {
	const host = "shop.example.com"
	block := func(path, gen string, at int64) string {
		return fmt.Sprintf(`"assets":{"paths":[%q],"gen":%q,"at":%d,"primary":%q}`, path, gen, at, host)
	}
	public := func(box, eip, entry string) string {
		return fmt.Sprintf(`{"v":1,"box":%q,"eip":%q,"region":"eu-west-1","placement":"ie","hosts":{%q:{%s}}}`, box, eip, host, entry)
	}
	privateOnly := func(box, privateIP, entry string) string {
		return fmt.Sprintf(`{"v":1,"box":%q,"eip":"","private_ip":%q,"private_cidr":"10.0.0.0/16","region":"eu-west-1","placement":"ie","hosts":{%q:{%s}}}`, box, privateIP, host, entry)
	}
	const owner = `"account":"acct1","app":"shop"`
	const unknown = electionUnknown
	rows := []statusElectionRow{
		{"the higher stamp wins",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home","stamp":1,`+owner+`,`+block("/old/", "aaaaaaaaaaaaaaaa", 1761382800)),
				"box-b": public("box-b", "192.0.2.2", `"role":"home","stamp":2,`+owner+`,`+block("/assets/", "bbbbbbbbbbbbbbbb", 1761381000)),
			}, "box-b", "box-b", "box-b"},
		{"an undialable higher-stamped box loses to the reachable publisher",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home","stamp":1,`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
				"box-b": public("box-b", "", `"role":"home","stamp":9,`+owner+`,`+block("/new/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "box-a", "box-a", "box-a"},
		{"an undialable box earlier in key order does not hold the host",
			map[string]string{
				"box-a": public("box-a", "", `"role":"home","stamp":9,`+owner+`,`+block("/new/", "aaaaaaaaaaaaaaaa", 1761382800)),
				"box-b": public("box-b", "192.0.2.2", `"role":"home",`+owner),
			}, "box-b", "box-b", "box-b"},
		{"a private address that fails validation is no address",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home","stamp":1,`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
				"box-b": privateOnly("box-b", "169.254.169.254", `"role":"home","stamp":9,`+owner+`,`+block("/new/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "box-a", "box-a", "box-a"},
		{"only an undialable box publishes the host",
			map[string]string{
				"box-b": public("box-b", "", `"role":"home","stamp":9,`+owner+`,`+block("/new/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "", "", ""},
		{"a winning entry without assets publishes none",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home","stamp":1,`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761382800)),
				"box-b": public("box-b", "192.0.2.2", `"role":"home","stamp":2,`+owner),
			}, "box-b", "box-b", "box-b"},
		{"a route beats an alias with a higher stamp",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home",`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
				"box-b": public("box-b", "192.0.2.2", `"role":"home","alias":true,"stamp":9,`+owner+`,`+block("/img/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "box-a", "box-a", "box-a"},
		{"equal stamps keep the first file in key order",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home","stamp":3,`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
				"box-b": public("box-b", "192.0.2.2", `"role":"home","stamp":3,`+owner+`,`+block("/img/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "box-a", "box-a", "box-a"},
		{"key order is the bucket key's",
			map[string]string{
				"aaa": public("aaa", "192.0.2.1", `"role":"home",`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
				"zzz": public("zzz", "192.0.2.2", `"role":"home",`+owner+`,`+block("/img/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "aaa", "aaa", "aaa"},
		// A body whose box is not its key's is read by neither (hunt
		// H3-M4): the edge carries no parse of it, and the door's snapshot
		// is incomplete, which the door shows as unknown.
		{"a body naming another box than its key is no file to either",
			map[string]string{
				"aaa": public("zed", "192.0.2.1", `"role":"home",`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
			}, "", "", unknown},
		{"a role this build does not know takes no part",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home","stamp":1,`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
				"box-b": public("box-b", "192.0.2.2", `"role":"read","stamp":9,`+owner+`,`+block("/img/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "box-a", "box-a", "box-a"},
		{"a higher-stamped private-only box wins only inside its region",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home","stamp":1,`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
				"box-b": privateOnly("box-b", "10.0.1.2", `"role":"home","stamp":9,`+owner+`,`+block("/new/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "box-a", "box-b", unknown},
		{"a private-only box alone is a home inside its region only",
			map[string]string{
				"box-b": privateOnly("box-b", "10.0.1.2", `"role":"home","stamp":9,`+owner+`,`+block("/new/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "", "box-b", unknown},
		{"a host entry the edge cannot decode costs the edge that file",
			map[string]string{
				"box-a": public("box-a", "192.0.2.1", `"role":"home","stamp":1,`+owner+`,`+block("/assets/", "aaaaaaaaaaaaaaaa", 1761381000)),
				"box-b": public("box-b", "192.0.2.2", `"role":"home","stamp":"bad",`+owner+`,`+block("/new/", "bbbbbbbbbbbbbbbb", 1761382800)),
			}, "box-a", "box-a", unknown},
	}
	assertStatusElection(t, host, rows)
}

// electionUnknown is a row's door when the door shows unknown.
const electionUnknown = "(unknown)"

// statusElectionRow is one world of the status election table: its files,
// keyed by bucket key name, and each answer.
type statusElectionRow struct {
	name  string
	files map[string]string // bucket key name -> body
	// edgeHA is the in-region region HA reader's winner, edge every
	// other reader's; "" = no winner.
	edge, edgeHA string
	// door is what the door shows: a box, "" for no winner, or unknown.
	door string
}

// assertStatusElection runs every row for every reader: a real homeMap for
// that reader folds the files, and the door elects over a ReadSnapshot of
// the same store (TestStatusElectsTheSameHomeAsTheEdge).
func assertStatusElection(t *testing.T, host string, rows []statusElectionRow) {
	t.Helper()
	const unknown = electionUnknown
	readers := []struct {
		name, file  string
		privateDial bool
		inRegionHA  bool
	}{
		{"in-region/regionHA=on", `{"v":1,"box":"reader","eip":"192.0.2.9","private_ip":"10.0.1.9","private_cidr":"10.0.0.0/16","region":"eu-west-1","placement":"ie","hosts":{}}`, true, true},
		{"in-region/regionHA=off", `{"v":1,"box":"reader","eip":"192.0.2.9","private_ip":"10.0.1.9","private_cidr":"10.0.0.0/16","region":"eu-west-1","placement":"ie","hosts":{}}`, false, false},
		{"another-region/regionHA=on", `{"v":1,"box":"reader","eip":"198.51.100.9","private_ip":"10.5.1.9","private_cidr":"10.5.0.0/16","region":"us-east-1","placement":"us","hosts":{}}`, true, false},
		{"another-region/regionHA=off", `{"v":1,"box":"reader","eip":"198.51.100.9","private_ip":"10.5.1.9","private_cidr":"10.5.0.0/16","region":"us-east-1","placement":"us","hosts":{}}`, false, false},
	}
	for _, row := range rows {
		for _, rd := range readers {
			t.Run(row.name+"/"+rd.name, func(t *testing.T) {
				s := meshTestStore(t)
				putJSON(t, s, "control/edges/reader.json", rd.file)
				for name, body := range row.files {
					putJSON(t, s, "control/edges/"+name+".json", body)
				}
				m := newHomeMap(s, "reader")
				m.privateDial = rd.privateDial
				// A file the edge cannot parse is a partial poll, not a
				// failed refresh: Refresh still succeeds.
				refreshHomeMap(t, m)
				edgeBox, edgeAssets := "", (*edgesAssetsView)(nil)
				if h, ok := m.snapshot().hosts[host]; ok && h.dial {
					edgeBox, edgeAssets = h.box, h.assets
				}
				wantEdge := row.edge
				if rd.inRegionHA {
					wantEdge = row.edgeHA
				}
				if edgeBox != wantEdge {
					t.Fatalf("the home map elects %q, want %q", edgeBox, wantEdge)
				}

				snap, err := edgesfile.ReadSnapshot(context.Background(), s)
				if err != nil {
					t.Fatalf("ReadSnapshot: %v", err)
				}
				// An incomplete snapshot is unknown at the door
				// (console homeAssets).
				door := unknown
				var doorAssets *edgesfile.HostAssets
				if snap.Complete {
					won, split, err := edgesfile.ElectHomesForEveryReader(snap.Files)
					if err == nil && !split[host] {
						door, doorAssets = won[host].Box, won[host].Assets
					}
				}
				if door == unknown {
					if row.door != unknown {
						t.Fatalf("the door shows unknown (err %v), want %q", err, row.door)
					}
					return
				}
				if door != edgeBox {
					t.Fatalf("the door shows %q's answer, the home map elects %q", door, edgeBox)
				}
				if !sameAssetsBlock(doorAssets, edgeAssets) {
					t.Fatalf("the door reports %+v, the home map holds %+v", doorAssets, edgeAssets)
				}
				if door != row.door {
					t.Fatalf("the door shows %q, want %q", door, row.door)
				}
			})
		}
	}
}

// sameAssetsBlock compares the reader's decoded block with the edge's.
func sameAssetsBlock(a *edgesfile.HostAssets, b *edgesAssetsView) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return slices.Equal(a.Paths, b.Paths) && a.Gen == b.Gen && a.At == b.At && a.Primary == b.Primary
}

// TestStatusElectionAgreesOnBootingFleetHub (hub HA spec §3.3): a booting
// hub's fleet name (a "fleet" entry on a file with "fleet_serving") is
// elected by the door as the edge folds it, while a booting box's ordinary
// tenant name is elected by neither.
func TestStatusElectionAgreesOnBootingFleetHub(t *testing.T) {
	const host = "shop.example.com"
	booting := func(box, eip, top, entry string) string {
		return fmt.Sprintf(`{"v":1,"box":%q,"eip":%q,"region":"eu-west-1","placement":"ie","box_role":"booting","admitted":false,"drained":false%s,"hosts":{%q:{%s}}}`, box, eip, top, host, entry)
	}
	const owner = `"account":"acct1","app":"shop"`
	assertStatusElection(t, host, []statusElectionRow{
		{"a booting fleet hub is elected",
			map[string]string{
				"hub": booting("hub", "192.0.2.1", `,"fleet_serving":true`, `"role":"home","fleet":true,`+owner),
			}, "hub", "hub", "hub"},
		{"a booting ordinary tenant is not elected",
			map[string]string{
				"box-a": booting("box-a", "192.0.2.1", `,"fleet_serving":true`, `"role":"home",`+owner),
			}, "", "", ""},
	})
}
