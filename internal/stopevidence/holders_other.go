//go:build !linux

package stopevidence

import "context"

func Holders(context.Context, string, []string, []FileIdentity) ([]Descriptor, error) {
	return nil, ErrUnsupported
}
func OwnDescriptors(context.Context, string, int, []string) ([]DescriptorHint, error) {
	return nil, ErrUnsupported
}
func ReplicatorOnly(context.Context, string, []Descriptor, Agent, []DescriptorHint) ([]Descriptor, error) {
	return nil, ErrUnsupported
}

func HoldersWithPrefixes(context.Context, string, []string, []string, []FileIdentity) ([]Descriptor, error) {
	return nil, ErrUnsupported
}
