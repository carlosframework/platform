package host

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Storage generations, Task 1: the departure scan reads a generations
// release marker (carlos_release_g, owner ;gen=1) and a held generations
// lock (carlos_generation) as it reads the ordinary formats: the dead box's
// marker or lock matches its departure, another box's is unrelated, and a
// record whose owner is not its own format's marker owner is neither.
func TestDepartureScanReadsGenerationsLocks(t *testing.T) {
	const dead, deadIID, life = "dead", "i-1123456789abcdef0", "life"
	decode := func(t *testing.T, body []byte) hafresh.View {
		t.Helper()
		v, err := hafresh.DecodeLock(body, `"e"`)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	marker := func(t *testing.T, gen bool, box, iid string) []byte {
		t.Helper()
		b, err := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: box, IID: iid, Lifetime: life, Gen: gen})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	held := func(t *testing.T, gen bool, box, iid string) []byte {
		t.Helper()
		l := hafresh.Lock{Generation: 5, ExpiresAt: time.Now().Add(-time.Minute).UTC(), Owner: hafresh.OwnerFor(hafresh.Self{Ref: box, IID: iid}, 7, true)}
		if gen {
			l.GenName = replicagen.Name(5)
		}
		b, _ := json.Marshal(l)
		return b
	}
	for _, gen := range []bool{false, true} {
		for _, c := range []struct {
			name             string
			body             func(*testing.T) []byte
			match, unrelated bool
		}{
			{"dead box's marker", func(t *testing.T) []byte { return marker(t, gen, dead, deadIID) }, true, false},
			{"another box's marker", func(t *testing.T) []byte { return marker(t, gen, "b", "i-b") }, false, true},
			{"dead box's lock", func(t *testing.T) []byte { return held(t, gen, dead, deadIID) }, true, false},
			{"another box's lock", func(t *testing.T) []byte { return held(t, gen, "b", "i-b") }, false, true},
			// The record in one format under the other format's owner.
			{"owner of the other format", func(t *testing.T) []byte {
				var raw map[string]any
				if err := json.Unmarshal(marker(t, gen, dead, deadIID), &raw); err != nil {
					t.Fatal(err)
				}
				raw["owner"] = hafresh.MarkerOwner(hafresh.Marker{Box: dead, IID: deadIID, Gen: !gen})
				b, _ := json.Marshal(raw)
				return b
			}, false, false},
		} {
			name := "ordinary, "
			if gen {
				name = "generations, "
			}
			t.Run(name+c.name, func(t *testing.T) {
				v := decode(t, c.body(t))
				if v.Generations() != gen {
					t.Fatalf("decoded format %v, want %v", v.Generations(), gen)
				}
				if got := MatchesDeparture(v, dead, deadIID, life); got != c.match {
					t.Fatalf("MatchesDeparture %v, want %v", got, c.match)
				}
				if got := unrelatedDepartureLock(v, dead, deadIID); got != c.unrelated {
					t.Fatalf("unrelatedDepartureLock %v, want %v", got, c.unrelated)
				}
			})
		}
	}
}
