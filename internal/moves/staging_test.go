package moves

import (
	"encoding/json"
	"testing"
)

func TestStagingKeysAreScopedPerOperation(t *testing.T) {
	host, op := "a.go.example.com", "mv_abcdefghijklmnopqrstuvwxyz"
	if StagingPrefix(host, op) != "moves/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz/" {
		t.Fatal(StagingPrefix(host, op))
	}
	if ReplicaPrefix(host, op) != StagingPrefix(host, op)+"replica/" || FilesPrefix(host, op) != StagingPrefix(host, op)+"files/" || TimersPrefix(host, op) != StagingPrefix(host, op)+"timers/" {
		t.Fatal("subprefixes")
	}
	if MoveJSONKey(host, op) != StagingPrefix(host, op)+"move.json" {
		t.Fatal(MoveJSONKey(host, op))
	}
	if LaneKey(op) != "moves/_lane/mv_abcdefghijklmnopqrstuvwxyz" || ReceiptsKey(host, op) != "move-receipts/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz.json" || SnapshotsPrefix(host, op) != "move-snapshots/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz/" {
		t.Fatal("source-bucket keys")
	}
	p := ReportPrefix("bab", "app", host, op)
	if p != "moves/bab/app/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz/" || StoppedKey(p, "source") != p+"stopped-source.json" || TargetReportKey(p) != p+"target.json" || SourceReportKey(p) != p+"source.json" || LogKeyFor(p, "cutting-flipped") != p+"log/cutting-flipped.json" {
		t.Fatal("deployment-bucket keys")
	}
	// The park scope grammar has no trailing slash (claim rev 6.23 §2).
	if ScopeLocation(host, op) != "moves/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz" {
		t.Fatal(ScopeLocation(host, op))
	}
}

// The per-operation ledger sits beside the receipts in the source bucket
// (Task 14, ruling F30), and is a different key from them.
func TestLedgerKeyIsBesideTheReceiptsAndDistinctFromThem(t *testing.T) {
	host, op := "a.go.example.com", "mv_abcdefghijklmnopqrstuvwxyz"
	if got := LedgerKey(host, op); got != "move-receipts/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz-moves.json" {
		t.Fatal(got)
	}
	if LedgerKey(host, op) == ReceiptsKey(host, op) {
		t.Fatal("ledger and receipts share a key")
	}
}

func TestMoveJSONCarriesTheWireFieldNames(t *testing.T) {
	b, err := json.Marshal(MoveJSON{MoveID: "mv_x", Incarnation: "i", Host: "h", From: "f", To: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"move_id":"mv_x","incarnation":"i","host":"h","from":"f","to":"t"}` {
		t.Fatal(string(b))
	}
}
