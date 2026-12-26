package provision

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/seeds"
)

// haPlainRecord is an instance nothing in its record stops from converting.
func haPlainRecord() Record {
	return Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: "acctone", Channel: "stable", Region: "ie"}
}

func haReasons(bs []HABlocker) []string {
	out := make([]string, 0, len(bs))
	for _, b := range bs {
		out = append(out, b.Reason)
	}
	return out
}

func TestHABlockers(t *testing.T) {
	no := false
	for _, tc := range []struct {
		name string
		edit func(*Record)
		want []string
		wait bool
	}{
		{"plain", func(*Record) {}, []string{}, false},
		{"password", func(r *Record) {
			r.Gate = "$2a$04$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234"
		}, []string{}, false},
		{"always on", func(r *Record) { r.Hibernate = &no }, []string{HAAlwaysOn}, false},
		{"addr", func(r *Record) { r.Addr = "127.0.0.1:9000" }, []string{HAAddress}, false},
		{"addrs", func(r *Record) { r.Addrs = []string{"203.0.113.7:9000"} }, []string{HAAddress}, false},
		{"runtime", func(r *Record) { r.Runtime = RuntimeRootfsV1 }, []string{HARuntime}, false},
		{"unit", func(r *Record) { r.Unit = "shop.service" }, []string{HAUnit}, false},
		{"fleet region", func(r *Record) { r.Region = registry.PlacementTarget("shopfleet") }, []string{HAFleet}, false},
		{"fleet box", func(r *Record) { r.FleetBox = "box-1" }, []string{HAFleet}, false},
		{"replica", func(r *Record) { r.Role = "replica" }, []string{HACopies}, false},
		{"replicas", func(r *Record) { r.Replicas = []string{"uk"} }, []string{HACopies}, false},
		{"assignment", func(r *Record) { r.ReplicaAssignment = &replicas.Assignment{} }, []string{HACopies}, false},
		{"coordinator", func(r *Record) { r.Coordinator = &replicas.Coordinator{} }, []string{HACopies}, false},
		{"replica deploy", func(r *Record) { r.ReplicaDeploy = &replicas.Deploy{} }, []string{HACopies}, false},
		{"sign-in", func(r *Record) { r.SignIn = &SignInGate{} }, []string{HASignIn}, false},
		{"demo", func(r *Record) { r.Demo = &demo.Descriptor{} }, []string{HADemo}, false},
		{"demo claim", func(r *Record) { r.DemoClaim = &democlaim.Hold{} }, []string{HADemo}, false},
		{"moving", func(r *Record) { r.Move = &MoveState{} }, []string{HAMoving}, true},
		{"running", func(r *Record) { r.ActiveRun = &RunState{} }, []string{HARunning}, true},
		{"interactive", func(r *Record) { r.Interactive = &InteractiveState{} }, []string{HARunning}, true},
		{"maintenance", func(r *Record) { r.Maintenance = MaintenanceProjection("{}") }, []string{HAMaintenance}, true},
		{"seeding", func(r *Record) { r.Seed = &SeedSource{Kind: seeds.KindReplica, State: seeds.StateReady} }, []string{HASeeding}, true},
		{"seeded", func(r *Record) { r.Seed = &SeedSource{Kind: seeds.KindReplica, State: seeds.StatePlaced} }, []string{HASeeded}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := haPlainRecord()
			tc.edit(&rec)
			got := HABlockers(rec)
			reasons := slices.DeleteFunc(haReasons(got), func(r string) bool {
				// These fixtures are the smallest that carry the field, and
				// some are not a record a door would write.
				return r == HAInvalid && !slices.Contains(tc.want, HAInvalid)
			})
			if !slices.Equal(reasons, tc.want) {
				t.Fatalf("reasons = %v, want %v", reasons, tc.want)
			}
			for _, b := range got {
				if b.Reason != HAInvalid && b.Wait != tc.wait {
					t.Errorf("%s: wait = %v, want %v", b.Reason, b.Wait, tc.wait)
				}
			}
		})
	}
	t.Run("valid shapes are not invalid", func(t *testing.T) {
		if got := HABlockers(haPlainRecord()); got != nil {
			t.Errorf("plain record: %v, want nil", got)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		rec := haPlainRecord()
		rec.Steering = "sideways"
		noChannel, badHost, badApp, badAccount := haPlainRecord(), haPlainRecord(), haPlainRecord(), haPlainRecord()
		badApp.App = "Not An App"
		badAccount.Account, badAccount.CreatedAt = "../x", time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
		noChannel.Channel, badHost.Host = "", "not a host" // HAIngressRoutesFromRecords refuses both
		for _, rec := range []Record{rec, noChannel, badHost, badApp, badAccount} {
			if got := haReasons(HABlockers(rec)); !slices.Equal(got, []string{HAInvalid}) {
				t.Errorf("reasons = %v, want [%s]", got, HAInvalid)
			}
		}
	})
	t.Run("every reason", func(t *testing.T) {
		rec := haPlainRecord()
		rec.Hibernate, rec.FleetBox, rec.Move = &no, "box-1", &MoveState{}
		got := HABlockers(rec)
		if want := []string{HAAlwaysOn, HAFleet, HAMoving}; !slices.Equal(haReasons(got), want) {
			t.Errorf("reasons = %v, want %v", haReasons(got), want)
		}
	})
}

// TestHABlockersCoverRecord makes a new Record field a decision: it goes in
// blocks (HABlockers reads it) or in harmless, with why HA does not care.
func TestHABlockersCoverRecord(t *testing.T) {
	blocks := []string{"DemoClaim", "Demo", "ReplicaAssignment", "Coordinator", "ReplicaDeploy", "Maintenance", "Region", "FleetBox",
		"Move", "ActiveRun", "Interactive", "Seed", "Addr", "Unit", "Hibernate", "Runtime", "Addrs", "SignIn", "Role", "Replicas", "Channel", "Host", "App", "Account", "CreatedAt"}
	harmless := map[string]string{
		"RecordSeq": "bookkeeping", "Acquisition": "bookkeeping", "Schema": "ValidateShape reads it",
		"Slug":       "display",
		"Pool":       "conversion keeps the pool; slice 2 checks the box serves it",
		"CreatedBy":  "information",
		"FleetBoxAt": "says when FleetBox was set", "FleetBoxMoved": "history",
		"HA": "already on: a state, not a blocker", "LastMove": "history", "RegionChangedAt": "history",
		"RunKeys": "finished runs", "Kind": "only instances are asked", "Environment": "HA rows carry it",
		"StatusNamed": "display", "Health": "only an address is probed", "Steering": "edge only",
		"Assets": "edge only", "AssetGen": "edge only", "Pages": "edge only", "ImageKeys": "edge only",
		"Gate": "HA routes serve the password gate", "GateSince": "with Gate", "GateIndexGen": "with Gate",
		"Incarnation": "HA rows carry it", "IncarnationMigrating": "bookkeeping", "MoveSeq": "HA rows carry it",
		"Retired": "a retired record is not asked", "RateLimit": "edge only", "Updates": "build choice",
		"Major": "build choice", "Pin": "build choice", "InstallRequest": "build choice",
	}
	typ := reflect.TypeFor[Record]()
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		_, ok := harmless[name]
		if slices.Contains(blocks, name) == ok {
			t.Errorf("Record.%s: decide whether it stops HA: it must be in exactly one of blocks and harmless", name)
		}
	}
	if n := len(blocks) + len(harmless); n != typ.NumField() {
		t.Errorf("the lists name %d fields, Record has %d", n, typ.NumField())
	}
}
