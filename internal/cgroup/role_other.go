//go:build !linux

package cgroup

type ContainmentIdentity struct{ Device, Inode uint64 }

func (p *Prepared) Identity() (ContainmentIdentity, error) {
	return ContainmentIdentity{}, ErrStrictUnsupported
}
func (p *Prepared) PrepareRoleChild(string) (*Prepared, error) { return nil, ErrStrictUnsupported }
