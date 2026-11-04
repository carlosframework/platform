package console

import (
	"encoding/json"
	"testing"
	"time"
)

func TestGroupNameHomeElection(t *testing.T) {
	const host = "shop.example.com"
	fx, _ := assetsFixture(t, "group-name-election")
	for _, box := range []string{"a-closed", "z-alias"} {
		alias := box == "z-alias"
		f := map[string]any{"v": 1, "box": box, "eip": "192.0.2.1", "box_role": "serve", "admitted": alias, "drained": false,
			"hosts": map[string]any{host: map[string]any{"role": "home", "alias": alias, "account": box, "app": "shop", "assets": statusBlock([]string{"/assets/"}, box, time.Now())}}}
		body, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fx.rel.Put(t.Context(), "control/edges/"+box+".json", body, ""); err != nil {
			t.Fatal(err)
		}
	}
	blocks, split, known := fx.srv.homeAssets(t.Context(), "a-closed", "shop")
	if !known || len(split) != 0 || blocks[host] != nil {
		t.Fatalf("closed route elected foreign alias assets: %v %v %v", blocks, split, known)
	}
}
