package registry

import (
	"context"
	"path/filepath"
	"testing"
)

func TestPoolWithdrawalRequiresCompleteProof(t *testing.T) {
	for _, change := range []string{"none", "pool", "lifetime", "owner", "timer", "due", "hold", "region", "account", "app", "kind", "sequence", "journal"} {
		t.Run(change, func(t *testing.T) {
			r, err := Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			rt := Route{Host: "shop.example.com", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: "old", Region: "ie", Incarnation: 1}
			if err := r.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			old, _ := r.Get(rt.Host)
			switch change {
			case "region":
				_, err = r.sql.Exec("UPDATE routes SET region='us' WHERE host=?", rt.Host)
			case "account":
				_, err = r.sql.Exec("UPDATE routes SET account='other' WHERE host=?", rt.Host)
			case "app":
				_, err = r.sql.Exec("UPDATE routes SET app='other' WHERE host=?", rt.Host)
			case "kind":
				_, err = r.sql.Exec("UPDATE routes SET kind='sidecar' WHERE host=?", rt.Host)
			case "sequence":
				_, err = r.sql.Exec("UPDATE routes SET serving_seq=2 WHERE host=?", rt.Host)
			case "journal":
				_, err = r.sql.Exec("INSERT INTO import_journal(host,seed_id,record_key,original,state,fence_gen,at) VALUES(?, 'seed', 'key', '{}', 'cleanup-pending',0,0)", rt.Host)
			case "pool":
				_, err = r.sql.Exec("UPDATE routes SET pool='new' WHERE host=?", rt.Host)
			case "lifetime":
				_, err = r.sql.Exec("UPDATE routes SET incarnation=2 WHERE host=?", rt.Host)
			case "owner":
				_, err = r.sql.Exec("UPDATE routes SET claim_owner='other' WHERE host=?", rt.Host)
			case "hold":
				_, err = r.sql.Exec("UPDATE routes SET hold_op='move' WHERE host=?", rt.Host)
			case "timer":
				err = r.UpsertTimer(Timer{Host: rt.Host, Name: "reminder", Kind: "once", Spec: "at 123", NextAt: 123})
			case "due":
				err = r.SetNextDue(rt.Host, 123)
			}
			if err != nil {
				t.Fatal(err)
			}
			deleted, err := r.DeleteWithdrawnRoute(context.Background(), *old)
			if err != nil {
				t.Fatal(err)
			}
			if deleted != (change == "none") {
				t.Fatalf("deleted=%v for %s", deleted, change)
			}
			if change == "timer" {
				timers, err := r.TimersFor(rt.Host)
				if err != nil || len(timers) != 1 {
					t.Fatalf("timer lost: %v %v", timers, err)
				}
			}
		})
	}
}
