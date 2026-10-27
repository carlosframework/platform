package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// A rootfs row comes from its record: its runtime and hibernation are fixed
// at mint, and this box verb's full-row Upsert would rewrite its socket,
// database path and flags. So `carlos add` over an existing rootfs host is
// refused before any write; a binary row re-adds as it always has.
func TestAddRefusesAnExistingRootfsHost(t *testing.T) {
	bin := buildCarlos(t)
	regPath := filepath.Join(t.TempDir(), "registry.db")
	scratch := t.TempDir()
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t)
		// pick() walks cwd ancestors for .carlos/config, so the subprocess must not run from the real checkout.
		cmd.Dir = scratch
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	const host = "shop.example.com"
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", App: "shop", Account: "ops",
		Socket: provision.NestedSocket(host), Runtime: registry.RuntimeRootfsV1, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	before, err := reg.Get(host)
	if err != nil || before == nil {
		t.Fatalf("Get before = %+v, %v", before, err)
	}
	for _, args := range [][]string{
		{"add", "-registry", regPath, "-app", "shop", host},
		{"add", "-registry", regPath, "-app", "shop", "-hibernate", host},
	} {
		out, err := run(args...)
		if err == nil {
			t.Fatalf("carlos %v over a rootfs row: want non-zero exit, got 0\n%s", args, out)
		}
		if !strings.Contains(out, host) || !strings.Contains(out, "rootfs") || !strings.Contains(out, "record") {
			t.Errorf("refusal does not name the host and the record:\n%s", out)
		}
		after, err := reg.Get(host)
		if err != nil || after == nil {
			t.Fatalf("Get after = %+v, %v", after, err)
		}
		if *after != *before {
			t.Fatalf("a refused add changed the rootfs row:\n before %+v\n after  %+v", *before, *after)
		}
	}

	const blog = "blog.example.com"
	if out, err := run("add", "-registry", regPath, "-app", "blog", blog); err != nil {
		t.Fatalf("add a binary row: %v\n%s", err, out)
	}
	out, err := run("add", "-registry", regPath, "-app", "blog", "-hibernate", blog)
	if err != nil {
		t.Fatalf("re-add a binary row: %v\n%s", err, out)
	}
	if !strings.Contains(out, "updated") {
		t.Errorf("re-add of a binary row did not report an update:\n%s", out)
	}
	if got, err := reg.Get(blog); err != nil || got == nil || !got.Hibernate || got.Runtime != "" {
		t.Fatalf("binary row after a re-add = %+v, %v, want it hibernating and binary", got, err)
	}
}

// The rootfs refusal is atomic with add's write: a rootfs row minted after
// runAdd's read and before its write (the addBeforeWrite seam, in a
// re-executed test binary because the refusal is a log.Fatal) is refused,
// whether it is the same tenant (whose nested paths a plain Upsert would
// overwrite) or another (whose runtime Upsert's re-tenancy arm would clear).
func TestAddRefusesARootfsRowMintedAfterItsRead(t *testing.T) {
	for _, tenant := range []string{"same", "other"} {
		t.Run(tenant, func(t *testing.T) {
			regPath := filepath.Join(t.TempDir(), "registry.db")
			cmd := exec.Command(os.Args[0], "-test.run=^TestAddRaceHelper$")
			cmd.Env = carlosTestEnv(t, "CARLOS_ADD_RACE_HELPER="+tenant, "CARLOS_ADD_RACE_REGISTRY="+regPath,
				"CARLOS_DATA_DIR="+t.TempDir())
			cmd.Dir = t.TempDir()
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("carlos add over a rootfs row minted after its read: want a refusal, got exit 0\n%s", out)
			}
			if !strings.Contains(string(out), "add shop.example.com: the row runs a rootfs image") {
				t.Fatalf("the add did not fail with the rootfs refusal:\n%s", out)
			}
			reg, err := registry.Open(regPath)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			got, err := reg.Get("shop.example.com")
			if err != nil || got == nil {
				t.Fatalf("Get = %+v, %v", got, err)
			}
			if want := raceMintedRow(tenant); *got != want {
				t.Fatalf("a refused add changed the minted rootfs row:\n got  %+v\n want %+v", *got, want)
			}
		})
	}
}

// raceMintedRow is the rootfs row TestAddRaceHelper mints between runAdd's
// read and its write, as Get returns it.
func raceMintedRow(tenant string) registry.Route {
	const host = "shop.example.com"
	rt := registry.Route{Host: host, Kind: "instance", App: "shop", Account: "ops",
		Socket: provision.NestedSocket(host), DBPath: "/data/instances/i/" + host + ".db",
		Runtime: registry.RuntimeRootfsV1, Status: "ready", CreatedAt: 1700000000}
	if tenant == "other" {
		rt.Account, rt.App = "acctone", "blog"
	}
	return rt
}

// TestAddRaceHelper is the child of TestAddRefusesARootfsRowMintedAfterItsRead.
func TestAddRaceHelper(t *testing.T) {
	tenant, regPath := os.Getenv("CARLOS_ADD_RACE_HELPER"), os.Getenv("CARLOS_ADD_RACE_REGISTRY")
	if tenant == "" {
		t.Skip("the child of TestAddRefusesARootfsRowMintedAfterItsRead")
	}
	addBeforeWrite = func(host string) {
		reg, err := registry.Open(regPath)
		if err != nil {
			t.Fatal(err)
		}
		defer reg.Close()
		if err := reg.Upsert(raceMintedRow(tenant)); err != nil {
			t.Fatal(err)
		}
	}
	runAdd([]string{"-registry", regPath, "-app", "shop", "shop.example.com"})
}

// carlos route --hibernate over a row with a runtime is refused before any
// other rail or dry-run plan, and writes nothing.
func TestRouteHibernateRefusesARootfsRow(t *testing.T) {
	bin := buildCarlos(t)
	regPath := filepath.Join(t.TempDir(), "registry.db")
	scratch := t.TempDir()
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	const host = "shop.example.com"
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", App: "shop", Account: "ops",
		Socket: provision.NestedSocket(host), Runtime: registry.RuntimeRootfsV1, Hibernate: true, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	before, err := reg.Get(host)
	if err != nil || before == nil {
		t.Fatalf("Get before = %+v, %v", before, err)
	}
	for _, args := range [][]string{
		{"route", "-registry", regPath, "-host", host, "-hibernate=false"},
		{"route", "-registry", regPath, "-host", host, "-hibernate=false", "-dry-run"},
		{"route", "-registry", regPath, "-host", host, "-hibernate"},
	} {
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t)
		cmd.Dir = scratch
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("carlos %v over a rootfs row: want non-zero exit, got 0\n%s", args, out)
		}
		if !strings.Contains(string(out), "route: "+host+": the row runs a rootfs image") {
			t.Errorf("carlos %v: not the rootfs refusal:\n%s", args, out)
		}
		if strings.Contains(string(out), "(dry run)") {
			t.Errorf("carlos %v: printed a dry-run plan before refusing:\n%s", args, out)
		}
		after, err := reg.Get(host)
		if err != nil || after == nil || *after != *before {
			t.Fatalf("carlos %v changed the rootfs row: %+v, %v", args, after, err)
		}
	}
}
