//go:build !linux

package instancectl

func claimRootDir(string) error { return ErrClaimUnit }
