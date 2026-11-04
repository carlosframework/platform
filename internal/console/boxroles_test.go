package console

import (
	"context"
	"encoding/json"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
	"testing"
)

func TestAdmissionWithdrawalWindow(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	for _, phase := range []string{"serve", "booting", "drain", "platform", "serve"} {
		body := map[string]any{"v": 1, "box": "box", "eip": "203.0.113.1", "region": "eu-west-1", "placement": "ie", "box_role": phase, "admitted": phase != "booting", "drained": false, "hosts": map[string]any{"shop.example.com": map[string]any{"role": "home"}}, "namespace": map[string]any{"shop.example.com": map[string]any{"platform": true}}}
		if phase == "booting" {
			body["hosts"] = map[string]any{}
		}
		b, _ := json.Marshal(body)
		_, etag, _ := s.Get(ctx, edgesfile.Key("box"))
		if _, err := s.Put(ctx, edgesfile.Key("box"), b, etag); err != nil {
			t.Fatal(err)
		}
		joined := loadEdgesJoin(ctx, s)
		if phase == "serve" {
			if len(joined["shop.example.com"]) != 1 {
				t.Fatal(joined)
			}
		} else if len(joined["shop.example.com"]) != 0 {
			t.Fatalf("%s reported serving: %v", phase, joined)
		}
		snap, err := edgesfile.ReadSnapshot(ctx, s)
		if err != nil || len(snap.Files) != 1 {
			t.Fatal(snap, err)
		}
		f := snap.Files[0]
		f.Fresh = true
		if got := servingFiles(edgesfile.Snapshot{Files: []edgesfile.PlacementView{f}}, "shop.example.com", func(edgesfile.PlacementView) bool { return true }); (len(got) == 1) != (phase == "serve") {
			t.Fatal(phase, got)
		}
		if phase != "serve" && foldCapability(placementCapability{}, f).Reachable {
			t.Fatal("closed box is placement target")
		}
		if string(f.BoxRole) != `"`+phase+`"` {
			t.Fatal("lost diagnostic role", string(f.BoxRole))
		}
	}
}
