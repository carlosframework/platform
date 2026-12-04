package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// ErrSenderInventory is ListSendersStrict's refusal: a sender key exists but
// could not be read or decoded, so "these are all the app's senders" cannot
// be answered (instance senders decision 16 (b)).
var ErrSenderInventory = errors.New("mail: could not read every sender of the app")

// ListSendersStrict is ListSenders for the decisions that must rest on a
// complete inventory: whether any instance sender exists (the mode
// switches, submission off) and whether every one was removed (teardown).
// ListSenders skips a sibling it cannot read, which is right for a status
// reply and wrong for these. Same order: app sender first, the rest by id.
// It has no legacy fallback: an app with no app sender record has none.
func ListSendersStrict(ctx context.Context, s release.Store, acct, app string) ([]*Sender, error) {
	if !release.ValidAccount(acct) || !release.ValidApp(app) {
		return nil, fmt.Errorf("mail: invalid account or app %q/%q", acct, app)
	}
	keys, err := s.List(ctx, SendersPrefix(acct, app))
	if err != nil {
		return nil, err
	}
	var appSender *Sender
	var rest []*Sender
	for _, k := range keys {
		if !strings.HasSuffix(k, ".json") {
			continue
		}
		raw, _, err := s.Get(ctx, k)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrSenderInventory, k, err)
		}
		var sn Sender
		if err := json.Unmarshal(raw, &sn); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrSenderInventory, k, err)
		}
		if sn.ID == SenderAppID {
			appSender = &sn
			continue
		}
		rest = append(rest, &sn)
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i].ID < rest[j].ID })
	out := make([]*Sender, 0, len(rest)+1)
	if appSender != nil {
		out = append(out, appSender)
	}
	return append(out, rest...), nil
}

// InstanceSenders is the instance senders among all.
func InstanceSenders(all []*Sender) []*Sender {
	var out []*Sender
	for _, sn := range all {
		if sn != nil && sn.Scope == ScopeInstance {
			out = append(out, sn)
		}
	}
	return out
}
