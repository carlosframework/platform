package hostfiles

import (
	"context"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/release"
)

// Sealed platform items (durability spec §5.4, plan 3a choices 2 to 4).
// An instance's secrets (<host>.env, instance.key, report.token) never go
// to the bucket as plain bytes: each goes as a platform item whose object
// is an appconfig v2 envelope, bound to the instance's account and app and
// sealed to the box's own CARLOS_SECRETS_KEY, with a keyed digest of the
// plaintext beside it in the manifest.

// SealedEnvItem is the sealed env file among the manifest's platform
// items. The trio's are "instance.key.sealed" and "report.token.sealed".
// pubclass's item names are these three; a test pins them equal.
const SealedEnvItem = "env.sealed"

// CutoverItem is the platform item "sealed.cutover" (plaintext, non-secret:
// {"v":1}). StageSealed stages it when absent, so the first sealed commit
// carries it, and no code of 3a's release deletes it. An older publisher
// keeps it: Commit writes back every Platform item it decoded and stages a
// delete only for the EnvItem.
const CutoverItem = "sealed.cutover"

// sealedV2 is Entry.Sealed for an item whose object is an appconfig v2
// envelope.
const sealedV2 = "v2"

// macInfo is the HKDF info of the digest key: apart from every other use
// of the sealing key.
const macInfo = "carlos/hostfiles/sealed-mac/v1"

var cutoverBody = []byte(`{"v":1}`)

// ItemSealer seals and opens one host's sealed items. Named apart from
// appconfig.Sealer, which the module's sealing guard reserves for sealKeyFor.
//
// Its key is the box's own CARLOS_SECRETS_KEY: the deployment key on a
// platform box, the fleet's on a fleet box, exactly what sealKeyFor picks
// for every app the box can render (plan 3a choice 2). So every holder of
// the key may already hold the secret (§5.4).
type ItemSealer struct {
	pub     *ecdh.PublicKey
	priv    *ecdh.PrivateKey
	binding appconfig.Binding
	host    string
	macKey  []byte
}

// NewItemSealer is a sealer for host's items, bound to b, under priv.
func NewItemSealer(priv *ecdh.PrivateKey, b appconfig.Binding, host string) (*ItemSealer, error) {
	if priv == nil {
		return nil, errors.New("hostfiles: item sealer: no key")
	}
	if !release.ValidAccount(b.Account) || !release.ValidApp(b.App) {
		return nil, fmt.Errorf("hostfiles: item sealer: invalid account/app %q/%q", b.Account, b.App)
	}
	if !controlname.ValidHostShape(host) {
		return nil, fmt.Errorf("hostfiles: item sealer: invalid host %q", host)
	}
	key, err := hkdf.Key(sha256.New, priv.Bytes(), nil, macInfo, sha256.Size)
	if err != nil {
		return nil, fmt.Errorf("hostfiles: item sealer: %w", err)
	}
	return &ItemSealer{pub: priv.PublicKey(), priv: priv, binding: b, host: host, macKey: key}, nil
}

// usable reports whether s came from NewItemSealer: the zero ItemSealer
// holds no key, seals nothing and acknowledges nothing.
func (s *ItemSealer) usable() bool { return s != nil && s.priv != nil }

// MAC is hex HMAC-SHA256 under HKDF(priv bytes, info
// "carlos/hostfiles/sealed-mac/v1") over length-prefixed account, app,
// host and item, then plain. Only holders of the key can compute it: the
// same set that can open the envelope. Randomized sealing makes the
// envelope's own hash useless for "unchanged"; this is what tells it.
func (s *ItemSealer) MAC(item string, plain []byte) string {
	h := hmac.New(sha256.New, s.macKey)
	for _, f := range []string{s.binding.Account, s.binding.App, s.host, item} {
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(f))))
		h.Write([]byte(f))
	}
	h.Write(plain)
	return hex.EncodeToString(h.Sum(nil))
}

