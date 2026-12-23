package mail

// Instance senders' lifecycle (instance senders design, decisions 1, 3, 12
// and 13, docs/superpowers/specs/2026-11-30-instance-senders-on-submission-design.md):
// create (idempotent, with a batch of address grants decided read-only
// before any write), a host-scoped cap, and removal in a retry-safe order
// behind Removing.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// ErrInvalidHost is a host that cannot name an instance.
var ErrInvalidHost = errors.New("mail: not a valid instance host")

// InstanceSenderID is the sender id of an instance: provision.InstanceID,
// the same id every other per-instance object uses.
func InstanceSenderID(host string) (string, error) {
	if !provision.ValidHostShape(host) {
		return "", fmt.Errorf("%q: %w", host, ErrInvalidHost)
	}
	id := provision.InstanceID(host)
	if !ValidSenderID(id) || id == SenderAppID {
		return "", fmt.Errorf("%q: %w", host, ErrInvalidHost)
	}
	return id, nil
}

// createPreflight is create's read-only half: the app is switched, the
// host's sender is not being removed, and the whole batch of addresses
// passes preflightGrants.
func createPreflight(ctx context.Context, s release.Store, acct, app, id string, canonical []string) error {
	appSender, _, err := GetSender(ctx, s, acct, app, SenderAppID)
	if err != nil {
		return err
	}
	if !Switched(appSender) {
		return ErrSubmissionOff
	}
	return preflightGrants(ctx, s, acct, app, id, canonical)
}

// claimUnserializedCreateInstanceSender creates the host's sender if it is
// absent, then grants the batch. Every refusal is decided before the first
// write. The default cap is the app sender's tier cap (TierCap's input is
// the grant's own DailyCap; zero means the default).
func claimUnserializedCreateInstanceSender(ctx context.Context, s release.Store, acct, app, host string,
	canonical []string, actor string, now time.Time) (*Sender, error) {
	id, err := InstanceSenderID(host)
	if err != nil {
		return nil, err
	}
	if err := createPreflight(ctx, s, acct, app, id, canonical); err != nil {
		return nil, err
	}
	sn, _, err := getInstanceSender(ctx, s, acct, app, id)
	if err != nil {
		return nil, err
	}
	if sn == nil {
		sn = &Sender{ID: id, Scope: ScopeInstance, Host: host, Source: SourceDomain,
			Grant: &GrantBlock{Source: "instance", At: now, By: actor}}
		if _, err := claimUnserializedPutSender(ctx, s, acct, app, sn, ""); err != nil {
			if !errors.Is(err, release.ErrCASConflict) {
				return nil, err
			}
			// A concurrent create won: use its record.
		}
	}
	if len(canonical) == 0 {
		sn, _, err = getInstanceSender(ctx, s, acct, app, id)
		return sn, err
	}
	return grantPreflighted(ctx, s, acct, app, id, canonical)
}

// CreateInstanceSender creates (or returns) the sender of one instance and
// grants it the given addresses. It needs only the app's submission switch
// (decision 1), not per-instance mode, so a backend can create every
// instance's sender before it turns the mode on.
func CreateInstanceSender(ctx context.Context, s release.Store, acct, app, host string, addresses []string,
	actor string, now time.Time) (*Sender, error) {
	return CreateInstanceSenderIf(ctx, s, acct, app, host, addresses, actor, now, nil)
}

// ErrNoInstance is CreateInstanceSenderIf's refusal when its precondition
// finds no instance at the host.
var ErrNoInstance = errors.New("mail: no instance at that host")

// CreateInstanceSenderIf is CreateInstanceSender with a precondition asked
// under the app lock, before any write: the console passes "the instance
// record exists", so a create cannot interleave with the instance's delete,
// which holds the same lock (whole-branch review R1 P1-1).
func CreateInstanceSenderIf(ctx context.Context, s release.Store, acct, app, host string, addresses []string,
	actor string, now time.Time, exists func(context.Context) (bool, error)) (*Sender, error) {
	canonical, err := canonicalAll(addresses)
	if err != nil {
		return nil, err
	}
	id, err := InstanceSenderID(host)
	if err != nil {
		return nil, err
	}
	defer lockMailApp(acct, app)()
	if exists != nil {
		ok, err := exists(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNoInstance
		}
	}
	if _, err := recoverAddressesAdmitted(ctx, s, acct, app, id); err != nil {
		return nil, err
	}
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedCreateInstanceSender(ctx, s, acct, app, host, canonical, actor, now)
	}
	var out *Sender
	err = WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			var err error
			out, err = claimUnserializedCreateInstanceSender(ctx, s, acct, app, host, canonical, actor, now)
			return err
		})
	})
	return out, err
}

