package mail

// Instance senders' address grants (instance senders design, decisions 6
// and 15, docs/superpowers/specs/2026-11-30-instance-senders-on-submission-design.md).
//
// THE INVARIANT, enforced in one place (claimAddressKey and the grant's
// final step): NO TWO SENDER RECORDS EVER GRANT ONE ADDRESS. The sender
// record is the authority; the address key is an index that makes the
// check cheap, under two rules:
//
//  1. A key blocks a grant only while the sender it names LISTS the
//     address (Grant.Addresses, Reserving or Releasing). A key whose sender
//     lists nothing is stale, and a new holder takes it over by CAS on its
//     etag. A stale key is therefore garbage, never authority.
//  2. Every write of a key carries a fresh nonce, so its etag always
//     changes, and a sender moves an address from Reserving into
//     Grant.Addresses only after re-reading the key and finding its own
//     latest nonce. Two senders racing one address are serialized by the
//     key's etag; the loser re-reads, finds the winner listing it, and is
//     refused.
//
// A grant moves an address Reserving → key claimed → Grant.Addresses; a
// revoke moves it Grant.Addresses → Releasing → own key deleted → gone; a
// grant refuses an address still Releasing (ErrAddressPending), so a
// release never deletes a key under a fresh grant. Recovery finishes every
// pending step forward. None of this rests on the mail claim gate, which a
// console without HostClaim does not have (claimMailStore returns the bare
// store): each rule holds under any interleaving. The mailer honours only
// Grant.Addresses.
//
// Every refusal is decided READ-ONLY before the first write of its
// admitted call: under the gate, an admitted call that fails after any
// write retains the gate (claim_gate.go:425-427). Recovery runs as its own
// admitted call, before the call that may refuse.
//
// SERIALIZATION (Paul's ruling on #1558, option (a)): every exported
// function here holds the app's process lock (applock.go) for its whole
// run, and the domain pin holds the domain's. The rules above make each
// step safe on its own; the lock is what makes the sequence of steps safe
// on a console without the mail claim gate, where three review rounds
// showed the rules alone are not enough.
//
// Domain sharing (decision 6) is pinned on the domain record itself:
// AddressApp is set by CAS before an address is reserved, and EnsureDomain
// refuses another app in the same CAS'd write that would add it. The
// mailer also sends an address only from a domain its app holds alone.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// MaxSenderAddresses bounds one instance sender's address grants
// (decision 12).
const MaxSenderAddresses = 50

var (
	// ErrAddressTaken is a grant of an address another sender of the app
	// holds. Deliberately neutral: it never names the holder.
	ErrAddressTaken = errors.New("mail: that address is already in use")
	// ErrAddressDomainShared is a grant on a domain whose record lists any
	// app but this one (decision 6, refused up front).
	ErrAddressDomainShared = errors.New("mail: the address's domain is shared with another app")
	// ErrAddressDomainNotApp is a grant on a domain the app sender is not
	// granted, or that has no domain record.
	ErrAddressDomainNotApp = errors.New("mail: the address's domain is not one this app sends from")
	// ErrTooManyAddresses is a grant past MaxSenderAddresses.
	ErrTooManyAddresses = errors.New("mail: too many addresses on one sender")
	// ErrAddressesInUse is the refusal of a domain change while instance
	// address grants depend on the domain; AddressesInUseError carries the
	// count.
	ErrAddressesInUse = errors.New("mail: instance addresses use this domain")
	// ErrSenderRemoving is a grant to, or a create of, a sender whose
	// removal has begun. Revoke and recover stay allowed: removal needs them.
	ErrSenderRemoving = errors.New("mail: the sender is being removed")
	// ErrNoSuchSender is an address change on an instance sender that does
	// not exist.
	ErrNoSuchSender = errors.New("mail: no such instance sender")
	// ErrAddressPending is a grant of an address the sender is still
	// releasing; recovery finishes the release, then the grant may run.
	ErrAddressPending = errors.New("mail: that address is still being released")
	// errAddressClaimMismatch is an address another live sender claimed
	// between the read-only check and the write. Only possible without the
	// mail claim gate; under it, it is an inconsistency and correctly
	// retains the gate.
	errAddressClaimMismatch = fmt.Errorf("mail: claimed by another sender meanwhile: %w", ErrAddressTaken)
	// errAddressConcurrent is a grant whose address a concurrent call
	// finished or revoked first. Only possible without the gate.
	errAddressConcurrent = errors.New("mail: address changed by a concurrent call")
)

