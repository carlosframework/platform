//go:build !unix

package hostguard

type recordDir struct {
	root     *RootAuthority
	snapshot *record
}

func openRecordDir(string) (*recordDir, error) { return nil, ErrUnsupported }
func (*recordDir) close()                      {}
func (*recordDir) read(string) (record, error) { return record{}, ErrUnsupported }
func (*recordDir) write(record) error          { return ErrUnsupported }
func (*recordDir) sync(string) error           { return ErrUnsupported }