// claimUnserializedSetInstanceSenderCap changes only the sender's cap. The
// second result is the grant the write that landed replaced.
func claimUnserializedSetInstanceSenderCap(ctx context.Context, s release.Store, acct, app, host string,
	dailyCap int, actor string, now time.Time) (*Sender, GrantBlock, error) {
	id, err := InstanceSenderID(host)
	if err != nil {
		return nil, GrantBlock{}, err
	}
	if dailyCap <= 0 {
		return nil, GrantBlock{}, fmt.Errorf("mail: daily cap %d: must be positive", dailyCap)
	}
	var was GrantBlock
	sn, err := mutateSender(ctx, s, acct, app, id, func(sn *Sender) bool {
		if sn.Grant == nil {
			sn.Grant = &GrantBlock{}
		}
		was = *sn.Grant // every attempt's own read: the last one's landed
		// The same number from the plan is still a change: it becomes the
		// operator's, which no plan change rewrites.
		if sn.Grant.DailyCap == dailyCap && sn.Grant.Source == "operator" {
			return false
		}
		sn.Grant.DailyCap = dailyCap
		sn.Grant.Source = "operator"
		sn.Grant.At, sn.Grant.By = now, actor
		return true
	})
	return sn, was, err
}

// SetInstanceSenderCap sets one instance sender's daily cap, leaving its
// addresses, pending transitions and pause as they are, and returns the
// grant it replaced beside the sender. Operator-only at the door.
func SetInstanceSenderCap(ctx context.Context, s release.Store, acct, app, host string, dailyCap int,
	actor string, now time.Time) (*Sender, GrantBlock, error) {
	defer lockMailApp(acct, app)()
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedSetInstanceSenderCap(ctx, s, acct, app, host, dailyCap, actor, now)
	}
	var out *Sender
	var was GrantBlock
	err := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			var err error
			out, was, err = claimUnserializedSetInstanceSenderCap(ctx, s, acct, app, host, dailyCap, actor, now)
			return err
		})
	})
	return out, was, err
}

// HasInstanceSender reports whether the host has a sender, by one strict
// read of its key.
func HasInstanceSender(ctx context.Context, s release.Store, acct, app, host string) (bool, error) {
	id, err := InstanceSenderID(host)
	if err != nil {
		return false, err
	}
	sn, _, err := getInstanceSender(ctx, s, acct, app, id)
	return sn != nil, err
}

// claimUnserializedRemoveInstanceSender removes one sender, in decision
// 13's order and idempotent from any interrupted state: mark Removing
// (from then on the mailer refuses its sends and CanSend is false), finish
// any pending transition, revoke every grant, check nothing is left, then
// delete the record by its etag.
func claimUnserializedRemoveInstanceSender(ctx context.Context, s release.Store, acct, app, id string, now time.Time) error {
	sn, _, err := getInstanceSender(ctx, s, acct, app, id)
	if err != nil {
		return err
	}
	if sn == nil {
		return unpinUnusedDomains(ctx, s, acct, app) // a retry after the record went
	}
	if _, err := mutateSender(ctx, s, acct, app, id, func(sn *Sender) bool {
		if sn.Removing != nil {
			return false
		}
		sn.Removing = &now
		return true
	}); err != nil {
		return err
	}
	if sn, err = claimUnserializedRecoverAddresses(ctx, s, acct, app, id); err != nil || sn == nil {
		return err // nil and nil: removed meanwhile
	}
	var grants []string
	if sn.Grant != nil {
		grants = slices.Clone(sn.Grant.Addresses)
	}
	for _, c := range grants {
		if _, err := claimUnserializedRevokeAddress(ctx, s, acct, app, id, c); err != nil {
			return err
		}
	}

	sn, etag, err := getInstanceSender(ctx, s, acct, app, id)
	if err != nil {
		return err
	}
	if sn == nil {
		return unpinUnusedDomains(ctx, s, acct, app)
	}
	if len(sn.Reserving) != 0 || len(sn.Releasing) != 0 || (sn.Grant != nil && len(sn.Grant.Addresses) != 0) {
		return fmt.Errorf("mail: %s/%s/%s: addresses still pending after release: %w", acct, app, id, release.ErrCASConflict)
	}
	if err := release.DeleteIfMatch(ctx, s, SenderKey(acct, app, id), etag); err != nil {
		return err
	}
	// Release every pin no address uses any more, reconciled across all
	// the app's domains rather than from this sender's grants: a retry
	// after an unpin failure has no grants left to name the domain
	// (whole-branch review R1 P2-3).
	return unpinUnusedDomains(ctx, s, acct, app)
}

// RemoveInstanceSender removes the host's sender (decision 13). An absent
// sender is success.
func RemoveInstanceSender(ctx context.Context, s release.Store, acct, app, host string, now time.Time) error {
	id, err := InstanceSenderID(host)
	if err != nil {
		return err
	}
	defer lockMailApp(acct, app)()
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedRemoveInstanceSender(ctx, s, acct, app, id, now)
	}
	return WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			return claimUnserializedRemoveInstanceSender(ctx, s, acct, app, id, now)
		})
	})
}

// claimUnserializedRemoveAllInstanceSenders is teardown's half: every
// instance sender of the app, from a strict inventory, so an unreadable
// one fails the teardown instead of outliving it.
func claimUnserializedRemoveAllInstanceSenders(ctx context.Context, s release.Store, acct, app string, now time.Time) error {
	all, err := ListSendersStrict(ctx, s, acct, app)
	if err != nil {
		return err
	}
	for _, sn := range InstanceSenders(all) {
		if err := claimUnserializedRemoveInstanceSender(ctx, s, acct, app, sn.ID, now); err != nil {
			return fmt.Errorf("mail: removing instance sender %s: %w", sn.ID, err)
		}
	}
	return nil
}
