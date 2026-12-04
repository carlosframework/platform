package release

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// The demo disk bound's pending-output cleanup (plan slice 1, step 4): the
// box runs WithBeforeStage's callback with the path before it writes a
// version it has not staged, and a callback that fails leaves the version
// unstaged and the route where it was. A version already in the store never
// calls it: there is no new output to make room for.
func TestPassBeforeStageRunsOnlyForANewOutputAndRefusesTheStage(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)
	addRoute(t, reg, "shop.example.com", "shop", "canary/x", true)

	var calls []string
	refuse := errors.New("cleanup could not read a pin source")
	hook := func(fail bool) PassOption {
		return WithBeforeStage(func(_ context.Context, path string) error {
			calls = append(calls, path)
			if fail {
				return refuse
			}
			return nil
		})
	}

	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("one"))
	if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := Pass(ctx, reg, s, pub, opt, nil, hook(true)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if len(calls) != 1 || calls[0] != VersionPath(opt, "bab", "v1", "shop") {
		t.Fatalf("calls = %v, want one for v1", calls)
	}
	if _, err := os.Lstat(VersionPath(opt, "bab", "v1", "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("v1 staged although its cleanup failed: %v", err)
	}
	if rt, _ := reg.Get("shop.example.com"); rt == nil || rt.Version != "" {
		t.Fatalf("route moved although nothing was staged: %+v", rt)
	}

	// The retry runs the cleanup first again, and stages once it passes.
	if err := Pass(ctx, reg, s, pub, opt, nil, hook(false)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %v, want the retry to run the cleanup", calls)
	}
	if rt, _ := reg.Get("shop.example.com"); rt == nil || rt.Version != "v1" {
		t.Fatalf("route = %+v, want v1 once the cleanup passed", rt)
	}

	// Already staged and live: nothing new to stage, no call.
	if err := Pass(ctx, reg, s, pub, opt, nil, hook(true)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %v, want none for a version already staged", calls)
	}
}

// WithRouteAdmission keeps a refused route out of the whole pass: a build
// already staged with the release's bytes is not reused and the route is
// not pointed live, while an admitted route in the same pass adopts. Once
// admitted, the refused route adopts its staged build.
func TestPassRouteAdmissionKeepsARefusedRouteOutOfThePass(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)
	addRoute(t, reg, "shop.example.com", "shop", "canary/x", true)
	addRoute(t, reg, "blog.example.com", "blog", "canary/x", true)
	for _, app := range []string{"shop", "blog"} {
		shipRelease(t, s, "bab", app, "v1", adoptPlatform, []byte(app+" one"))
		if err := Promote(ctx, s, priv, "bab", app, "canary/x", "v1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := StageArtifact(opt, "bab", "v1", "shop", []byte("shop one")); err != nil {
		t.Fatal(err)
	}
	asked := 0
	admit := func(refuse bool) PassOption {
		return WithRouteAdmission(func(rt registry.Route) error {
			asked++
			if refuse && rt.App == "shop" {
				return errors.New("not admitted")
			}
			return nil
		})
	}
	if err := Pass(ctx, reg, s, pub, opt, nil, admit(true)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if rt, _ := reg.Get("shop.example.com"); rt == nil || rt.Version != "" {
		t.Fatalf("a refused route adopted its staged build: %+v", rt)
	}
	if rt, _ := reg.Get("blog.example.com"); rt == nil || rt.Version != "v1" {
		t.Fatalf("an admitted route did not adopt: %+v", rt)
	}
	if v, _ := LiveVersion(opt, "shop.example.com"); v != "" || asked == 0 {
		t.Fatalf("refused route's live link %q (asked %d)", v, asked)
	}
	if err := Pass(ctx, reg, s, pub, opt, nil, admit(false)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if rt, _ := reg.Get("shop.example.com"); rt == nil || rt.Version != "v1" {
		t.Fatalf("admitted, the route did not adopt: %+v", rt)
	}
}
