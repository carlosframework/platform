package console

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

func demoAlertTestCfg(t *testing.T) demo.Config {
	t.Helper()
	return demoTestDeploymentConfig(t).Demo
}

func demoAlertPrefixOf(t *testing.T, st *Store, ip string) []byte {
	t.Helper()
	h, err := demoAdmissionPrefixHash(context.Background(), st.db, ip)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestDemoAlertAdmissionMigrationIdempotentAndOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Rebuild the pre-migration shape: no column, NULL rows, no refusals table.
	for _, q := range []string{
		`DROP INDEX demo_admissions_prefix_time`,
		`ALTER TABLE demo_admissions DROP COLUMN prefix_hash`,
		`DROP TABLE demo_admission_refusals`,
		`INSERT INTO demo_admissions(ip_hash,attempted_at) VALUES(x'00',1)`,
	} {
		if _, err := st.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := st.migrateDemoAlertAdmissions(); err != nil {
			t.Fatal(err)
		}
	}
	var nulls, cols int
	if err := st.db.QueryRow(`SELECT count(*) FROM demo_admissions WHERE prefix_hash IS NULL`).Scan(&nulls); err != nil || nulls != 1 {
		t.Fatalf("old rows nulls=%d err=%v", nulls, err)
	}
	if err := st.db.QueryRow(`SELECT count(*) FROM pragma_table_info('demo_admission_refusals')`).Scan(&cols); err != nil || cols != 2 {
		t.Fatalf("refusal columns=%d err=%v", cols, err)
	}
	if err := st.migrateDemo(); err != nil {
		t.Fatalf("full migrate rerun: %v", err)
	}
}

