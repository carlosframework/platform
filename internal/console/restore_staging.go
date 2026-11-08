package console

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// hostHasStaging is a restore's staging check (instance restore #658, spec
// §3 item 3): whether host's move staging prefix moves/<host>/ in this
// console region's data bucket holds any object at all, of any name. It is
// the boundary promotion mirrors (activator backend_exec.go
// promoteStagedReplica lists MovesPrefix(host) and copies all of it), so a
// build-state.json alone counts, unlike the leftover rail's LTX-only test
// (hostHoldsReplicaData). The trailing slash keeps app.example.co from
// seeing app.example.com's keys.
//
// The listing is the bounded one the HA leftover rail uses on the same
// bucket (firstHALeftover): one key, then stop. Every error is returned,
// never read as empty, and a console with no data bucket cannot check.
func (s *Server) hostHasStaging(ctx context.Context, host string) (bool, error) {
	if !provision.ValidHostShape(host) {
		return false, fmt.Errorf("%q is not a hostname", host)
	}
	if s.cfg.SeedData == nil || s.cfg.HibernateBucket == "" {
		return false, errors.New("no data bucket on this console")
	}
	pages, ok := s.cfg.SeedData.(release.PageLister)
	if !ok {
		return false, errors.New("the data bucket has no bounded listing")
	}
	prefix := activator.MovesPrefix(host)
	if !strings.HasSuffix(prefix, "/") {
		return false, fmt.Errorf("staging prefix %q has no trailing slash", prefix)
	}
	ctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	keys, err := pages.ListPage(ctx, prefix, "", 1)
	if err != nil {
		return false, err
	}
	if len(keys) == 0 {
		return false, nil
	}
	if !strings.HasPrefix(keys[0], prefix) {
		return false, errors.New("the staging listing returned a key outside the prefix")
	}
	return true, nil
}
