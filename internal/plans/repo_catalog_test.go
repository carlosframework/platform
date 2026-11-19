package plans

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The real catalogs live beside the price books that price them, in
// deploy/billing (#1076): catalog-<version>.json is the file a console
// installs as /etc/carlos/plans.json, byte for byte, and the file the public
// export is built from. testdata/example-catalog.json stays a fixture.
const repoBilling = "../../deploy/billing"

// flagshipCatalogID is the flagship's installed catalog as its console
// published it in control/plans.json (read 2026-11-15): the repo's record
// of it must keep that exact ID, sponsor cutoff and PDF allowances
// included, so an export built from it names the catalog the flagship
// runs.
const flagshipCatalogID = "2026-11-14-v1@6f2e7f29d318"

func TestRepoCatalogsLoad(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(repoBilling, "catalog-*.json"))
	if len(files) == 0 {
		t.Fatal("no catalogs in deploy/billing")
	}
	name := regexp.MustCompile(`catalog-(.+)\.json$`)
	for _, f := range files {
		c, err := LoadCatalog(f)
		if err != nil {
			t.Error(err)
			continue
		}
		if v := name.FindStringSubmatch(f)[1]; c.Version != v {
			t.Errorf("%s holds version %q", f, c.Version)
		}
	}
}

func TestRepoCatalogIsTheFlagships(t *testing.T) {
	c, err := LoadCatalog(filepath.Join(repoBilling, "catalog-2026-11-14-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID() != flagshipCatalogID {
		t.Fatalf("ID %s, want the flagship's %s: a recorded catalog is never edited", c.ID(), flagshipCatalogID)
	}
	for plan, want := range map[string]int{"free": 100, "personal": 2000, "community": 4000, "business": 40000} {
		if got := c.Plans[plan].Limits.PDFRendersMonth; got != want {
			t.Errorf("%s pdf_renders_month %d, want %d", plan, got, want)
		}
	}
}

// The draft (#1076) changes Free alone: 50 MB of object storage, self-serve
// and always scanned, at most 5 emails in an hour, and the 1 GB kept for
// accounts approved before the cutoff. Every paid plan, pack and ceiling is
// the flagship's.
func TestDraftCatalogChangesFreeOnly(t *testing.T) {
	was, err := LoadCatalog(filepath.Join(repoBilling, "catalog-2026-11-14-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadCatalog(filepath.Join(repoBilling, "catalog-2026-11-15-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	free := c.Plans["free"]
	l := free.Limits
	if l.StorageBytes != 50<<20 || !l.StorageSelfServe || !l.StorageScanRequired ||
		l.EmailPerDay != 50 || l.EmailPerHour != 5 || l.DiskBytes != 1<<30 {
		t.Errorf("free limits %+v", l)
	}
	k := free.KeptStorage
	if k == nil || k.StorageBytes != 1<<30 || !k.Cutoff().Equal(time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("free kept_storage %+v", k)
	}
	wasFree := was.Plans["free"]
	wasFree.Limits.StorageBytes, wasFree.Limits.StorageSelfServe, wasFree.Limits.StorageScanRequired, wasFree.Limits.EmailPerHour =
		l.StorageBytes, true, true, 5
	if wasFree.Limits != l || wasFree.MaxMembers != free.MaxMembers {
		t.Errorf("free changed beyond storage and the hourly email limit:\n was %+v\n now %+v", wasFree.Limits, l)
	}
	for name, p := range was.Plans {
		if name == "free" {
			continue
		}
		q := c.Plans[name]
		if p.Limits != q.Limits || p.Name != q.Name || p.Paid != q.Paid || strings.Join(p.Packs, ",") != strings.Join(q.Packs, ",") || q.KeptStorage != nil {
			t.Errorf("%s changed", name)
		}
	}
	if len(c.Plans) != len(was.Plans) || c.Ceilings != was.Ceilings || c.SponsorAccountsBefore != was.SponsorAccountsBefore {
		t.Error("the plan set, the ceilings or the sponsor cutoff changed")
	}
	for name, pk := range was.Packs {
		if c.Packs[name] != pk {
			t.Errorf("pack %s changed", name)
		}
	}
}

func TestKeptStorageRefuses(t *testing.T) {
	base, err := os.ReadFile(filepath.Join(repoBilling, "catalog-2026-11-15-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	good := `"kept_storage": {"approved_before": "2026-11-15T00:00:00Z", "storage_bytes": 1073741824}`
	if !strings.Contains(string(base), good) {
		t.Fatal("draft catalog's kept_storage line moved")
	}
	for _, bad := range []string{
		`"kept_storage": {"approved_before": "2026-11-15", "storage_bytes": 1073741824}`,
		`"kept_storage": {"approved_before": "2026-11-15T00:00:00.5Z", "storage_bytes": 1073741824}`,
		`"kept_storage": {"approved_before": "2026-11-15T00:00:00Z", "storage_bytes": 0}`,
		`"kept_storage": {"approved_before": "2026-11-15T00:00:00Z", "storage_bytes": 1073741824, "extra": 1}`,
	} {
		if _, err := ParseCatalog([]byte(strings.Replace(string(base), good, bad, 1))); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := ParseCatalog([]byte(strings.Replace(string(base), `"email_per_hour": 5`, `"email_per_hour": -1`, 1))); err == nil {
		t.Error("accepted a negative email_per_hour")
	}
}

// A catalog without the new fields keeps its ID: they are omitted when
// unset.
func TestNewFieldsKeepOldIDs(t *testing.T) {
	c, err := LoadCatalog(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(examplePath)
	again, err := ParseCatalog(b)
	if err != nil || again.ID() != c.ID() {
		t.Fatal(err)
	}
	for _, p := range c.Plans {
		if p.KeptStorage != nil || p.Limits.EmailPerHour != 0 || p.Limits.StorageScanRequired {
			t.Fatal("example catalog grew a #1076 field")
		}
		if p.Limits.MediaMinutesMonth != 0 {
			t.Fatal("example catalog grew media_minutes_month")
		}
	}
}

func TestEffectiveScanRequiredAndHourlyEmail(t *testing.T) {
	c, err := LoadCatalog(filepath.Join(repoBilling, "catalog-2026-11-15-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	// A sponsored override cannot lift the scanning requirement, and its
	// hourly figure only ever raises one.
	l, err := c.Effective("free", nil, &Limits{StorageBytes: 1 << 40, StorageSelfServe: true, EmailPerHour: 50})
	if err != nil || !l.StorageScanRequired || l.EmailPerHour != 50 || l.StorageBytes != 1<<40 {
		t.Fatalf("sponsored free = %+v, %v", l, err)
	}
	l, _ = c.Effective("free", nil, &Limits{EmailPerHour: 1})
	if l.EmailPerHour != 5 {
		t.Errorf("a smaller sponsored hourly figure lowered the plan's: %d", l.EmailPerHour)
	}
	// A plan with no hourly limit keeps none, whatever is sponsored.
	l, _ = c.Effective("personal", nil, &Limits{EmailPerHour: 50})
	if l.EmailPerHour != 0 || l.StorageScanRequired {
		t.Errorf("personal = %+v", l)
	}
}

func TestWithKept(t *testing.T) {
	l := Limits{StorageBytes: 50 << 20, EmailPerDay: 50, StorageScanRequired: true}
	if got := l.WithKept(nil); got != l {
		t.Errorf("nil kept changed %+v", got)
	}
	got := l.WithKept(&Limits{StorageBytes: 1 << 30})
	if got.StorageBytes != 1<<30 || got.EmailPerDay != 50 || !got.StorageScanRequired {
		t.Errorf("kept 1 GB = %+v", got)
	}
	if got := (Limits{StorageBytes: 25 << 30}).WithKept(&Limits{StorageBytes: 1 << 30}); got.StorageBytes != 25<<30 {
		t.Errorf("kept lowered a bigger plan: %d", got.StorageBytes)
	}
}
