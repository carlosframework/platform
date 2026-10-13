package provision

import (
	"strings"
	"testing"
)

func TestPlan14LegacyDeclarationCannotDisappear(t *testing.T) {
	e := classifiedRootRead{rootReadEntry: rootReadEntry{File: "internal/host/agent.go", Unit: "systemctlStartUnit", Kinds: "file:Command@10", Digest: strings.Repeat("a", 64)}, Class: "legacy", Task: "accepted-legacy", Basis: "accepted-legacy;rev3=J1;basis=root-route"}
	key := e.File + ":" + e.Unit
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{key: e}, Legacy: map[string]bool{rootReadLegacyFingerprint(e): true}, Frozen: map[string]classifiedRootRead{key: e}, Removed: map[string]string{}}
	scan := rootReadScan{Declarations: map[string]string{key: e.Digest}}
	if errs := checkRootReadDeclarations(scan, inv); len(errs) != 0 {
		t.Fatal(errs)
	}
	delete(inv.Entries, key)
	scan.Declarations[key] = strings.Repeat("b", 64)
	if errs := checkRootReadDeclarations(scan, inv); len(errs) == 0 {
		t.Fatal("changed declaration with no read sites and no TSV row escaped")
	}
	inv.Entries[key] = e
	if errs := checkRootReadDeclarations(scan, inv); len(errs) == 0 {
		t.Fatal("changed declaration body escaped frozen identity")
	}
	promoted := e
	promoted.Class = "authority"
	promoted.Task = "C"
	promoted.Basis = "reviewed delegation"
	promoted.Kinds = ""
	promoted.Digest = scan.Declarations[key]
	inv.Entries[key] = promoted
	if errs := checkRootReadDeclarations(scan, inv); len(errs) != 0 {
		t.Fatal(errs)
	}
	delete(scan.Declarations, key)
	if errs := checkRootReadDeclarations(scan, inv); len(errs) == 0 {
		t.Fatal("removed declaration needs explicit removal")
	}
	delete(inv.Entries, key)
	inv.Removed[key] = "C; removed obsolete delegate after reviewed root authority conversion"
	if errs := checkRootReadDeclarations(scan, inv); len(errs) != 0 {
		t.Fatal(errs)
	}
	scan.Declarations[key] = e.Digest
	if errs := checkRootReadDeclarations(scan, inv); len(errs) == 0 {
		t.Fatal("removal disposition hid a surviving declaration")
	}
}

func TestPlan14MovesOverlayPreservesLegacySeal(t *testing.T) {
	root := censusRoot(t)
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	if err := loadRootReadInventory(root+"/internal/provision/testdata/plan14-root-reads.tsv", &inv, false); err != nil {
		t.Fatal(err)
	}
	baseline := make(map[string]bool, len(inv.Legacy))
	for hash := range inv.Legacy {
		baseline[hash] = true
	}
	if err := loadRootReadInventory(root+"/internal/provision/testdata/plan14-root-reads-moves.tsv", &inv, true); err != nil {
		t.Fatal(err)
	}
	for hash := range baseline {
		if !inv.Legacy[hash] {
			t.Fatalf("overlay removed frozen identity %s", hash)
		}
	}
	if got := rootReadLegacySeal(inv); got != "fddd1cfd0391db80770074c47156dca161c5618d0d92da08669aea2cc22dcf9e" {
		t.Fatalf("overlay changed approved legacy set: %s", got)
	}
}

func TestPlan14MergeOverlayPreservesLegacySeal(t *testing.T) {
	root := censusRoot(t)
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	for i, name := range []string{"plan14-root-reads.tsv", "plan14-root-reads-moves.tsv"} {
		if err := loadRootReadInventory(root+"/internal/provision/testdata/"+name, &inv, i > 0); err != nil {
			t.Fatal(err)
		}
	}
	original := make(map[string]bool, len(inv.Legacy))
	for hash := range inv.Legacy {
		original[hash] = true
	}
	if err := loadRootReadInventory(root+"/internal/provision/testdata/plan14-root-reads-merge.tsv", &inv, true); err != nil {
		t.Fatal(err)
	}
	for hash := range original {
		if !inv.Legacy[hash] {
			t.Fatalf("merge removed original freeze %s", hash)
		}
	}
	const seal = "c88a37629c95dd397beeb95f5ef101438fa884ac04dc4435aa55387b897d393c"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	key := "internal/provision/reconcile.go:routeFor"
	if inv.Removed[key] == "" {
		t.Fatal("renamed declaration lost its explicit removal disposition")
	}
	if _, present := inv.Entries[key]; present {
		t.Fatal("removed declaration still classified")
	}
	inv.Legacy[strings.Repeat("0", 64)] = true
	if errs := checkRootReadLegacy(inv, seal); len(errs) == 0 {
		t.Fatal("new freeze entry accepted without a ruling")
	}
}

