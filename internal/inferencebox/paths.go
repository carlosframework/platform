// Package inferencebox is the box side of the inference gateway: the
// environment, the vendor key file, the restore gate, the replicator and
// serve. Nothing here is core; internal/inference/... stays free of it.
package inferencebox

// Paths, the user and the listen address (spec §5.1).
const (
	// UserName is the gateway's system user and its group.
	UserName = "carlos-inference"
	// KeyDir is 0750 root:carlos-inference.
	KeyDir = "/etc/carlos-inference"
	// KeyPath is the vendor key file, 0640 root:carlos-inference.
	KeyPath = KeyDir + "/vendor-key"
	// StateDir is 0700 carlos-inference:carlos-inference, not under /data.
	StateDir = "/var/lib/carlos-inference"
	// DBPath is the gateway's database.
	DBPath = StateDir + "/inference.db"
	// ControlSocket is the root-only restore-confirm socket.
	ControlSocket = "/run/carlos-inference/control.sock"
	// ListenAddr is the gateway's only listener; the route row names it (R10).
	ListenAddr = "127.0.0.1:8470"
	// ReplicaPrefix is the replica's prefix in the deployment bucket (D2).
	ReplicaPrefix = "inference"
)
