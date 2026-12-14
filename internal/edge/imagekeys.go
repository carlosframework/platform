package edge

import (
	"crypto/sha256"
	"encoding/hex"
	"log"
	"sync"

	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The home's side of a signed image request (edge image resize spec §4, §5):
// which keys a route's row carries, and whether a request is allowed.

// ImageKeyOpener opens a sealed image key bound to (account, app), answering
// the key value ("<kid>.<base64url key>"). internal/host's is
// appconfig.OpenKeys with the box's own secrets keys. It must not depend on
// anything but its arguments and keys fixed for the process's life: the cache
// keeps a refusal as it keeps a key. It is never nil: a box that cannot build
// one does not arm image resizing.
type ImageKeyOpener func(account, app, sealed string) ([]byte, error)

// imageKeyCache holds the image keys this box has opened, each under the
// exact envelope it came from and the route owner it was opened for. A
// request only ever gets keys its route's row holds at that moment, so a key
// that leaves the row stops verifying with it, whatever is still held here;
// retain only bounds what is held. Safe for concurrent use.
type imageKeyCache struct {
	open ImageKeyOpener

	mu   sync.Mutex
	byID map[string]openedImageKey
}

// openedImageKey is one envelope's outcome: the key, or ok false for an
// envelope that did not open to the key its entry names. The outcome cannot
// change while the process runs, so a bad envelope is opened and logged once.
type openedImageKey struct {
	key imageurl.Key
	ok  bool
}

func newImageKeyCache(open ImageKeyOpener) *imageKeyCache {
	return &imageKeyCache{open: open, byID: map[string]openedImageKey{}}
}

// imageKeyID is the cache identity (spec §5): the owner, the kid and the
// envelope. The account and app are separated from the rest by "|", which is
// in no sqid, app name, kid or hex digest.
func imageKeyID(account, app string, k provision.ImageKey) string {
	sum := sha256.Sum256([]byte(k.Sealed))
	return account + "|" + app + "|" + k.Kid + "|" + hex.EncodeToString(sum[:])
}

// routeImageKeys is the row's key entries and the owner they are bound to.
// A row with no app, or whose column does not decode, has none: a signed
// request is then refused, never allowed.
func routeImageKeys(rt registry.Route) (account, app string, entries []provision.ImageKey) {
	if rt.ImageKeys == "" || rt.App == "" {
		return "", "", nil
	}
	entries, err := provision.DecodeImageKeys(rt.ImageKeys)
	if err != nil {
		return "", "", nil
	}
	return release.RouteAccount(rt), rt.App, entries
}

// keys answers the keys rt's row holds, current first, opening any envelope
// it has not seen. An envelope that does not open, or opens to a key with
// another kid, is left out and logged once. The opener runs under the lock,
// so concurrent requests for a new envelope open it once. The answer shares
// the cache's secrets: read them, never change them.
func (c *imageKeyCache) keys(rt registry.Route) []imageurl.Key {
	account, app, entries := routeImageKeys(rt)
	if len(entries) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []imageurl.Key
	for _, e := range entries {
		id := imageKeyID(account, app, e)
		o, seen := c.byID[id]
		if !seen {
			o = c.openEntry(account, app, e)
			c.byID[id] = o
		}
		if o.ok {
			out = append(out, o.key)
		}
	}
	return out
}

// openEntry opens one entry and checks it is the key the entry names. The
// log lines carry the kid and the opener's error, never the opened value.
func (c *imageKeyCache) openEntry(account, app string, e provision.ImageKey) openedImageKey {
	plain, err := c.open(account, app, e.Sealed)
	if err != nil {
		log.Printf("edge: image key %s of %s/%s does not open on this box: %v; URLs signed with it are refused here", e.Kid, account, app, err)
		return openedImageKey{}
	}
	key, err := imageurl.ParseKeyValue(string(plain)) // its errors never quote the value
	if err != nil {
		log.Printf("edge: image key %s of %s/%s: %v; URLs signed with it are refused here", e.Kid, account, app, err)
		return openedImageKey{}
	}
	if key.Kid != e.Kid {
		log.Printf("edge: image key %s of %s/%s holds another key; URLs signed with it are refused here", e.Kid, account, app)
		return openedImageKey{}
	}
	return openedImageKey{key: key, ok: true}
}

// liveImageKeyIDs is retain's argument: the identity of every envelope a row
// in routes holds.
func liveImageKeyIDs(routes []registry.Route) map[string]bool {
	live := map[string]bool{}
	for _, rt := range routes {
		account, app, entries := routeImageKeys(rt)
		for _, e := range entries {
			live[imageKeyID(account, app, e)] = true
		}
	}
	return live
}

// retain drops every envelope whose identity is not in live. One dropped
// while a row still holds it (a row newer than live) is opened again. live
// comes from a routes read that worked: an empty one empties the cache.
func (c *imageKeyCache) retain(live map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.byID {
		if !live[id] {
			delete(c.byID, id)
		}
	}
}

// authoriseImage reports whether a resize request may be served (spec §4,
// §5) and whether it was signed. One that carries s is judged by s alone:
// a signature that does not verify is refused even at the declared sizes.
// One that does not must ask for a declared size. source is the canonical
// source path and rawQuery the source query byte for byte.
func authoriseImage(o imageurl.Options, source, rawQuery string, sizes []int, keys []imageurl.Key) (signed, ok bool) {
	if o.Sig != "" {
		valid := imageurl.Verify(keys, o.WithoutSig(), source, rawQuery, o.Sig)
		return valid, valid
	}
	return false, imageurl.UnsignedAllowed(o, sizes)
}
