//go:build !linux

package park

import "context"

func (l Local) parkLocal(context.Context, *localJournal) error { return ErrLocalUnsupported }

func localSupported() bool { return false }
