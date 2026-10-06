//go:build !unix

package hostguard

import "context"

func acquire(context.Context, string, string) (func(), error) { return nil, ErrUnsupported }
