package replicas

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"testing"
)

func TestReplicaAssignmentShape(t *testing.T) {
	good := Assignment{Revision: 3, Desired: 2, Boxes: []string{"a", "b"}, Retiring: []string{"c", "d"}}
	if err := ValidateAssignment(good); err != nil {
		t.Fatal(err)
	}
	if !good.Contains("a") || good.Contains("c") || (*Assignment)(nil).Contains("a") {
		t.Fatal("membership includes a retirement or omits a member")
	}
	for name, a := range map[string]Assignment{
		"duplicates": {Desired: 3, Boxes: []string{"a", "a"}},
		"unsorted":   {Desired: 2, Boxes: []string{"b", "a"}},
		"too-many":   {Desired: 1, Boxes: []string{"a", "b"}},
		"bad-label":  {Desired: 1, Boxes: []string{"../a"}},
		"zero":       {}, "negative": {Desired: -1},
		"retiring-duplicates": {Desired: 1, Retiring: []string{"a", "a"}},
		"retiring-unsorted":   {Desired: 1, Retiring: []string{"b", "a"}},
		"retiring-bad-label":  {Desired: 1, Retiring: []string{"A"}},
		"overlap":             {Desired: 1, Boxes: []string{"a"}, Retiring: []string{"a"}},
	} {
		t.Run(name, func(t *testing.T) {
			if ValidateAssignment(a) == nil {
				t.Fatal("invalid assignment accepted")
			}
		})
	}
	for _, raw := range []string{`{"desired":1,"desired":2}`, `{"desired":1,"Boxes":["a"]}`, `null`} {
		var a Assignment
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			t.Fatalf("record decode blocked: %s: %v", raw, err)
		}
		if ValidateAssignment(a) == nil {
			t.Fatalf("ambiguous wire shape authorized: %s", raw)
		}
	}
}

func TestReplicaPlaceStableDistinctAndReordered(t *testing.T) {
	current := Assignment{Revision: 7, Desired: 3, Boxes: []string{"a", "b"}, Retiring: []string{"z"}}
	candidates := []Candidate{{"a", 90, true}, {"b", 80, true}, {"c", 2, true}, {"d", 2, true}, {"z", 0, true}, {"e", 0, false}, {"c", 2, true}}
	want := Assignment{Revision: 7, Desired: 3, Boxes: []string{"a", "b", "c"}, Retiring: []string{"z"}}
	saved, _ := json.Marshal(current)
	for i := 0; i < 30; i++ {
		rand.New(rand.NewSource(int64(i))).Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
		got, err := Place(current, candidates)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("placement %+v, %v; want %+v", got, err, want)
		}
		again, err := Place(got, candidates)
		if err != nil || !reflect.DeepEqual(again, got) {
			t.Fatal("placement rebalanced")
		}
	}
	after, _ := json.Marshal(current)
	if string(saved) != string(after) {
		t.Fatal("placement mutated input")
	}
}

func TestReplicaPlaceRetirementAndShortfall(t *testing.T) {
	current := Assignment{Revision: 4, Desired: 2, Boxes: []string{"a", "b"}}
	got, err := Place(current, []Candidate{{"a", 9, true}, {"b", 0, false}, {"a", 9, true}})
	if err != nil || !reflect.DeepEqual(got, Assignment{Revision: 4, Desired: 2, Boxes: []string{"a"}, Retiring: []string{"b"}}) {
		t.Fatalf("shortfall: %+v %v", got, err)
	}
	current.Desired = 1
	got, err = Place(current, []Candidate{{"a", 9, true}, {"b", 0, true}})
	if err != nil || !reflect.DeepEqual(got, Assignment{Revision: 4, Desired: 1, Boxes: []string{"a"}, Retiring: []string{"b"}}) {
		t.Fatalf("scale down: %+v %v", got, err)
	}
	for _, cs := range [][]Candidate{{{"a", 1, true}, {"a", 2, true}}, {{"a", 1, true}, {"a", 1, false}}, {{"../a", 1, true}}} {
		if _, err := Place(Assignment{Desired: 2}, cs); err == nil {
			t.Fatal("ambiguous candidates accepted")
		}
	}
}

func TestReplicaAssignmentInvalidShapesDecodeButRefuse(t *testing.T) {
	for _, raw := range []string{
		`{"desired":0}`, `{"desired":-1}`, `{"desired":1,"boxes":["a","b"]}`, `{"desired":2,"boxes":["a","a"]}`, `{"desired":1,"boxes":["../a"]}`, `{"desired":1,"boxes":["a"],"retiring":["a"]}`, `{"desired":1,"retiring":["a","a"]}`, `{"desired":1,"Desired":2}`, `{"desired":1,"desired":2}`, `{"desired":"1"}`, `{"desired":1,"boxes":null}`, `{"desired":1,"boxes":false}`, `[]`,
	} {
		t.Run(raw, func(t *testing.T) {
			var a Assignment
			if err := json.Unmarshal([]byte(raw), &a); err != nil {
				t.Fatal("decode failed", err)
			}
			if ValidateAssignment(a) == nil {
				t.Fatal("invalid shape authorized membership")
			}
			b, err := json.Marshal(a)
			if err != nil {
				t.Fatal(err)
			}
			var again Assignment
			if err := json.Unmarshal(b, &again); err != nil || ValidateAssignment(again) == nil {
				t.Fatalf("roundtrip repaired malformed input: %s %v", b, err)
			}
		})
	}
	var future Assignment
	if err := json.Unmarshal([]byte(`{"desired":1,"boxes":["a"],"future":{"opaque":9007199254740993}}`), &future); err != nil {
		t.Fatal(err)
	}
	if ValidateAssignment(future) != nil || !future.Contains("a") || !future.HasUnknownFields() {
		t.Fatal("future field broke known membership")
	}
	if _, err := Place(future, []Candidate{{Label: "a", Eligible: true}}); err == nil {
		t.Fatal("placement silently discarded unknown field")
	}
}
