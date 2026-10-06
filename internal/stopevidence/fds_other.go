//go:build !linux

package stopevidence

import "context"

func FDHolders(string, []string) ([]int, error)                { return nil, ErrUnsupported }
func scanFDs(context.Context, string, []string) ([]int, error) { return nil, ErrUnsupported }
