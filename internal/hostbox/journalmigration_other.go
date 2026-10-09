//go:build !linux

package hostbox

import (
	"context"
	"errors"
)

var ErrLegacyJournalMigration = errors.New("legacy claim journals need the offline migration: run carlos system journal-migrate")

func (s *JournalService) CheckLegacyMigration(context.Context, string) (error, error) {
	return nil, ErrUnsupported
}

func (s *JournalService) MigrateLegacy(context.Context, string, string, string, func(context.Context) (func(), error), func(context.Context, LaunchInventory, StopInventory, StopKernelJournal) error, ...func(context.Context) error) error {
	return ErrUnsupported
}
