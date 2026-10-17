//go:build !linux

package instancectl

func (u ClaimUnits) restrictBoundNetwork(ClaimUnitStarted) error { return ErrClaimUnit }