// AddressesInUseError is ErrAddressesInUse with what a door names: the
// domain and how many grants, reservations and releases use it.
type AddressesInUseError struct {
	Domain string
	Count  int
}

func (e *AddressesInUseError) Error() string {
	if e.Count <= 0 {
		return fmt.Sprintf("mail: %s is held for one app's instance addresses", e.Domain)
	}
	return fmt.Sprintf("mail: %d instance address(es) use %s", e.Count, e.Domain)
}

// Is makes errors.Is(err, ErrAddressesInUse) hold.
func (e *AddressesInUseError) Is(target error) bool { return target == ErrAddressesInUse }

// addressClaim is the body at AddressKey.
type addressClaim struct {
	Sender string `json:"sender"`
	// Nonce changes on every write, so the key's etag always does (rule 2).
	Nonce string `json:"nonce,omitempty"`
}

// AddressKey is the uniqueness key of one canonical address in one app.
// Inside the app prefix, so release.PurgeApp sweeps it (decision 6). The
// caller passes a canonical address (mailwire.CanonicalAddress), which can
// contain no "/".
func AddressKey(acct, app, canonical string) string {
	return release.AppPrefix(acct, app) + "email/addresses/" + canonical + ".json"
}

// readAddressClaim reads one address key. exists is false for an absent key.
func readAddressClaim(ctx context.Context, s release.Store, key string) (sender, etag string, exists bool, err error) {
	raw, etag, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	var c addressClaim
	if err := json.Unmarshal(raw, &c); err != nil {
		return "", "", false, fmt.Errorf("mail: %s: %w", key, err)
	}
	return c.Sender, etag, true, nil
}

// readAddressClaimFull is readAddressClaim with the key's nonce.
func readAddressClaimFull(ctx context.Context, s release.Store, key string) (addressClaim, string, bool, error) {
	raw, etag, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return addressClaim{}, "", false, nil
	}
	if err != nil {
		return addressClaim{}, "", false, err
	}
	var c addressClaim
	if err := json.Unmarshal(raw, &c); err != nil {
		return addressClaim{}, "", false, fmt.Errorf("mail: %s: %w", key, err)
	}
	return c, etag, true, nil
}

// lists reports whether a sender record names the address anywhere.
func lists(sn *Sender, c string) bool {
	return sn != nil && (slices.Contains(sn.Reserving, c) || slices.Contains(sn.Releasing, c) ||
		(sn.Grant != nil && slices.Contains(sn.Grant.Addresses, c)))
}

// liveHolder reports whether the key's sender (other than id) still lists
// the address, which is what makes its key block (rule 1).
func liveHolder(ctx context.Context, s release.Store, acct, app, holder, c string) (bool, error) {
	if holder == "" || !ValidSenderID(holder) {
		return false, nil
	}
	sn, _, err := GetSender(ctx, s, acct, app, holder)
	if err != nil {
		return false, err
	}
	return lists(sn, c), nil
}

func newNonce() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// claimAddressKey is the ONE writer of address keys: it makes the key name
// id with a fresh nonce, creating it, rewriting this sender's own key, or
// taking over a stale one, each by CAS. It returns the nonce written, or
// errAddressClaimMismatch when another sender that still lists the
// address holds the key.
func claimAddressKey(ctx context.Context, s release.Store, acct, app, id, c string) (string, error) {
	key := AddressKey(acct, app, c)
	for attempt := 0; attempt < 8; attempt++ {
		cur, etag, exists, err := readAddressClaimFull(ctx, s, key)
		if err != nil {
			return "", err
		}
		if exists && cur.Sender != id {
			live, err := liveHolder(ctx, s, acct, app, cur.Sender, c)
			if err != nil {
				return "", err
			}
			if live {
				return "", fmt.Errorf("%s: %w", c, errAddressClaimMismatch)
			}
		}
		nonce, err := newNonce()
		if err != nil {
			return "", err
		}
		body, err := json.Marshal(addressClaim{Sender: id, Nonce: nonce})
		if err != nil {
			return "", err
		}
		if _, err := s.Put(ctx, key, body, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				continue
			}
			return "", err
		}
		return nonce, nil
	}
	return "", fmt.Errorf("mail: %s: address key kept changing: %w", c, release.ErrCASConflict)
}

