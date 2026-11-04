package appconfig

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestCopiesDefaultsAndBounds(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if CopiesOf(nil) != 1 || CopiesOf(&Manifest{}) != 1 {
		t.Fatal("absent copies must resolve to one")
	}
	for _, n := range []int{-1, 0} {
		if _, err := SetCopies(ctx, s, "bab", "shop", n); err == nil {
			t.Fatalf("accepted %d", n)
		}
	}
	if n, err := SetCopies(ctx, s, "bab", "shop", 1); err != nil || n != 1 {
		t.Fatalf("default: %d %v", n, err)
	}
	if _, _, err := s.Get(ctx, Key("bab", "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default wrote config: %v", err)
	}
	before := Manifest{Schema: 1, App: "shop", Vars: map[string]Var{"A": {Kind: "env", Value: "1"}, "SECRET": {Kind: "secret", Envelope: "sealed", SealedTo: "key"}}, Swap: SwapHold, SwapConcurrency: 3, Interactive: true, ExecDelivery: ExecDeliveryFile}
	raw, _ := json.Marshal(before)
	if _, err := s.Put(ctx, Key("bab", "shop"), raw, ""); err != nil {
		t.Fatal(err)
	}
	if n, err := SetCopies(ctx, s, "bab", "shop", 2); err != nil || n != 2 {
		t.Fatalf("set: %d %v", n, err)
	}
	got, err := Get(ctx, s, "bab", "shop")
	if err != nil {
		t.Fatal(err)
	}
	before.Copies = 2
	if !reflect.DeepEqual(*got, before) {
		t.Fatalf("lost bundle fields: %+v", got)
	}
	if err := SetEnv(ctx, s, "bab", "shop", map[string]string{"B": "2"}); err != nil {
		t.Fatal(err)
	}
	got, _ = Get(ctx, s, "bab", "shop")
	if CopiesOf(got) != 2 {
		t.Fatal("ordinary writer lost copies")
	}
	if _, err := SetCopies(ctx, s, "bab", "shop", 1); err != nil {
		t.Fatal(err)
	}
	got, _ = Get(ctx, s, "bab", "shop")
	if got.Copies != 1 {
		t.Fatal("decrease lost the durable copies marker")
	}
}
