package rootparticipation

import "context"

func (l Ledger) EndUpdate(ctx context.Context, id string) error {
	return l.EndUpdateWith(ctx, id, nil)
}