// keyCarries reports whether the key still carries this sender's nonce.
func keyCarries(ctx context.Context, s release.Store, acct, app, id, c, nonce string) (bool, error) {
	cur, _, exists, err := readAddressClaimFull(ctx, s, AddressKey(acct, app, c))
	if err != nil {
		return false, err
	}
	return exists && cur.Sender == id && cur.Nonce == nonce, nil
}

// unpinDomainIfUnused clears the domain's AddressApp pin once no grant,
// reservation or release of app's instance senders uses it any more
// (Task 3 review R3/R4 P2: the pin is no longer permanent). The caller
// holds the app lock, so no grant of the app can start meanwhile; the
// domain lock serializes the clear with any other pin or app-add.
func unpinDomainIfUnused(ctx context.Context, s release.Store, acct, app, domain string) error {
	defer lockMailDomain(acct, domain)()
	n, err := addressesUseDomain(ctx, s, acct, app, domain)
	if err != nil || n > 0 {
		return err
	}
	for attempt := 0; attempt < 8; attempt++ {
		rec, etag, err := GetDomain(ctx, s, acct, domain)
		if err != nil || rec == nil || rec.AddressApp != app {
			return err
		}
		rec.AddressApp = ""
		if _, err := claimUnserializedPutDomain(ctx, s, acct, rec, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return fmt.Errorf("mail: %s: domain record kept changing: %w", domain, release.ErrCASConflict)
}

// unpinUnusedDomains reconciles every domain the app sender is granted:
// a pin to this app that no address uses any more is released.
func unpinUnusedDomains(ctx context.Context, s release.Store, acct, app string) error {
	appSender, _, err := GetSender(ctx, s, acct, app, SenderAppID)
	if err != nil || appSender == nil || appSender.Grant == nil {
		return err
	}
	for _, d := range appSender.Grant.Domains {
		if err := unpinDomainIfUnused(ctx, s, acct, app, d); err != nil {
			return err
		}
	}
	return nil
}

// pinDomainForAddresses sets the domain record's AddressApp to app by CAS,
// refusing a domain any other app holds or is pinned to (decision 6).
func pinDomainForAddresses(ctx context.Context, s release.Store, acct, app, domain string) error {
	defer lockMailDomain(acct, domain)()
	for attempt := 0; attempt < 8; attempt++ {
		rec, etag, err := GetDomain(ctx, s, acct, domain)
		if err != nil {
			return err
		}
		if rec == nil {
			return fmt.Errorf("%s: %w", domain, ErrAddressDomainNotApp)
		}
		if len(rec.Apps) != 1 || rec.Apps[0] != app || (rec.AddressApp != "" && rec.AddressApp != app) {
			return fmt.Errorf("%s: %w", domain, ErrAddressDomainShared)
		}
		if rec.AddressApp == app {
			return nil
		}
		rec.AddressApp = app
		if _, err := claimUnserializedPutDomain(ctx, s, acct, rec, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return fmt.Errorf("mail: %s: domain record kept changing: %w", domain, release.ErrCASConflict)
}

// getInstanceSender reads an instance sender; nil with no error when absent.
func getInstanceSender(ctx context.Context, s release.Store, acct, app, id string) (*Sender, string, error) {
	sn, etag, err := GetSender(ctx, s, acct, app, id)
	if err != nil || sn == nil {
		return nil, "", err
	}
	if sn.Scope != ScopeInstance {
		return nil, "", fmt.Errorf("mail: %s/%s/%s is not an instance sender: %w", acct, app, id, ErrNoSuchSender)
	}
	return sn, etag, nil
}

// mutateSender applies edit to the instance sender under CAS, re-reading on
// a conflict. edit reports whether it changed anything; nothing is written
// when it did not.
func mutateSender(ctx context.Context, s release.Store, acct, app, id string, edit func(*Sender) bool) (*Sender, error) {
	for attempt := 0; attempt < 8; attempt++ {
		sn, etag, err := getInstanceSender(ctx, s, acct, app, id)
		if err != nil {
			return nil, err
		}
		if sn == nil {
			return nil, ErrNoSuchSender
		}
		if !edit(sn) {
			return sn, nil
		}
		if _, err := claimUnserializedPutSender(ctx, s, acct, app, sn, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				continue
			}
			return nil, err
		}
		return sn, nil
	}
	return nil, fmt.Errorf("mail: %s/%s/%s: sender kept changing: %w", acct, app, id, release.ErrCASConflict)
}

func without(list []string, v string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(x string) bool { return x == v })
}

func addressDomain(canonical string) string {
	return canonical[strings.LastIndexByte(canonical, '@')+1:]
}

// canonicalAll canonicalises and de-duplicates a batch, in order.
func canonicalAll(addresses []string) ([]string, error) {
	var out []string
	for _, a := range addresses {
		c, err := mailwire.CanonicalAddress(a)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a, err)
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out, nil
}

// preflightGrants makes every refusal of a batch grant, read-only: the
// sender (absent is allowed: a create is about to write it) is not being
// removed; the batch fits the limit; each address's domain is granted to
// the app sender and held by this app alone; no key names another sender.
// An address already granted to this sender is not counted again.
func preflightGrants(ctx context.Context, s release.Store, acct, app, id string, canonical []string) error {
	sn, _, err := getInstanceSender(ctx, s, acct, app, id)
	if err != nil {
		return err
	}
	var held []string
	if sn != nil {
		if sn.Removing != nil {
			return ErrSenderRemoving
		}
		if sn.Grant != nil {
			held = append(held, sn.Grant.Addresses...)
		}
		held = append(held, sn.Reserving...)
		for _, c := range canonical {
			if slices.Contains(sn.Releasing, c) {
				return fmt.Errorf("%s: %w", c, ErrAddressPending)
			}
		}
	}
	total := len(held)
	for _, c := range canonical {
		if !slices.Contains(held, c) {
			total++
		}
	}
	if total > MaxSenderAddresses {
		return ErrTooManyAddresses
	}
	appSender, _, err := GetSender(ctx, s, acct, app, SenderAppID)
	if err != nil {
		return err
	}
	for _, c := range canonical {
		domain := addressDomain(c)
		if appSender == nil || appSender.Grant == nil || !slices.Contains(appSender.Grant.Domains, domain) {
			return fmt.Errorf("%s: %w", c, ErrAddressDomainNotApp)
		}
		rec, _, err := GetDomain(ctx, s, acct, domain)
		if err != nil {
			return err
		}
		if rec == nil {
			return fmt.Errorf("%s: %w", c, ErrAddressDomainNotApp)
		}
		if len(rec.Apps) != 1 || rec.Apps[0] != app || (rec.AddressApp != "" && rec.AddressApp != app) {
			return fmt.Errorf("%s: %w", c, ErrAddressDomainShared)
		}
		holder, _, exists, err := readAddressClaim(ctx, s, AddressKey(acct, app, c))
		if err != nil {
			return err
		}
		if exists && holder != id {
			live, err := liveHolder(ctx, s, acct, app, holder, c)
			if err != nil {
				return err
			}
			if live {
				return fmt.Errorf("%s: %w", c, ErrAddressTaken)
			}
		}
	}
	return nil
}

// grantPreflighted writes a batch that preflightGrants accepted, under the
// same admitted call: reserve all, write each key, then grant all. A key
// that turns out to name another sender here changed under the gate and is
// an error (the gate stays retained, as an uncertain effect should).
func grantPreflighted(ctx context.Context, s release.Store, acct, app, id string, canonical []string) (*Sender, error) {
	var domains []string
	for _, c := range canonical {
		if d := addressDomain(c); !slices.Contains(domains, d) {
			domains = append(domains, d)
		}
	}
	for _, d := range domains {
		if err := pinDomainForAddresses(ctx, s, acct, app, d); err != nil {
			return nil, err
		}
	}
	var todo []string
	var pending error
	if _, err := mutateSender(ctx, s, acct, app, id, func(sn *Sender) bool {
		todo, pending = todo[:0], nil
		changed := false
		for _, c := range canonical {
			if sn.Grant != nil && slices.Contains(sn.Grant.Addresses, c) {
				continue
			}
			if slices.Contains(sn.Releasing, c) {
				// A release began since the preflight read (only possible
				// unserialized): reserve nothing, write nothing.
				pending = fmt.Errorf("%s: %w", c, ErrAddressPending)
				return false
			}
			if !slices.Contains(sn.Reserving, c) {
				sn.Reserving = append(sn.Reserving, c)
				changed = true
			}
			todo = append(todo, c)
		}
		return changed
	}); err != nil {
		return nil, err
	}
	if pending != nil {
		return nil, pending
	}
	return finishReservations(ctx, s, acct, app, id, todo)
}

// finishReservations claims each reserved address's key, then, in one
// CAS, grants the ones whose key still carries this sender's own nonce and
// drops the ones another live sender holds. It is the grant's and
// recovery's shared last step: rule 2 lives here. A key that names this
// sender with another nonce means a concurrent call of the same sender
// (recovery, or a retry) is finishing it: the address is left reserved for
// that call. An address granted by the end is success, however it got
// there; one lost to another sender is errAddressClaimMismatch; one still
// pending or gone is errAddressConcurrent.
func finishReservations(ctx context.Context, s release.Store, acct, app, id string, todo []string) (*Sender, error) {
	won := map[string]string{}
	var lost []string
	for _, c := range todo {
		nonce, err := claimAddressKey(ctx, s, acct, app, id, c)
		switch {
		case err == nil:
			won[c] = nonce
		case errors.Is(err, errAddressClaimMismatch):
			lost = append(lost, c)
		default:
			return nil, err
		}
	}
	// Re-read every won key just before the CAS. While the address stays in
	// Reserving, no other sender can take the key (rule 1), so a key that no
	// longer carries this nonce was rewritten by this same sender.
	for c, nonce := range won {
		ok, err := keyCarries(ctx, s, acct, app, id, c, nonce)
		if err != nil {
			return nil, err
		}
		if !ok {
			delete(won, c)
		}
	}
	sn, err := mutateSender(ctx, s, acct, app, id, func(sn *Sender) bool {
		changed := false
		for c := range won {
			if !slices.Contains(sn.Reserving, c) {
				continue
			}
			sn.Reserving = without(sn.Reserving, c)
			if sn.Grant == nil {
				sn.Grant = &GrantBlock{}
			}
			if !slices.Contains(sn.Grant.Addresses, c) {
				sn.Grant.Addresses = append(sn.Grant.Addresses, c)
			}
			changed = true
		}
		for _, c := range lost {
			if slices.Contains(sn.Reserving, c) {
				sn.Reserving = without(sn.Reserving, c)
				changed = true
			}
		}
		return changed
	})
	if err != nil {
		return nil, err
	}
	var notGranted []string
	for _, c := range todo {
		if (sn.Grant == nil || !slices.Contains(sn.Grant.Addresses, c)) && !slices.Contains(lost, c) {
			notGranted = append(notGranted, c)
		}
	}
	if len(lost) > 0 {
		return sn, fmt.Errorf("%s: %w", strings.Join(lost, ", "), errAddressClaimMismatch)
	}
	if len(notGranted) > 0 {
		return sn, fmt.Errorf("%s: %w", strings.Join(notGranted, ", "), errAddressConcurrent)
	}
	return sn, nil
}

// deleteOwnAddressClaim deletes the key only when it names this sender, by
// its read etag.
func deleteOwnAddressClaim(ctx context.Context, s release.Store, acct, app, id, c string) error {
	key := AddressKey(acct, app, c)
	holder, etag, exists, err := readAddressClaim(ctx, s, key)
	if err != nil || !exists || holder != id {
		return err
	}
	return release.DeleteIfMatch(ctx, s, key, etag)
}

// claimUnserializedRecoverAddresses finishes every pending transition,
// forward: each Reserving address goes through finishReservations (its key
// claimed, then granted or dropped), and each Releasing address has its own
// key deleted and is dropped. An absent sender is nothing to recover.
func claimUnserializedRecoverAddresses(ctx context.Context, s release.Store, acct, app, id string) (*Sender, error) {
	sn, _, err := getInstanceSender(ctx, s, acct, app, id)
	if err != nil || sn == nil {
		return sn, err
	}
	if len(sn.Reserving) == 0 && len(sn.Releasing) == 0 {
		return sn, nil
	}
	releasing := slices.Clone(sn.Releasing)
	for _, c := range releasing {
		if err := deleteOwnAddressClaim(ctx, s, acct, app, id, c); err != nil {
			return nil, err
		}
	}
	if len(releasing) > 0 {
		if sn, err = mutateSender(ctx, s, acct, app, id, func(sn *Sender) bool {
			changed := false
			for _, c := range releasing {
				if slices.Contains(sn.Releasing, c) {
					sn.Releasing = without(sn.Releasing, c)
					changed = true
				}
			}
			return changed
		}); err != nil {
			return nil, err
		}
	}
	if len(sn.Reserving) == 0 {
		return sn, nil
	}
	out, err := finishReservations(ctx, s, acct, app, id, slices.Clone(sn.Reserving))
	// Recovery's job is done when nothing is pending: losing an address to
	// another sender, or finding it finished by a concurrent call, is the
	// outcome, not a failure.
	if errors.Is(err, errAddressClaimMismatch) || errors.Is(err, errAddressConcurrent) {
		return out, nil
	}
	return out, err
}

// claimUnserializedGrantAddresses grants a batch to an existing sender:
// read-only refusals first, then the writes.
func claimUnserializedGrantAddresses(ctx context.Context, s release.Store, acct, app, id string, canonical []string) (*Sender, error) {
	sn, _, err := getInstanceSender(ctx, s, acct, app, id)
	if err != nil {
		return nil, err
	}
	if sn == nil {
		return nil, ErrNoSuchSender
	}
	if err := preflightGrants(ctx, s, acct, app, id, canonical); err != nil {
		return nil, err
	}
	return grantPreflighted(ctx, s, acct, app, id, canonical)
}

// claimUnserializedRevokeAddress revokes one canonical address: into
// Releasing, its own key deleted, out of Releasing. Revoking an address the
// sender does not hold is success.
func claimUnserializedRevokeAddress(ctx context.Context, s release.Store, acct, app, id, c string) (*Sender, error) {
	sn, err := mutateSender(ctx, s, acct, app, id, func(sn *Sender) bool {
		if sn.Grant == nil || !slices.Contains(sn.Grant.Addresses, c) {
			return false
		}
		sn.Grant.Addresses = without(sn.Grant.Addresses, c)
		if !slices.Contains(sn.Releasing, c) {
			sn.Releasing = append(sn.Releasing, c)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if !slices.Contains(sn.Releasing, c) {
		return sn, nil
	}
	if err := deleteOwnAddressClaim(ctx, s, acct, app, id, c); err != nil {
		return nil, err
	}
	return mutateSender(ctx, s, acct, app, id, func(sn *Sender) bool {
		if !slices.Contains(sn.Releasing, c) {
			return false
		}
		sn.Releasing = without(sn.Releasing, c)
		return true
	})
}

// addressesUseDomain counts this app's instance senders' grants,
// reservations and releases on domain, from a strict inventory.
func addressesUseDomain(ctx context.Context, s release.Store, acct, app, domain string) (int, error) {
	all, err := ListSendersStrict(ctx, s, acct, app)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, sn := range InstanceSenders(all) {
		var lists [][]string
		if sn.Grant != nil {
			lists = append(lists, sn.Grant.Addresses)
		}
		lists = append(lists, sn.Reserving, sn.Releasing)
		for _, l := range lists {
			for _, c := range l {
				if addressDomain(c) == domain {
					n++
				}
			}
		}
	}
	return n, nil
}

// refuseDomainShareWhileAddressesUse is EnsureDomain's read-only gate: app
// may not join a domain another app's instance addresses depend on, since
// that would make the domain shared under them (decision 6).
func refuseDomainShareWhileAddressesUse(ctx context.Context, s release.Store, acct, app, domain string) error {
	rec, _, err := GetDomain(ctx, s, acct, domain)
	if err != nil || rec == nil || slices.Contains(rec.Apps, app) {
		return err
	}
	if rec.AddressApp != "" && rec.AddressApp != app {
		n, err := addressesUseDomain(ctx, s, acct, rec.AddressApp, domain)
		if err != nil {
			return err
		}
		return &AddressesInUseError{Domain: domain, Count: n}
	}
	for _, other := range rec.Apps {
		n, err := addressesUseDomain(ctx, s, acct, other, domain)
		if err != nil {
			return err
		}
		if n > 0 {
			return &AddressesInUseError{Domain: domain, Count: n}
		}
	}
	return nil
}

// refuseDomainRemoveWhileAddressesUse is RemoveDomain's read-only gate.
func refuseDomainRemoveWhileAddressesUse(ctx context.Context, s release.Store, acct, app, domain string) error {
	n, err := addressesUseDomain(ctx, s, acct, app, domain)
	if err != nil {
		return err
	}
	if n > 0 {
		return &AddressesInUseError{Domain: domain, Count: n}
	}
	return nil
}

// RecoverAddresses finishes any pending grant or release of one instance
// sender, as its own admitted call.
func RecoverAddresses(ctx context.Context, s release.Store, acct, app, id string) (*Sender, error) {
	defer lockMailApp(acct, app)()
	return recoverAddressesAdmitted(ctx, s, acct, app, id)
}

// recoverAddressesAdmitted is RecoverAddresses for a caller already holding
// the app lock.
func recoverAddressesAdmitted(ctx context.Context, s release.Store, acct, app, id string) (*Sender, error) {
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedRecoverAddresses(ctx, s, acct, app, id)
	}
	var out *Sender
	err := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			var err error
			out, err = claimUnserializedRecoverAddresses(ctx, s, acct, app, id)
			return err
		})
	})
	return out, err
}

