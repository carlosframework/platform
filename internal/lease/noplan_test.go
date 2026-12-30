package lease

import (
	"context"
	"errors"
	"testing"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

type v3Too struct {
	*listingClient
	litestream.ReplicaClientV3
}

func (v3Too) GenerationsV3(context.Context) ([]string, error) { return []string{"g"}, nil }

// Files that give no database are refused as the restore refuses them, before
// the box's own copy is moved. A start that isn't refused asks the store for
// nothing more than it did.
func TestFilesThatGiveNoDatabaseAreRefusedBeforeARestore(t *testing.T) {
	gap := []ltx.FileInfo{l0Info(1, 4), l0Info(7, 8)}
	reset := errors.New("connection reset")
	for name, c := range map[string]struct {
		infos []ltx.FileInfo
		fails error // the store's next listing
		want  error
		lists bool
	}{
		"nothing there":              {},
		"whole":                      {infos: []ltx.FileInfo{l0Info(1, 4), l0Info(5, 8)}},
		"no first file":              {infos: []ltx.FileInfo{l0Info(5, 8)}, want: ErrNoChainStart, lists: true},
		"a gap":                      {infos: gap, want: ErrChainGap, lists: true},
		"a gap that isn't confirmed": {infos: gap, fails: reset, want: errAny, lists: true},
	} {
		client := &listingClient{infos: c.infos, listErr: c.fails, failList: 1}
		err := refuseNoPlan(t.Context(), listed(client, c.infos), client)
		if (err == nil) != (c.want == nil) || c.want != nil && c.want != errAny && !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if c.want == errAny && errors.Is(err, ErrNoRestorableBackup) {
			t.Errorf("%s: %v names a broken backup", name, err)
		}
		if (client.lists > 0) != c.lists {
			t.Errorf("%s: the store was listed %d times", name, client.lists)
		}
		if err := refuseNoPlan(t.Context(), listed(client, c.infos), v3Too{listingClient: client}); err != nil {
			t.Errorf("%s, with a backup of the older format beside it: %v", name, err)
		}
	}
}

var errAny = errors.New("any")
