package main

import (
	"context"
	"encoding/json"
	"github.com/carlosframework/platform/internal/release"
	"net/http"
	"strings"
	"testing"
)

func TestShipStatelessKinds(t *testing.T) {
	for _, kind := range []string{"binary", "rootfs", "static"} {
		for _, stateless := range []bool{false, true} {
			err := shipStatelessRefusal(kind, stateless)
			if (err != nil) != (kind == "static" && stateless) {
				t.Fatalf("%s %v: %v", kind, stateless, err)
			}
		}
	}
}
func TestStatelessCheckEnvironment(t *testing.T) {
	b := &builtRootfs{stateless: true, procs: map[string]release.Process{}}
	for _, name := range []string{"web", "release", "worker"} {
		b.procs[name] = release.Process{Command: []string{"/app"}, Env: map[string]string{"CARLOS_DB": "/bad"}}
	}
	c := &rootfsCheck{b: b, volumes: []string{"run"}}
	for name := range b.procs {
		if _, ok := c.processVars(name)["CARLOS_DB"]; ok {
			t.Fatal("CARLOS_DB survives", name)
		}
		args := strings.Join(c.runArgs("ctr", name), " ")
		if strings.Contains(args, checkDataDir) || strings.Contains(args, checkDB) {
			t.Fatal("database mount survives", args)
		}
	}
}

func TestStatelessCheckCreatesNoDatabase(t *testing.T) {
	f := newFakeCheck(t)
	b := shopBuild(t, shopProcs())
	b.stateless = true
	if r := runRootfsCheck(context.Background(), f.rt(), b, "/probe/carlos", f.out); r.failed {
		t.Fatal(r.lines)
	}
	for _, args := range f.calls {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "CARLOS_DB") || strings.Contains(joined, "-data") || strings.Contains(joined, "_prepare") || strings.Contains(joined, checkDB) {
			t.Fatal("database operation:", joined)
		}
	}
	f.checkLeftNothing(t)
}

func TestStatelessRootfsAPIWireAndEcho(t *testing.T) {
	for _, echo := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "confirmed"}[echo], func(t *testing.T) {
			ts, parts := rootfsTestConsole(t, http.StatusCreated, map[string]any{"version": "v1", "stateless": echo})
			b := rootfsTestBuilt(t, []byte("image"), false)
			b.stateless = true
			_, err := newTestSession(ts.URL).shipRootfs(context.Background(), apiAcct{Seg: "bab"}, "shop", "v1", b, false, "", "")
			if (err != nil) != !echo {
				t.Fatalf("echo %v: %v", echo, err)
			}
			var meta map[string]any
			if err := json.Unmarshal((*parts)[0].body, &meta); err != nil {
				t.Fatal(err)
			}
			if meta["stateless"] != true {
				t.Fatalf("meta: %v", meta)
			}
		})
	}
}