func TestPlan14Merge3OverlayPreservesLegacySeal(t *testing.T) {
	root := censusRoot(t)
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	for i, name := range []string{"plan14-root-reads.tsv", "plan14-root-reads-moves.tsv", "plan14-root-reads-merge.tsv", "plan14-root-reads-fix1.tsv", "plan14-root-reads-fix2.tsv"} {
		if err := loadRootReadInventory(root+"/internal/provision/testdata/"+name, &inv, i > 0); err != nil {
			t.Fatal(err)
		}
	}
	if errs := checkRootReadLegacy(inv, "c3351f27f6467fc33b319b36a7e64b75b2d992232f956d9c6243cc49e0c05396"); len(errs) != 0 {
		t.Fatal(errs)
	}
	original := make(map[string]bool, len(inv.Legacy))
	for hash := range inv.Legacy {
		original[hash] = true
	}
	if err := loadRootReadInventory(root+"/internal/provision/testdata/plan14-root-reads-merge3.tsv", &inv, true); err != nil {
		t.Fatal(err)
	}
	for hash := range original {
		if !inv.Legacy[hash] {
			t.Fatalf("merge3 removed original freeze %s", hash)
		}
	}
	if len(inv.Legacy) != len(original)+3 {
		t.Fatal("merge ruling 3 permits exactly three new frozen declarations")
	}
	const seal = "65dba959f80cc47e9fd99be145ba8b24bb3b37ffaf77b47d1b9cc3e01da14b47"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	for _, key := range []string{"internal/host/instancekeys.go:backfillInstanceKeys", "internal/host/instancekeys.go:keyBackfillInSlot.BackfillInstanceKey", "internal/host/layoutleg.go:activatorStart.Run"} {
		e := inv.Entries[key]
		if e.Class != "legacy" || e.Task != "accepted-legacy" || !strings.HasPrefix(e.Basis, "accepted-legacy;rev3=merge-ruling-3;") {
			t.Fatalf("wrong hotfix disposition: %+v", e)
		}
	}
	if inv.Entries["internal/host/agent.go:runAgent"].Class != "authority" {
		t.Fatal("runAgent lost kept authority")
	}
	inv.Legacy[strings.Repeat("0", 64)] = true
	if errs := checkRootReadLegacy(inv, seal); len(errs) == 0 {
		t.Fatal("unapproved legacy fingerprint accepted")
	}
}

func TestPlan14Fix4OverlayPreservesLegacySeal(t *testing.T) {
	root := censusRoot(t)
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	for i, name := range []string{"plan14-root-reads.tsv", "plan14-root-reads-moves.tsv", "plan14-root-reads-merge.tsv", "plan14-root-reads-fix1.tsv", "plan14-root-reads-fix2.tsv", "plan14-root-reads-merge3.tsv"} {
		if err := loadRootReadInventory(root+"/internal/provision/testdata/"+name, &inv, i > 0); err != nil {
			t.Fatal(err)
		}
	}
	seal := rootReadLegacySeal(inv)
	if err := loadRootReadInventory(root+"/internal/provision/testdata/plan14-root-reads-fix4.tsv", &inv, true); err != nil {
		t.Fatal(err)
	}
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if seal != "65dba959f80cc47e9fd99be145ba8b24bb3b37ffaf77b47d1b9cc3e01da14b47" {
		t.Fatal("unexpected legacy seal", seal)
	}
}

