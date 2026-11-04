package appconfig

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/carlosframework/platform/internal/release"
)

// CopiesOf reads the default bundle's app-wide count. Omission means one.
func CopiesOf(m *Manifest) int {
	if m == nil || m.Copies == 0 {
		return 1
	}
	return m.Copies
}

// SetCopies changes only the default bundle, preserving its other fields.
// Once enabled, an explicit count survives decreases so publication checks
// can wait for outstanding assignments. An unchanged value writes nothing.
func SetCopies(ctx context.Context, s release.Store, acct, app string, n int) (int, error) {
	var stored int
	err := release.WithAppMutation(ctx, s, acct, app, "appconfig.SetCopies", func(ctx context.Context) error {
		if !release.ValidAccount(acct) || !release.ValidApp(app) {
			return fmt.Errorf("config: invalid account/app %q/%q", acct, app)
		}
		if n < 1 {
			return fmt.Errorf("copies must be a whole number of at least 1")
		}
		key := Key(acct, app)
		m, etag, _, err := getForWriteAt(ctx, s, key, app)
		if err != nil {
			return err
		}
		if CopiesOf(&m) == n {
			stored = n
			return nil
		}
		m.Copies = n
		m.Schema, m.App = manifestSchema(&m), app
		raw, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		if _, err = s.Put(ctx, key, raw, etag); err != nil {
			return err
		}
		touchLogged(ctx, s, acct, app)
		stored = n
		return nil
	})
	return stored, err
}
