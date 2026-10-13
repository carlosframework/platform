//go:build !unix

package hostguard

import "context"

func acquire(context.Context, string, string, ...bool) (func(), error) { return nil, ErrUnsupported }
