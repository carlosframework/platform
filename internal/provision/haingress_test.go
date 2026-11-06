package provision

import (
	"encoding/json"
	"github.com/carlosframework/platform/internal/release"
	"testing"
	"time"
)

func TestHAIngressMetadataCannotGrantLocalAuthority(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	acct := writeAccountManifest(t, s, 401, "Ingress")
	rec := viewRecord(acct, "shop", "one")
	rec.HA, rec.Pool, rec.Incarnation, rec.MoveSeq = true, "ha", 2, 3
	if err := PutManifest(ctx, s, acct, rec.App, Manifest{Schema: 1, App: rec.App, Domain: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	v := NewRecordView(s, release.NewChangeWatch(s))
	sn := mustRebuild(t, v)
	routes, err := sn.HAIngressRoutes("ie")
	if err != nil {
		t.Fatal(err)
	}
	rt, ok := routes[rec.Host]
	if !ok || !rt.HA || rt.Pool != "ha" || rt.Account != acct || rt.Incarnation != 2 || rt.ServingSeq != 3 {
		t.Fatalf("projection: %+v", routes)
	}
	if rt.Socket != "" || rt.DBPath != "" || rt.Addr != "" || rt.Unit != "" || rt.Provisioned || rt.Hibernate {
		t.Fatalf("projection grants local authority: %+v", rt)
	}
	foreign, err := sn.HAIngressRoutes("us")
	if err != nil || len(foreign) != 0 {
		t.Fatalf("foreign projection: %+v %v", foreign, err)
	}
	sn.Complete = false
	if _, err := sn.HAIngressRoutes("ie"); err == nil {
		t.Fatal("partial snapshot reported absence")
	}
}

func TestHAIngressRejectsNonServingRecords(t *testing.T) {
	for _, kind := range []string{"retired", "unit", "nonhibernate", "replica", "fleet", "import", "move", "invalid", "conflict", "trash"} {
		t.Run(kind, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			rec := viewRecord(release.OpsAccount, "shop", "one")
			rec.HA = true
			rec.Pool = "ha"
			if err := PutManifest(ctx, s, rec.Account, rec.App, Manifest{Schema: 1, App: rec.App, Domain: "example.com"}); err != nil {
				t.Fatal(err)
			}
			off := false
			switch kind {
			case "retired":
				rec.Retired = true
				rec.HA = false
			case "unit":
				rec.Unit = "shop.service"
			case "nonhibernate":
				rec.Hibernate = &off
			case "replica":
				rec.Role = "replica"
			case "fleet":
				rec.Region = "fleet/test"
			case "import":
				rec.Seed = &SeedSource{Kind: "import", State: "uploaded"}
			case "move":
				rec.Move = &MoveState{ID: "move"}
			case "invalid":
				rec.Channel = ""
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Put(ctx, RecordKey(rec.Account, rec.App, rec.Host), raw, ""); err != nil {
				t.Fatal(err)
			}
			if kind == "conflict" {
				other := rec
				other.App = "other"
				raw, _ = json.Marshal(other)
				if _, err := s.Put(ctx, RecordKey(other.Account, other.App, other.Host), raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "trash" {
				raw, _ = json.Marshal(release.AppTombstone{Schema: 1, Account: rec.Account, App: rec.App, DeletedAt: time.Now()})
				if _, err := s.Put(ctx, release.AppTombstoneKey(rec.Account, rec.App), raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			v := NewRecordView(s, release.NewChangeWatch(s))
			sn := mustRebuild(t, v)
			routes, err := sn.HAIngressRoutes(rec.Region)
			if err != nil {
				t.Fatal(err)
			}
			if routes[rec.Host].HA {
				t.Fatalf("%s granted ingress: %+v", kind, routes)
			}
		})
	}
}

func TestHAIngressRetiredScope(t *testing.T) {
	for _, ha := range []bool{false, true} {
		for _, region := range []string{"ie", "us"} {
			rec := viewRecord(release.OpsAccount, "shop", "one")
			rec.HA, rec.Retired, rec.Region = ha, true, region
			routes, err := HAIngressRoutesFromRecords(t.Context(), release.NewDirStore(t.TempDir()), []Record{rec}, "ie")
			if err != nil {
				t.Fatal(err)
			}
			rt, known := routes[rec.Host]
			if known != (ha || region == "ie") || rt.Host != "" {
				t.Fatalf("ha=%v region=%s known=%v route=%+v", ha, region, known, rt)
			}
		}
	}
}
