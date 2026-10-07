package hostbox

type StopInventoryEntry struct {
	Device, Inode   uint64
	Type            uint32
	Kind            string
	ArtifactID      string
	ManagedRoot     string
	RelativePath    string
	RowIdentity     string
	Ownership       string
	Materialization string
}

type StopInventory struct {
	Complete          bool
	Host              string
	Incarnation       string
	InstallationStamp uint64
	Box               string
	Enrollment        string
	DirectoryRevision string
	Entries           []StopInventoryEntry
}