// seal is the escrow's one sealing funnel: the only caller of
// appconfig.SealBound outside appconfig and the CLI (sealkey_guard_test.go row).
func (s *ItemSealer) seal(plain []byte) ([]byte, error) {
	env, err := appconfig.SealBound(s.pub, s.binding, plain)
	if err != nil {
		return nil, err
	}
	return []byte(env), nil
}

// sealedMatches reports whether e is a sealed item whose plaintext digest
// is mac.
func sealedMatches(e Entry, mac string) bool {
	return !e.Deleted && e.Skipped == "" && e.Sealed == sealedV2 &&
		hmac.Equal([]byte(e.PlainMAC), []byte(mac))
}

// StageSealed seals plain and stages it as r.Item(); a no-op when the
// item's PlainMAC already matches. It also stages CutoverItem when the
// manifest lacks it (Task 5). Only a classifier verdict can be passed.
//
// r must be one of s's host's own sealed paths: a verdict for another host
// is refused. The cutover marker is staged after the item, so a manifest
// gains it only beside a sealed item, and it is staged whenever it is
// missing, the item unchanged or not.
func (p *Publisher) StageSealed(ctx context.Context, r pubclass.SealedRel, plain []byte, s *ItemSealer) error {
	if !s.usable() {
		return errors.New("hostfiles: stage sealed: no sealer")
	}
	if want, ok := pubclass.SealedPath(pubclass.Nested, s.host, r.Rel()); !ok || want != r {
		return fmt.Errorf("hostfiles: stage sealed: %q is not a sealed path of %s", r.Rel(), s.host)
	}
	item := r.Item()
	mac := s.MAC(item, plain)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return p.stale
	}
	if cur, ok := p.man.Platform[item]; !ok || !sealedMatches(cur, mac) {
		env, err := s.seal(plain)
		if err != nil {
			return fmt.Errorf("hostfiles: seal %s: %w", item, err)
		}
		if len(env) > MaxFileBytes {
			return fmt.Errorf("hostfiles: seal %s: the envelope is %d bytes, over the %d-byte limit", item, len(env), MaxFileBytes)
		}
		e, err := p.put(ctx, env, 0o600, false)
		if err != nil {
			return err
		}
		e.Sealed, e.PlainMAC = sealedV2, mac
		p.man.Platform[item], p.dirty = e, true
	}
	if _, ok := p.man.Platform[CutoverItem]; !ok {
		e, err := p.put(ctx, cutoverBody, 0o600, false)
		if err != nil {
			return err
		}
		p.man.Platform[CutoverItem], p.dirty = e, true
	}
	return nil
}

// AbsentSuffix names, after a sealed item, the platform item that records
// that the item's file was absent when its publisher last looked (#511
// drill 1, R21b): "instance.key.sealed.absent". Its object is the plaintext
// absentBody, never a secret.
const AbsentSuffix = ".absent"

var absentBody = []byte(`{"v":1}`)

// SealedAbsentItem is r's absence marker (AbsentSuffix).
func SealedAbsentItem(r pubclass.SealedRel) string { return r.Item() + AbsentSuffix }

// StageSealedAbsent records that r's file is absent: it stages r's absence
// marker unless the manifest already holds it or holds r's item, which
// wins over a marker. The env item is never recorded absent. A marker is
// removed with StagePlatformDelete when its item is published.
func (p *Publisher) StageSealedAbsent(ctx context.Context, r pubclass.SealedRel) error {
	item := r.Item()
	if item == "" || item == SealedEnvItem {
		return fmt.Errorf("hostfiles: stage sealed absent: %q cannot be recorded absent", item)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return p.stale
	}
	if _, ok := p.man.Platform[item]; ok {
		return nil
	}
	if _, ok := p.man.Platform[item+AbsentSuffix]; ok {
		return nil
	}
	e, err := p.put(ctx, absentBody, 0o600, false)
	if err != nil {
		return err
	}
	p.man.Platform[item+AbsentSuffix], p.dirty = e, true
	return nil
}

