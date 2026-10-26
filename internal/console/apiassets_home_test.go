package console

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
)

// The status door elects the home an edge dials (homeAssets, through
// edgesfile.ElectHomesForEveryReader), lifetime pairs included: two unstamped home entries for one host order by (incarnation,
// serving_seq), and the door reports the block of the box the edge's own
// fold picks (edge.FoldedHome).
func TestHomeAssetsElectsTheEdgesHomeByLifetimePair(t *testing.T) {
	const host = "shop.example.com"
	for _, c := range []struct {
		name         string
		aPair, bPair [2]uint64
		want         string
	}{
		{"one lifetime, the higher serving_seq", [2]uint64{1, 1}, [2]uint64{1, 2}, "box-b"},
		{"a later incarnation over a higher serving_seq", [2]uint64{1, 9}, [2]uint64{2, 0}, "box-b"},
		{"equal pairs keep the first file", [2]uint64{1, 1}, [2]uint64{1, 1}, "box-a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bodies := map[string][]byte{}
			var files []edgesFilePlacementView
			for _, b := range []struct {
				box  string
				pair [2]uint64
			}{{"box-a", c.aPair}, {"box-b", c.bPair}} {
				entry := fmt.Sprintf(`{"role":"home","incarnation":%d,"serving_seq":%d,"assets":{"paths":["/static/"],"gen":"gen-of-%s","at":1}}`, b.pair[0], b.pair[1], b.box)
				body := fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.%d","hosts":{%q:%s}}`, b.box, len(files)+1, host, entry)
				bodies[edgesfile.Key(b.box)] = []byte(body)
				var f edgesFilePlacementView
				if err := json.Unmarshal([]byte(body), &f); err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}
			edgeBox, ok, err := edge.FoldedHome(bodies, "box-c", host)
			if err != nil || !ok {
				t.Fatalf("edge fold: %q %v %v", edgeBox, ok, err)
			}
			if edgeBox != c.want {
				t.Fatalf("fixture: the edge dials %s, want %s", edgeBox, c.want)
			}
			got := electedBlock(t, files, host)
			if got == nil || got.Gen != "gen-of-"+edgeBox {
				t.Fatalf("status reports %+v, want the block of %s, the box the edge dials", got, edgeBox)
			}
		})
	}
}

// Two aliases compare pairs only when they name one target, as the edge's
// fold does; a stamp outranks any pair.
func TestHomeAssetsAliasTargetsAndStampsAsTheEdge(t *testing.T) {
	const host = "alias.example.com"
	for _, c := range []struct {
		name string
		a, b string
		want string
	}{
		{"one target: the higher pair", `"alias":true,"target_host":"shop.example.com","incarnation":1,"serving_seq":1`, `"alias":true,"target_host":"shop.example.com","incarnation":1,"serving_seq":2`, "box-b"},
		{"two targets: the first file", `"alias":true,"target_host":"shop.example.com","incarnation":1,"serving_seq":1`, `"alias":true,"target_host":"shop.example.net","incarnation":5,"serving_seq":5`, "box-a"},
		{"a stamp over a pair", `"stamp":5`, `"incarnation":3,"serving_seq":3`, "box-a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bodies := map[string][]byte{}
			var files []edgesFilePlacementView
			for i, b := range []struct{ box, fields string }{{"box-a", c.a}, {"box-b", c.b}} {
				entry := fmt.Sprintf(`{"role":"home",%s,"assets":{"paths":["/static/"],"gen":"gen-of-%s","at":1}}`, b.fields, b.box)
				body := fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.%d","hosts":{%q:%s}}`, b.box, i+1, host, entry)
				bodies[edgesfile.Key(b.box)] = []byte(body)
				var f edgesFilePlacementView
				if err := json.Unmarshal([]byte(body), &f); err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}
			edgeBox, ok, err := edge.FoldedHome(bodies, "box-c", host)
			if err != nil || !ok || edgeBox != c.want {
				t.Fatalf("fixture: the edge dials %q (%v %v), want %s", edgeBox, ok, err, c.want)
			}
			if got := electedBlock(t, files, host); got == nil || got.Gen != "gen-of-"+edgeBox {
				t.Fatalf("status reports %+v, want the block of %s", got, edgeBox)
			}
		})
	}
}

// electedBlock is the block the status door reports for host over files:
// homeAssets' election (edgesfile.ElectHomesForEveryReader) without the
// store read. A split or unelected host is nil.
func electedBlock(t *testing.T, files []edgesFilePlacementView, host string) *edgesfile.HostAssets {
	t.Helper()
	won, split, err := edgesfile.ElectHomesForEveryReader(files)
	if err != nil {
		t.Fatal(err)
	}
	if split[host] {
		return nil
	}
	e, ok := won[host]
	if !ok {
		return nil
	}
	return e.Assets
}
