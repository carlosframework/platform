package host

import (
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/edge"
)

// newImageKeyOpener is the edge's image key opener (edge image resize spec
// §5): the box's own secrets keys, read once here, opening an envelope only
// for the (account, app) it was sealed for. A secrets key that does not parse
// is an error; a missing one opens nothing, and each envelope is refused.
func newImageKeyOpener(getenv func(string) string) (edge.ImageKeyOpener, error) {
	keys, err := appconfig.LoadKeys(trimmedEnv(getenv))
	if err != nil {
		return nil, err
	}
	return func(account, app, sealed string) ([]byte, error) {
		return appconfig.OpenKeys(keys, appconfig.Binding{Account: account, App: app}, sealed, "")
	}, nil
}