// SealedOpenError distinguishes a verified object's envelope that cannot
// open under the supplied key and binding from a failed storage read.
// Callers may persist a key conflict without making transient GET errors
// require operator intervention.
type SealedOpenError struct{ Err error }

func (e *SealedOpenError) Error() string { return e.Err.Error() }
func (e *SealedOpenError) Unwrap() error { return e.Err }

// ReadSealed returns a sealed item's plaintext: the object fetched and
// verified as ReadPlatform does, opened as a v2 envelope under s's key and
// binding, and its digest checked against the entry's PlainMAC, which
// names the host and the item. A name the manifest does not hold is
// os.ErrNotExist; an entry not marked sealed, a v1 envelope (it would open
// under any binding), another key, binding, host or item is refused.
// prefix and origins are as for ReadPlatform.
func ReadSealed(ctx context.Context, st release.Store, prefix string, m Manifest, item string, origins []string, s *ItemSealer) ([]byte, error) {
	if !s.usable() {
		return nil, errors.New("hostfiles: read sealed: no sealer")
	}
	if err := checkPrefix(prefix); err != nil {
		return nil, err
	}
	origins, err := admitted(prefix, origins)
	if err != nil {
		return nil, err
	}
	e, ok := m.Platform[item]
	if !ok {
		return nil, fmt.Errorf("hostfiles: sealed item %q: %w", item, os.ErrNotExist)
	}
	if e.Sealed != sealedV2 {
		return nil, fmt.Errorf("hostfiles: platform item %q is not sealed (sealed %q)", item, e.Sealed)
	}
	body, err := fetch(ctx, st, e, origins)
	if err != nil {
		return nil, fmt.Errorf("hostfiles: sealed item %q: %w", item, err)
	}
	if !appconfig.EnvelopeBound(string(body)) {
		return nil, fmt.Errorf("hostfiles: sealed item %q is not a v2 envelope", item)
	}
	plain, err := appconfig.Open(s.priv, s.binding, string(body))
	if err != nil {
		return nil, &SealedOpenError{Err: fmt.Errorf("hostfiles: sealed item %q: %w", item, err)}
	}
	if !hmac.Equal([]byte(s.MAC(item, plain)), []byte(e.PlainMAC)) {
		return nil, fmt.Errorf("hostfiles: sealed item %q: its digest is not this host's and item's", item)
	}
	return plain, nil
}

// SealedAcknowledged: m holds item, live, sealed, with PlainMAC == s.MAC(item, plain). No read.
func SealedAcknowledged(m Manifest, item string, plain []byte, s *ItemSealer) bool {
	if !s.usable() {
		return false
	}
	e, ok := m.Platform[item]
	return ok && sealedMatches(e, s.MAC(item, plain))
}

// DropRawSecrets stages, in the manifest only, the end of raw secret
// items an older publisher wrote: the EnvItem platform item is dropped and
// each named live Entry is tombstoned. No object is read or deleted.
//
// Every path is checked before anything changes. A path the manifest does
// not hold, or holds as a tombstone already, is left as it is, so a drop
// with nothing to drop stages nothing.
func (p *Publisher) DropRawSecrets(paths []string) error {
	clean := make([]string, 0, len(paths))
	for _, path := range paths {
		c, err := CleanPath(path)
		if err != nil {
			return err
		}
		if err := withinTreeCap(c); err != nil {
			return err
		}
		clean = append(clean, c)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return p.stale
	}
	if _, ok := p.man.Platform[EnvItem]; ok {
		p.next++
		delete(p.man.Platform, EnvItem)
		p.dirty = true
	}
	for _, c := range clean {
		if cur, ok := p.man.Entries[c]; !ok || cur.Deleted {
			continue
		}
		p.next++
		p.man.Entries[c], p.dirty = Entry{Seq: p.next, Deleted: true}, true
	}
	return nil
}
