package console

import (
	"context"
	"path/filepath"
	"testing"
)

// Demo lifecycle, build work and source bytes cannot be mutated in claims mode,
// even through a valid app permit. The outbox has no direct app identity.
func TestDemoSQLClaimsRefuseBuildState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	initial, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer initial.Close()
	// Seed before arming so UPDATE and DELETE exercise actual rows rather
	// than succeed without firing a trigger.
	for _, query := range []string{
		`INSERT INTO demo_apps(demo_id,account_id,account_sqid,app,name,fleet,claim_token_hash,created_at,creating_ip,source_sha256,client) VALUES('demo',7,'shop','blog','shop','demo',zeroblob(32),1,'hash',X'','test')`,
		`INSERT INTO demo_jobs(id,demo_id,generation,attempt,box,deadline,state,wire,job) VALUES('job','demo',1,1,'box',1,'queued',X'',X'')`,
		`INSERT INTO demo_job_outbox(job_id,source) VALUES('job',X'')`,
		`INSERT INTO demo_retirements(demo_id,wire) VALUES('demo',X'')`,
		`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES('shop.example.com','demo',1)`,
	} {
		if _, err := initial.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenGated(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seedGateApp(t, s)
	err = s.withClaimSQL(context.Background(), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, query := range []string{
			`INSERT INTO demo_apps(demo_id,account_id,account_sqid,app,name,fleet,claim_token_hash,created_at,creating_ip,source_sha256,client) VALUES('other',7,'shop','other','other','demo',randomblob(32),1,'hash',X'','test')`,
			`UPDATE demo_apps SET generation=2`, `DELETE FROM demo_apps`,
			`INSERT INTO demo_jobs(id,demo_id,generation,attempt,box,deadline,state,wire,job) VALUES('other','other',1,1,'box',1,'queued',X'',X'')`,
			`UPDATE demo_jobs SET state='failed'`, `DELETE FROM demo_jobs`,
			`INSERT INTO demo_job_outbox(job_id,source) VALUES('other',X'')`,
			`UPDATE demo_job_outbox SET source=X'01'`, `DELETE FROM demo_job_outbox`,
			`INSERT INTO demo_retirements(demo_id,wire) VALUES('other',X'')`,
			`UPDATE demo_retirements SET acknowledged=1`, `DELETE FROM demo_retirements`,
			`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES('other.example.com','other',1)`,
			`UPDATE demo_host_tombstones SET purged_at=2`, `DELETE FROM demo_host_tombstones`,
		} {
			_, err := v.db.Exec(query)
			requireDenied(t, query, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