// GrantAddress grants one address to an existing instance sender. The
// address is canonicalised first; recovery runs as its own admitted call;
// every refusal is decided before the grant call's first write.
func GrantAddress(ctx context.Context, s release.Store, acct, app, id, address string, _ time.Time) (*Sender, error) {
	c, err := mailwire.CanonicalAddress(address)
	if err != nil {
		return nil, err
	}
	defer lockMailApp(acct, app)()
	if _, err := recoverAddressesAdmitted(ctx, s, acct, app, id); err != nil {
		return nil, err
	}
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedGrantAddresses(ctx, s, acct, app, id, []string{c})
	}
	var out *Sender
	err = WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			var err error
			out, err = claimUnserializedGrantAddresses(ctx, s, acct, app, id, []string{c})
			return err
		})
	})
	return out, err
}

// RevokeAddress revokes one address from an instance sender. Allowed while
// the sender is being removed.
func RevokeAddress(ctx context.Context, s release.Store, acct, app, id, address string, _ time.Time) (*Sender, error) {
	c, err := mailwire.CanonicalAddress(address)
	if err != nil {
		return nil, err
	}
	defer lockMailApp(acct, app)()
	if _, err := recoverAddressesAdmitted(ctx, s, acct, app, id); err != nil {
		return nil, err
	}
	revoke := func(ctx context.Context) (*Sender, error) {
		sn, err := claimUnserializedRevokeAddress(ctx, s, acct, app, id, c)
		if err != nil {
			return sn, err
		}
		return sn, unpinDomainIfUnused(ctx, s, acct, app, addressDomain(c))
	}
	if _, enabled := s.(ClaimMailStore); !enabled {
		return revoke(ctx)
	}
	var out *Sender
	err = WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			var err error
			out, err = revoke(ctx)
			return err
		})
	})
	return out, err
}

// IsAddressConcurrent reports a grant that a concurrent call finished or
// revoked first (only without the app lock, which the exported functions
// hold; kept for callers that map every outcome).
func IsAddressConcurrent(err error) bool { return errors.Is(err, errAddressConcurrent) }

// RefusalSubject is the subject a refusal of this package names first
// ("<address or domain>: <reason>"), for a door's message; "" when it
// names none.
func RefusalSubject(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if i := strings.Index(msg, ": "); i > 0 && !strings.HasPrefix(msg, "mail:") {
		return msg[:i]
	}
	return ""
}
