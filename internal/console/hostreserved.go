package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/provision"
)

// newHostRefusal says why no new instance can be made at host, or "": it is
// not one label under the app's domain, or its files could have the names of
// another host's (pubclass.ReservedEnding).
func newHostRefusal(host, domain string) string {
	if !provision.ValidHost(host, domain) {
		return "invalid host — an instance host is one DNS label followed by ." + domain
	}
	if x := pubclass.ReservedEnding(host); x != "" {
		return fmt.Sprintf(pubclass.HostReservedMsg, host, x)
	}
	return ""
}

// refuseReservedEnding is the same refusal at the record writers, which a
// demo and a claimed one come to without the create door. A record that
// names no files, such as a static site's, passes.
func refuseReservedEnding(rec provision.Record) error {
	if x := pubclass.ReservedEnding(rec.Host); x != "" && rec.DerivesPaths() {
		return &hostsUsedError{doorRefusal{Status: http.StatusBadRequest, Msg: fmt.Sprintf(pubclass.HostReservedMsg, rec.Host, x)}}
	}
	return nil
}

// moveSharesNames refuses the start of a move, before anything is copied,
// when files of two instances would have one name in a flat data directory,
// which is where a move lands: a host with a reserved ending, or one whose
// name another host is, plus a reserved ending. No such host can be made any
// more. One that already exists keeps running, and neither of the two moves.
//
// The other host is looked for among the rows the boxes publish, which the
// move has read already: a walk of every account's records would let one bad
// record elsewhere stop every move.
func moveSharesNames(host string, snap edgesSnapshot) *offlineRefusal {
	if x := pubclass.ReservedEnding(host); x != "" {
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf(moveReservedMsg, host, x)}
	}
	for _, f := range snap.Files {
		for other, raw := range f.Hosts {
			if !pubclass.SharesNames(host, other) {
				continue
			}
			var row struct{ Alias bool }
			if err := json.Unmarshal(raw, &row); err != nil || !row.Alias { // an alias has no files
				return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf(moveSharesNamesMsg, host, other)}
			}
		}
	}
	return nil
}

// moveSharesNamesNow is moveSharesNames on the edges files as they are, for a
// door that has not read them itself.
func (s *Server) moveSharesNamesNow(ctx context.Context, host string) *offlineRefusal {
	snap, err := s.liveEdges(ctx)
	if err != nil || !snap.EvidenceComplete() {
		return &offlineRefusal{status: http.StatusConflict, msg: "the fleet's edges files could not all be read. try again"}
	}
	return moveSharesNames(host, snap)
}

const (
	moveReservedMsg    = "%s cannot move. hostnames ending in %s clash with the platform's own file names. it keeps running where it is"
	moveSharesNamesMsg = "%s cannot move while %s exists. on one box, some of their files would have the same name"
)
