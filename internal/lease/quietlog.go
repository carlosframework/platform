package lease

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/benbjohnson/litestream"
)

// Litestream logs one INFO "replica sync" line per database on every sync.
// The box-wide binary is held to WARN by LOG_LEVEL in its unit; this is the
// same floor for the replicator embedded here, whose lines would otherwise
// land in carlos's own journal through slog.Default(). On a capped journal
// those lines are what pushed everything else out after about two hours
// (discussion #802). Warnings and errors still come through.

// warnFloor passes on only records at WARN or above.
type warnFloor struct{ slog.Handler }

func (h warnFloor) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn && h.Handler.Enabled(ctx, l)
}

func (h warnFloor) WithAttrs(attrs []slog.Attr) slog.Handler {
	return warnFloor{h.Handler.WithAttrs(attrs)}
}

func (h warnFloor) WithGroup(name string) slog.Handler {
	return warnFloor{h.Handler.WithGroup(name)}
}

// quietStoreLogs replaces the loggers litestream.NewStore gave the store and
// its database with the same ones held to WARN. Call it after NewStore and
// before Open: NewStore sets the database's logger, Open starts the work
// that logs.
func quietStoreLogs(store *litestream.Store, db *litestream.DB) {
	quiet := slog.New(warnFloor{slog.Default().Handler()}).With(litestream.LogKeySystem, litestream.LogSystemStore)
	store.Logger = quiet
	db.SetLogger(quiet.With(litestream.LogKeyDB, filepath.Base(db.Path())))
}
