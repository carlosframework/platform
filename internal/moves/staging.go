package moves

// The staging layout (§7.3): one prefix per operation in the target
// bucket, one subprefix per artifact class, so MirrorPrefix on replica/
// can never delete an archive, a snapshot or move.json.
func StagingPrefix(host, opID string) string { return "moves/" + host + "/" + opID + "/" }
func ReplicaPrefix(host, opID string) string { return StagingPrefix(host, opID) + "replica/" }
func FilesPrefix(host, opID string) string   { return StagingPrefix(host, opID) + "files/" }
func TimersPrefix(host, opID string) string  { return StagingPrefix(host, opID) + "timers/" }
func MoveJSONKey(host, opID string) string   { return StagingPrefix(host, opID) + "move.json" }

// BuildStateKey is the lane's copy of the instance's build-state.json
// (settings spec rev 11 §4.3a): the source mirrors it from beside the
// claim holder's lease in every round and in the cut's final round, and
// the installer places it beside the destination's lease before the probe.
// It is the only object under the lane's state/ prefix.
func BuildStateKey(host, opID string) string {
	return StagingPrefix(host, opID) + BuildStateSuffix
}

// BuildStateSuffix is BuildStateKey relative to the lane.
const BuildStateSuffix = "state/build-state.json"

// ScopeLocation is the lane as a park scope location: no trailing slash
// (claim rev 6.23 §2 grammar, INV-23).
func ScopeLocation(host, opID string) string { return "moves/" + host + "/" + opID }

// MoveJSON is written create-only before the first round (§7.3). The
// landing requires its incarnation.
type MoveJSON struct {
	MoveID      string `json:"move_id"`
	Incarnation string `json:"incarnation"`
	Host        string `json:"host"`
	From        string `json:"from"`
	To          string `json:"to"`
}

// LaneKey is T10's probe object in the source bucket (§7.3).
func LaneKey(opID string) string { return "moves/_lane/" + opID }

// Source-bucket keys: receipts and sealed snapshots, per operation (§6.3).
func ReceiptsKey(host, opID string) string     { return "move-receipts/" + host + "/" + opID + ".json" }
func SnapshotsPrefix(host, opID string) string { return "move-snapshots/" + host + "/" + opID + "/" }

// BuildStateReceiptsKey is the build-state lane's own copy receipts, beside
// the replica lane's (settings spec rev 11 §4.3a).
func BuildStateReceiptsKey(host, opID string) string { return ReceiptsKey(host, opID+"-state") }

// LedgerKey is the per-operation ledger (the move_json_version and archive
// seal facts the rounds record), beside the copy receipts and a different
// object from them.
func LedgerKey(host, opID string) string { return "move-receipts/" + host + "/" + opID + "-moves.json" }

// Deployment-bucket keys (§5.3, §7.3, §13): reports, evidence and the log.
func ReportPrefix(acct, app, host, opID string) string {
	return "moves/" + acct + "/" + app + "/" + host + "/" + opID + "/"
}
func SourceReportKey(prefix string) string  { return prefix + "source.json" }
func TargetReportKey(prefix string) string  { return prefix + "target.json" }
func StoppedKey(prefix, role string) string { return prefix + "stopped-" + role + ".json" }

// LogKeyFor is the move log object of one transition: its key is the
// transition's identity (log.go), never a counter.
func LogKeyFor(prefix, identity string) string {
	return prefix + "log/" + identity + ".json"
}

// ProbeKey is where a target box measures regional S3 by putting and
// getting a probe object (§7.3 T11). It is outside moves/ on purpose: the
// target writes it with its own credentials and deletes it itself, and no
// staging prefix, guarded list or mirror ever reaches it.
func ProbeKey(host, opID string) string { return "move-probes/" + host + "/" + opID + "/probe" }
