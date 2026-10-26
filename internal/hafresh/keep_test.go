package hafresh

import "testing"

func TestDecideKeep(t *testing.T) {
	self := Self{Ref: "a", IID: "i-a"}
	m := Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: 9, FilesGen: "3:ab", Clean: true}
	rec := LocalRecord{Marker: m, DB: FileID{1, 2, 3, 4}, WALEmpty: true, TreeDigest: "d"}
	ok := LocalNow{HaveRecord: true, Record: rec, DBExists: true, DB: rec.DB, WALEmpty: true, TreeDigest: "d"}
	if k, r := DecideKeep(View{Lock: Lock{Release: &m}}, self, "L1", ok); !k || r != "kept" {
		t.Fatal(r)
	}
	try := func(want string, f func(*Marker, *LocalNow, *string)) {
		t.Helper()
		m2, n2, l := m, ok, "L1"
		f(&m2, &n2, &l)
		if k, r := DecideKeep(View{Lock: Lock{Release: &m2}}, self, l, n2); k || r != want {
			t.Errorf("want %s, got %v %s", want, k, r)
		}
	}
	try("unclean", func(m *Marker, n *LocalNow, _ *string) { m.Clean = false; n.Record.Marker.Clean = false })
	try("other-box", func(m *Marker, _ *LocalNow, _ *string) { m.IID = "i-b" })
	try("lifetime", func(_ *Marker, _ *LocalNow, l *string) { *l = "" })
	try("txid", func(_ *Marker, n *LocalNow, _ *string) { n.Record.Marker.TXID = 8 })
	try("db-changed", func(_ *Marker, n *LocalNow, _ *string) { n.DB.CtimeNs++ })
	try("wal", func(_ *Marker, n *LocalNow, _ *string) { n.WALEmpty = false })
	try("tree-changed", func(_ *Marker, n *LocalNow, _ *string) { n.TreeDigest = "e" })

	// G4: the reasons the plan's test leaves out.
	try("no-record", func(_ *Marker, n *LocalNow, _ *string) { n.HaveRecord = false })
	try("files-gen", func(_ *Marker, n *LocalNow, _ *string) { n.Record.Marker.FilesGen = "2:cd" })
	try("no-db", func(_ *Marker, n *LocalNow, _ *string) { n.DBExists = false })
	for name, v := range map[string]View{
		"absent":            {Absent: true},
		"a held lease":      {Lock: Lock{Owner: OwnerFor(self, 7, true)}},
		"a legacy lock":     {Lock: Lock{Owner: "ip-10-0-0-1:77"}},
		"marker owner only": {Lock: Lock{Owner: MarkerOwner(m)}},
	} {
		if k, r := DecideKeep(v, self, "L1", ok); k || r != "no-marker" {
			t.Errorf("%s: want no-marker, got %v %s", name, k, r)
		}
	}

	// Beyond the plan: the other identity checks and the record's own
	// facts.
	try("other-box", func(m *Marker, _ *LocalNow, _ *string) { m.Box = "b" })
	try("lifetime", func(_ *Marker, _ *LocalNow, l *string) { *l = "L2" })
	// An empty lifetime counts, even against a marker with none.
	try("lifetime", func(m *Marker, n *LocalNow, l *string) { m.Lifetime, n.Record.Marker.Lifetime, *l = "", "", "" })
	try("db-changed", func(_ *Marker, n *LocalNow, _ *string) { n.DB.Inode++ })
	try("db-changed", func(_ *Marker, n *LocalNow, _ *string) { n.DB.Size++ })
	try("db-changed", func(_ *Marker, n *LocalNow, _ *string) { n.DB.MtimeNs++ })
	try("wal", func(_ *Marker, n *LocalNow, _ *string) { n.Record.WALEmpty = false })
	try("tree-changed", func(_ *Marker, n *LocalNow, _ *string) { n.TreeDigest, n.Record.TreeDigest = "", "" })
	// A box that does not know its instance id never proves the marker
	// its own, even one written with no iid either.
	noIID := m
	noIID.IID = ""
	n := ok
	n.Record.Marker = noIID
	if k, r := DecideKeep(View{Lock: Lock{Release: &noIID}}, Self{Ref: "a"}, "L1", n); k || r != "other-box" {
		t.Errorf("unknown iid: %v %s", k, r)
	}
	// The order: an unclean marker naming another box is "unclean", and a
	// clean one naming another box with no record is "other-box".
	other := m
	other.Clean, other.IID = false, "i-b"
	if _, r := DecideKeep(View{Lock: Lock{Release: &other}}, self, "L1", LocalNow{}); r != "unclean" {
		t.Errorf("order: %s", r)
	}
	other.Clean = true
	if _, r := DecideKeep(View{Lock: Lock{Release: &other}}, self, "L1", LocalNow{}); r != "other-box" {
		t.Errorf("order: %s", r)
	}
	// The zero LocalNow never keeps.
	if k, r := DecideKeep(View{Lock: Lock{Release: &m}}, self, "L1", LocalNow{}); k || r != "no-record" {
		t.Errorf("zero local state: %v %s", k, r)
	}
}