func TestDemoAlertAdmissionPrefixes(t *testing.T) {
	st, _ := demoTestStore(t)
	same := [][2]string{
		{"192.0.2.1", "192.0.2.250"},
		{"192.0.2.9", "::ffff:192.0.2.77"},
		{"2001:db8:1:1::1", "2001:db8:1:ffff::9"}, // different /64s, one /48
	}
	for _, p := range same {
		if string(demoAlertPrefixOf(t, st, p[0])) != string(demoAlertPrefixOf(t, st, p[1])) {
			t.Fatalf("%v should share a prefix", p)
		}
	}
	diff := [][2]string{
		{"192.0.2.1", "192.0.3.1"},
		{"2001:db8:1::1", "2001:db8:2::1"},
		{"192.0.2.1", "2001:db8:1::1"},
	}
	for _, p := range diff {
		if string(demoAlertPrefixOf(t, st, p[0])) == string(demoAlertPrefixOf(t, st, p[1])) {
			t.Fatalf("%v should differ", p)
		}
	}
	for _, bad := range []string{"", "nope", "fe80::1%eth0", "192.0.2.1/24"} {
		if _, err := demoAdmissionPrefixHash(context.Background(), st.db, bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if _, err := st.db.Exec(`PRAGMA ignore_check_constraints=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE demo_settings SET ip_salt=x'0102'`); err != nil {
		t.Fatal(err)
	}
	if _, err := demoAdmissionPrefixHash(context.Background(), st.db, "192.0.2.1"); err == nil {
		t.Fatal("short salt accepted")
	}
}

func TestDemoAlertAdmissionSaltEquivalenceAndNoRawData(t *testing.T) {
	st, _ := demoTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	const ip = "2001:db8:abcd:1234::7"
	if err := st.SpendDemoCreate(context.Background(), ip, now, demoAlertTestCfg(t)); err != nil {
		t.Fatal(err)
	}
	var salt, ipHash, prefix []byte
	if err := st.db.QueryRow(`SELECT ip_salt FROM demo_settings`).Scan(&salt); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRow(`SELECT ip_hash,prefix_hash FROM demo_admissions`).Scan(&ipHash, &prefix); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(netip.MustParsePrefix("2001:db8:abcd::/48").String()))
	if string(mac.Sum(nil)) != string(prefix) || len(prefix) != 32 || string(prefix) == string(ipHash) {
		t.Fatal("prefix hash is not the salted HMAC of the masked /48")
	}
	if err := st.RecordDemoAdmissionRefusal(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM demo_admissions WHERE instr(CAST(prefix_hash AS TEXT),'2001')>0 OR instr(CAST(ip_hash AS TEXT),'2001')>0`,
	} {
		var n int
		if err := st.db.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Fatalf("raw ip leaked n=%d err=%v", n, err)
		}
	}
	var cols int
	if err := st.db.QueryRow(`SELECT count(*) FROM pragma_table_info('demo_admission_refusals') WHERE name NOT IN('minute','refusals')`).Scan(&cols); err != nil || cols != 0 {
		t.Fatalf("refusals table has extra columns: %d", cols)
	}
}

func TestDemoAlertAdmissionRefusalsBoundedAndPruned(t *testing.T) {
	st, _ := demoTestStore(t)
	ctx := context.Background()
	base := time.Unix(1_800_000_000, 0).Truncate(time.Minute)
	for i := 0; i < 3; i++ {
		if err := st.RecordDemoAdmissionRefusal(ctx, base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RecordDemoAdmissionRefusal(ctx, base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var n, total int
	st.db.QueryRow(`SELECT count(*), sum(refusals) FROM demo_admission_refusals`).Scan(&n, &total)
	if n != 2 || total != 4 {
		t.Fatalf("buckets=%d total=%d", n, total)
	}
	// Writing 25h of minutes keeps at most 1440 buckets.
	for i := 0; i <= 25*60; i++ {
		if err := st.RecordDemoAdmissionRefusal(ctx, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	st.db.QueryRow(`SELECT count(*) FROM demo_admission_refusals`).Scan(&n)
	if n > 1440 {
		t.Fatalf("buckets=%d", n)
	}

	// Pruning runs from WipeDemoAbuse with no admissions in flight.
	if err := st.SpendDemoCreate(ctx, "192.0.2.1", base, demoAlertTestCfg(t)); err != nil {
		t.Fatal(err)
	}
	later := base.Add(50 * time.Hour)
	if err := st.WipeDemoAbuse(ctx, later); err != nil {
		t.Fatal(err)
	}
	var adm, ref int
	st.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&adm)
	st.db.QueryRow(`SELECT count(*) FROM demo_admission_refusals`).Scan(&ref)
	if adm != 0 || ref != 0 {
		t.Fatalf("after wipe admissions=%d refusals=%d", adm, ref)
	}
}

func TestDemoAlertAdmissionHandlerCountsOncePerCreateRefusal(t *testing.T) {
	s := demoTestServer(t)
	now := time.Unix(1_800_000_000, 0)
	s.alertClock = func() time.Time { return now }
	refusals := func() (n int) {
		s.store.db.QueryRow(`SELECT coalesce(sum(refusals),0) FROM demo_admission_refusals`).Scan(&n)
		return n
	}
	// Invalid source is not an admission refusal.
	if w := demoRequest(s, "", "198.51.100.1"); w.Code != 400 || refusals() != 0 {
		t.Fatalf("invalid source: %d refusals=%d", w.Code, refusals())
	}
	// Updates and bad tokens never count.
	if w := demoRequest(s, "Bearer nope", "198.51.100.1"); w.Code != 401 || refusals() != 0 {
		t.Fatalf("bad token: %d refusals=%d", w.Code, refusals())
	}
	for i := 0; i < s.cfg.Demo.CreatePerIPDay-1; i++ {
		demoRequest(s, "", "198.51.100.1")
	}
	if w := demoRequest(s, "", "198.51.100.1"); w.Code != 429 || refusals() != 1 {
		t.Fatalf("per-ip limit: %d refusals=%d", w.Code, refusals())
	}
	if w := demoRequest(s, "", "198.51.100.1"); w.Code != 429 || refusals() != 2 {
		t.Fatalf("second refusal: %d refusals=%d", w.Code, refusals())
	}
	// A recording failure must not change the refusal.
	if _, err := s.store.db.Exec(`DROP TABLE demo_admission_refusals`); err != nil {
		t.Fatal(err)
	}
	if w := demoRequest(s, "", "198.51.100.1"); w.Code != 429 {
		t.Fatalf("recording failure changed reply: %d", w.Code)
	}
}
