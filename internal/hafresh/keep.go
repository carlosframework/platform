package hafresh

// FileID is a file's identity as the keep decision compares it: inode,
// size, and modification and change times in nanoseconds. ctime cannot be
// set from userspace, so a write, rename or chmod since the record was
// written changes it.
type FileID struct {
	Inode   uint64 `json:"inode"`
	Size    uint64 `json:"size"`
	MtimeNs int64  `json:"mtime_ns"`
	CtimeNs int64  `json:"ctime_ns"`
}

// LocalRecord is <db>.release.json: what this box wrote beside the
// database when it released the host, just before the marker. It holds the
// marker it released with, the database file's identity, whether its -wal
// was absent or empty, and the files tree digest (metadata only).
type LocalRecord struct {
	Marker     Marker `json:"marker"`
	DB         FileID `json:"db"`
	WALEmpty   bool   `json:"wal_empty"`
	TreeDigest string `json:"tree_digest"`
}

// LocalNow is the local state as it is now, read at wake: the local record
// if there is one, and the database, WAL and files tree recomputed. The
// zero LocalNow never keeps.
type LocalNow struct {
	HaveRecord bool
	Record     LocalRecord
	DBExists   bool
	DB         FileID
	WALEmpty   bool
	TreeDigest string
}

// Keep reasons, in DecideKeep's order. KeepKept is the one that keeps.
const (
	KeepNoMarker    = "no-marker"
	KeepUnclean     = "unclean"
	KeepOtherBox    = "other-box"
	KeepLifetime    = "lifetime"
	KeepNoRecord    = "no-record"
	KeepTXID        = "txid"
	KeepFilesGen    = "files-gen"
	KeepNoDB        = "no-db"
	KeepDBChanged   = "db-changed"
	KeepWAL         = "wal"
	KeepTreeChanged = "tree-changed"
	KeepKept        = "kept"
)

// DecideKeep is the keep decision (I2), its one place: a box reuses its
// local database and files only on positive proof. It keeps only when
//
//   - the lock v is a release marker, and the marker is clean;
//   - the marker names this box, by reference and by a non-empty instance
//     id (a box that does not know its instance id proves nothing);
//   - its lifetime is the current record's incarnation, lifetime, which is
//     never empty;
//   - the local record exists and carries the marker's txid and files
//     generation;
//   - the database exists and its identity is the record's, and the -wal
//     is absent or empty, both now and when the record was written;
//   - the files tree digest, recomputed now, is the record's.
//
// Anything else answers keep false and the first reason that failed, and
// the caller sets the local copy aside and restores.
func DecideKeep(v View, self Self, lifetime string, now LocalNow) (keep bool, reason string) {
	if v.Absent || v.Lock.Release == nil {
		return false, KeepNoMarker
	}
	m := v.Lock.Release
	if !m.Clean {
		return false, KeepUnclean
	}
	if self.IID == "" || m.IID != self.IID || m.Box != self.Ref {
		return false, KeepOtherBox
	}
	if lifetime == "" || m.Lifetime != lifetime {
		return false, KeepLifetime
	}
	if !now.HaveRecord {
		return false, KeepNoRecord
	}
	if now.Record.Marker.TXID != m.TXID {
		return false, KeepTXID
	}
	if now.Record.Marker.FilesGen != m.FilesGen {
		return false, KeepFilesGen
	}
	if !now.DBExists {
		return false, KeepNoDB
	}
	if now.DB != now.Record.DB {
		return false, KeepDBChanged
	}
	if !now.WALEmpty || !now.Record.WALEmpty {
		return false, KeepWAL
	}
	if now.TreeDigest == "" || now.TreeDigest != now.Record.TreeDigest {
		return false, KeepTreeChanged
	}
	return true, KeepKept
}