func TestPlan14Fix5OverlayPreservesLegacySeal(t *testing.T) {
	root := censusRoot(t)
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	for i, name := range []string{"plan14-root-reads.tsv", "plan14-root-reads-moves.tsv", "plan14-root-reads-merge.tsv", "plan14-root-reads-fix1.tsv", "plan14-root-reads-fix2.tsv", "plan14-root-reads-merge3.tsv", "plan14-root-reads-fix4.tsv"} {
		if err := loadRootReadInventory(root+"/internal/provision/testdata/"+name, &inv, i > 0); err != nil {
			t.Fatal(err)
		}
	}
	seal := rootReadLegacySeal(inv)
	if err := loadRootReadInventory(root+"/internal/provision/testdata/plan14-root-reads-fix5.tsv", &inv, true); err != nil {
		t.Fatal(err)
	}
	if err := loadRootReadInventory(root+"/internal/provision/testdata/plan14-root-reads-fix6.tsv", &inv, true); err != nil {
		t.Fatal(err)
	}
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if seal != "65dba959f80cc47e9fd99be145ba8b24bb3b37ffaf77b47d1b9cc3e01da14b47" {
		t.Fatal("unexpected legacy seal", seal)
	}
}

// Census ruling zddr3 (#272): the placement shim's overlay, loaded after fix6.
func TestPlan14Zddr3OverlayPreservesLegacySeal(t *testing.T) {
	root := censusRoot(t)
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	for i, name := range []string{"plan14-root-reads.tsv", "plan14-root-reads-moves.tsv", "plan14-root-reads-merge.tsv", "plan14-root-reads-fix1.tsv", "plan14-root-reads-fix2.tsv", "plan14-root-reads-merge3.tsv", "plan14-root-reads-fix4.tsv", "plan14-root-reads-fix5.tsv", "plan14-root-reads-fix6.tsv"} {
		if err := loadRootReadInventory(root+"/internal/provision/testdata/"+name, &inv, i > 0); err != nil {
			t.Fatal(err)
		}
	}
	if errs := checkRootReadLegacy(inv, "65dba959f80cc47e9fd99be145ba8b24bb3b37ffaf77b47d1b9cc3e01da14b47"); len(errs) != 0 {
		t.Fatal(errs)
	}
	original := make(map[string]bool, len(inv.Legacy))
	for hash := range inv.Legacy {
		original[hash] = true
	}
	if err := loadRootReadInventory(root+"/internal/provision/testdata/plan14-root-reads-zddr3.tsv", &inv, true); err != nil {
		t.Fatal(err)
	}
	for hash := range original {
		if !inv.Legacy[hash] {
			t.Fatalf("zddr3 removed original freeze %s", hash)
		}
	}
	if len(inv.Legacy) != len(original)+13 {
		t.Fatal("census ruling zddr3 permits exactly thirteen new frozen declarations")
	}
	// Census ruling zddr3 seal: ten shim and VerifyPlacement rows plus three
	// refreshed legacy rows (openCleanupAt, StartWorkerStaged, spawnChildFrom).
	const seal = "c748e02bfe907a009ef42eb544b1a44fe813f4f7c13e454be3980aec4fade568"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	for key, e := range inv.Entries {
		if strings.HasPrefix(key, "internal/cgroup/shim_linux.go:") || strings.HasPrefix(key, "internal/cgroup/verify_linux.go:") {
			if e.Class != "legacy" || e.Task != "accepted-legacy" || !strings.HasPrefix(e.Basis, "accepted-legacy;rev3=census-ruling-zddr3;") {
				t.Fatalf("wrong zddr3 disposition: %+v", e)
			}
		}
	}
	for _, key := range []string{"internal/cgroup/cgroup_linux.go:placementLive", "internal/cgroup/cgroup.go:Manager.startIn"} {
		if !strings.HasPrefix(inv.Removed[key], "H3;census-ruling-zddr3: ") {
			t.Fatalf("%s lost its census-ruling removal", key)
		}
		if _, present := inv.Entries[key]; present {
			t.Fatalf("%s still classified", key)
		}
	}
	inv.Legacy[strings.Repeat("0", 64)] = true
	if errs := checkRootReadLegacy(inv, seal); len(errs) == 0 {
		t.Fatal("unapproved legacy fingerprint accepted")
	}
}
