//go:build !linux

package cgroup

type ContainmentIdentity struct{ Device, Inode uint64 }

func (p *Prepared) Identity() (ContainmentIdentity, error) {
	return ContainmentIdentity{}, ErrStrictUnsupported
}
func (p *Prepared) PrepareRoleChild(string) (*Prepared, error) { return nil, ErrStrictUnsupported }

func (p *Prepared) PrepareRoleChildWithIntent(string, func(ContainmentIdentity) error) (*Prepared, error) {
	return nil, ErrStrictUnsupported
}
