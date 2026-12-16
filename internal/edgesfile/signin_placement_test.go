package edgesfile

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestSigninPlacementPresence pins what ReadSnapshot says about the raw
// placement key (sign-in gate spec §8, "The placement value"): an absent
// key is the known placement "" (a box with no CARLOS_REGION writes none),
// a string is known, and null is unknown. A view nobody read says unknown.
func TestSigninPlacementPresence(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	files := map[string]string{
		"absent":  `{"v":1,"box":"absent","hosts":{}}`,
		"null":    `{"v":1,"box":"null","placement":null,"hosts":{}}`,
		"ie":      `{"v":1,"box":"ie","placement":"ie","hosts":{}}`,
		"empty":   `{"v":1,"box":"empty","placement":"","hosts":{}}`,
		"spelled": `{"v":1,"box":"spelled","placement":" ie ","hosts":{}}`,
		"upper":   `{"v":1,"box":"upper","PLACEMENT":"ie","hosts":{}}`,
	}
	for box, body := range files {
		if _, err := st.Put(ctx, Prefix+box+".json", []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := ReadSnapshot(ctx, st)
	if err != nil || !snap.Complete || len(snap.Files) != len(files) {
		t.Fatalf("snapshot %+v %v", snap, err)
	}
	want := map[string]struct {
		placement string
		known     bool
	}{
		"absent": {"", true}, "null": {"", false}, "ie": {"ie", true}, "empty": {"", true}, "spelled": {" ie ", true}, "upper": {"", false},
	}
	for _, f := range snap.Files {
		p, known := f.PlacementKnown()
		if w := want[f.Box]; p != w.placement || known != w.known {
			t.Errorf("%s: PlacementKnown() = %q, %v, want %q, %v", f.Box, p, known, w.placement, w.known)
		}
	}
	if _, known := (PlacementView{Placement: "ie"}).PlacementKnown(); known {
		t.Error("a view ReadSnapshot did not build says its placement is known")
	}
}
