package host

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
)

var errDepartureIdentity = errors.New("ha_departure_identity_unbound")

type departureIdentityRefusal struct {
	Expected, Revision string
	EdgesETag          string
	Unbound            bool
	Raw                []byte
	Err                error
	Next               time.Time
	Attempts           int
}

type departureIdentities struct {
	replacementMu sync.Mutex
	replacing     map[string]chan struct{}
	refusals      map[string]departureIdentityRefusal
	Registry      *registry.Registry
	Store         release.Store
	OpenStore     func(context.Context) (release.Store, error)
	storeMu       sync.Mutex
	opening       chan struct{}
	Verifier      boxid.Verifier
	Fixed         map[string]string
	Region        string
	Now           func() time.Time
}

func (r *departureIdentities) store(ctx context.Context) (release.Store, error) {
	for {
		r.storeMu.Lock()
		if r.Store != nil {
			s := r.Store
			r.storeMu.Unlock()
			return s, nil
		}
		if wait := r.opening; wait != nil {
			r.storeMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-wait:
				continue
			}
		}
		if r.OpenStore == nil {
			r.storeMu.Unlock()
			return nil, errDepartureIdentity
		}
		r.opening = make(chan struct{})
		r.storeMu.Unlock()
		s, err := r.OpenStore(ctx)
		if err == nil && s == nil {
			err = errDepartureIdentity
		}
		r.storeMu.Lock()
		if err == nil {
			r.Store = s
		}
		close(r.opening)
		r.opening = nil
		r.storeMu.Unlock()
		return s, err
	}

}

func (r *departureIdentities) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
func (r *departureIdentities) verify(ctx context.Context, ref string, raw []byte) (registry.HABoxIdentity, error) {
	if len(raw) > 64*1024 {
		return registry.HABoxIdentity{}, errDepartureIdentity
	}
	ev, err := r.Verifier.Enroll(raw, boxid.Expect{Box: ref, AWSRegion: r.Region})
	if err != nil {
		return registry.HABoxIdentity{}, err
	}
	old, known, err := r.Registry.HAIdentity(ctx, ref, "")
	if err != nil {
		return old, err
	}
	expected := r.Fixed[ref]
	if expected == "" && known {
		expected = old.IID
	}
	if strings.HasPrefix(ref, "g-") && len(ref) == 22 {
		if ref != groupReferenceOf(ev.Cloud.Account, ev.Cloud.InstanceID) {
			return old, errDepartureIdentity
		}
		expected = ev.Cloud.InstanceID
	}
	if expected == "" || expected != ev.Cloud.InstanceID {
		return old, errDepartureIdentity
	}
	if known && old.Digest != ev.RecordSHA256 {
		if old.IID == ev.Cloud.InstanceID {
			return old, errDepartureIdentity
		}
		if _, exists, e := r.Registry.HAIdentity(ctx, "", ev.Cloud.InstanceID); e != nil || exists {
			return old, errors.Join(e, errDepartureIdentity)
		}
	}
	b := registry.HABoxIdentity{Ref: ref, IID: ev.Cloud.InstanceID, Account: ev.Cloud.Account, Region: ev.Cloud.Region, Digest: ev.RecordSHA256, Raw: raw}
	if known && old.Digest == b.Digest {
		b.Observation = old.Observation
	}
	if err = r.Registry.SaveHAIdentity(ctx, b); err != nil {
		return b, err
	}
	return b, nil
}
func (r *departureIdentities) Resolve(ctx context.Context, ref, iid string) (hadeparture.BoxObservation, bool, error) {
	b, ok, err := r.Registry.HAIdentity(ctx, ref, iid)
	if err != nil || !ok {
		return hadeparture.BoxObservation{}, false, err
	}
	ev, err := r.Verifier.Enroll(b.Raw, boxid.Expect{Box: b.Ref, AWSRegion: b.Region, TofuInstanceID: b.IID})
	if err != nil || ev.RecordSHA256 != b.Digest {
		return hadeparture.BoxObservation{}, false, errDepartureIdentity
	}
	o := b.Observation
	o.Box.Ref = b.Ref
	o.Box.InstanceID = b.IID
	o.Box.Account = b.Account
	o.Box.RecordSHA256 = b.Digest
	if o.Box.Scope.CloudRegion != "" && o.Box.Scope.CloudRegion != b.Region {
		return hadeparture.BoxObservation{}, false, errDepartureIdentity
	}
	return o, true, nil
}
func (r *departureIdentities) Observe(ctx context.Context, o hadeparture.BoxObservation) (hadeparture.BoxObservation, error) {
	if !o.Known || o.PlacementNull || o.Box.Scope.CloudRegion != r.Region || o.Box.Scope.DataBucket == "" || o.Box.Scope.SecretsKeyFP == "" || !boxid.ValidBox(o.Box.Ref) || o.EdgesKey != "control/edges/"+o.Box.Ref+".json" || o.EdgesETag == "" {
		return o, errDepartureIdentity
	}
	b, ok, err := r.Registry.HAIdentity(ctx, o.Box.Ref, "")
	if err != nil {
		return o, err
	}
	if ok && r.Fixed[o.Box.Ref] != "" && r.Fixed[o.Box.Ref] != b.IID {
		if replacement, _, e := r.loadReplacement(ctx, o.Box.Ref); e == nil {
			b = replacement
		} else {
			stored, _, err := r.Resolve(ctx, b.Ref, b.IID)
			return stored, err
		}
	} else if !ok {
		b, _, err = r.loadIdentity(ctx, o.Box.Ref, o.EdgesETag)
		if err != nil {
			return o, err
		}
	} else {
		r.replacementMu.Lock()
		delete(r.refusals, o.Box.Ref)
		r.replacementMu.Unlock()
	}
	ev, err := r.Verifier.Enroll(b.Raw, boxid.Expect{Box: b.Ref, AWSRegion: o.Box.Scope.CloudRegion, TofuInstanceID: b.IID})
	if err != nil || ev.RecordSHA256 != b.Digest {
		return o, errDepartureIdentity
	}
	o.Box.InstanceID = b.IID
	o.Box.Account = b.Account
	o.Box.RecordSHA256 = b.Digest
	b.Observation = o
	return o, r.Registry.SaveHAIdentity(ctx, b)
}

// Proof permits live confirmation only after clean not-found reads for the
// pair, the ref and the iid. Any read/context/decode/verification error, a
// binding under either identifier, unknown/placement-null/other-region
// observation, or a missing second read fails closed.
func (r *departureIdentities) Proof(ctx context.Context, ref, iid string) (termfence.ProofIdentity, error) {
	if ref == "" || iid == "" {
		return termfence.ProofIdentity{}, errDepartureIdentity
	}
	o, ok, err := r.Resolve(ctx, ref, iid)
	if err != nil {
		return termfence.ProofIdentity{}, err
	}
	if !ok {
		for _, key := range [][2]string{{ref, ""}, {"", iid}} {
			if _, found, err := r.Registry.HAIdentity(ctx, key[0], key[1]); err != nil || found {
				return termfence.ProofIdentity{}, errors.Join(errDepartureIdentity, err)
			}
		}
		return termfence.ProofIdentity{}, termfence.ErrProofUnbound
	}
	if !o.Known || o.PlacementNull || o.Box.Scope.CloudRegion != r.Region {
		return termfence.ProofIdentity{}, errDepartureIdentity
	}
	b, ok, err := r.Registry.HAIdentity(ctx, ref, iid)
	if err != nil || !ok {
		return termfence.ProofIdentity{}, errDepartureIdentity
	}
	return termfence.VerifyProofIdentity(r.Verifier, b.Raw, boxid.Expect{Box: ref, AWSRegion: r.Region, TofuInstanceID: iid}, o.Box.Scope.DataBucket)
}
func (r *departureIdentities) Walk(ctx context.Context) (bool, time.Time, error) {
	w, err := r.Registry.LoadHAIdentityWalk(ctx)
	if err != nil {
		return false, time.Time{}, err
	}
	if w.StartedAt.IsZero() {
		w.StartedAt = r.now()
	}
	store, err := r.store(ctx)
	if err != nil {
		return false, w.StartedAt, err
	}
	l, ok := store.(release.PageLister)
	if !ok {
		return false, w.StartedAt, errDepartureIdentity
	}
	if len(w.Keys) == 0 {
		keys, e := l.ListPage(ctx, boxid.Prefix, w.Cursor, 1000)
		if e != nil {
			return false, w.StartedAt, e
		}
		if len(keys) > 1000 {
			return false, w.StartedAt, errDepartureIdentity
		}
		w.Keys = keys
		w.Offset = 0
	}
	gets := 0
	for w.Offset < len(w.Keys) && gets < 32 {
		key := w.Keys[w.Offset]
		w.Offset++
		if key <= w.Cursor || !strings.HasPrefix(key, boxid.Prefix) || !strings.HasSuffix(key, ".json") {
			w.Blocked = append(w.Blocked, "ref:"+strings.TrimSuffix(strings.TrimPrefix(key, boxid.Prefix), ".json"))
			continue
		}
		ref := strings.TrimSuffix(strings.TrimPrefix(key, boxid.Prefix), ".json")
		if !boxid.ValidBox(ref) {
			w.Blocked = append(w.Blocked, "ref:"+strings.TrimSuffix(strings.TrimPrefix(key, boxid.Prefix), ".json"))
			continue
		}
		current, known, e := r.Resolve(ctx, ref, "")
		if e != nil {
			w.Blocked = append(w.Blocked, "ref:"+strings.TrimSuffix(strings.TrimPrefix(key, boxid.Prefix), ".json"))
			continue
		}
		if known && (r.Fixed[ref] == "" || r.Fixed[ref] == current.Box.InstanceID) {
			continue
		}
		gets++
		_, raw, e := r.loadReplacement(ctx, ref)
		if e != nil {
			w.Blocked = append(w.Blocked, "ref:"+ref)
			var rec boxid.Record
			var doc struct {
				IID string `json:"instanceId"`
			}
			candidate := false
			if len(raw) <= 64*1024 && json.Unmarshal(raw, &rec) == nil {
				data, _ := base64.StdEncoding.DecodeString(rec.IdentityDocument)
				if json.Unmarshal(data, &doc) == nil && len(doc.IID) >= 10 && len(doc.IID) <= 19 {
					w.Blocked = append(w.Blocked, "iid:"+doc.IID)
					candidate = true
				}
			}
			if !candidate && r.Fixed[ref] == "" && !(strings.HasPrefix(ref, "g-") && len(ref) == 22) {
				w.Blocked = append(w.Blocked, "unbound:"+ref)
			}
		}
	}
	pageDone := w.Offset == len(w.Keys)
	finished := pageDone && len(w.Keys) < 1000
	complete := finished && !w.Failed
	at := w.StartedAt
	if finished {
		w = registry.HAIdentityWalk{LastBlocked: w.Blocked}
	} else if pageDone {
		w.Cursor = w.Keys[len(w.Keys)-1]
		w.Keys = nil
		w.Offset = 0
	}
	if err = r.Registry.SaveHAIdentityWalk(ctx, w); err != nil {
		return false, at, err
	}
	return complete, at, nil
}

func (r *departureIdentities) walkBlocks(blocked []string, iid string) bool {
	for _, b := range blocked {
		if strings.HasPrefix(b, "unbound:") {
			return true
		}
		if b == "iid:"+iid || b == "ref:"+groupReferenceOf(r.Verifier.Account, iid) {
			return true
		}
		if ref, ok := strings.CutPrefix(b, "ref:"); ok && r.Fixed[ref] == iid {
			return true
		}
	}
	return false
}

func (r *departureIdentities) loadReplacement(ctx context.Context, ref string) (registry.HABoxIdentity, []byte, error) {
	return r.loadIdentity(ctx, ref, "")
}

func (r *departureIdentities) loadIdentity(ctx context.Context, ref, edgesETag string) (registry.HABoxIdentity, []byte, error) {
	for {
		r.replacementMu.Lock()
		if wait := r.replacing[ref]; wait != nil {
			r.replacementMu.Unlock()
			select {
			case <-ctx.Done():
				return registry.HABoxIdentity{}, nil, ctx.Err()
			case <-wait:
				continue
			}
		}
		if r.replacing == nil {
			r.replacing = map[string]chan struct{}{}
		}
		r.replacing[ref] = make(chan struct{})
		r.replacementMu.Unlock()
		break
	}
	defer func() {
		r.replacementMu.Lock()
		close(r.replacing[ref])
		delete(r.replacing, ref)
		r.replacementMu.Unlock()
	}()
	b, known, err := r.Registry.HAIdentity(ctx, ref, "")
	if err != nil {
		return b, nil, err
	}
	expected := r.Fixed[ref]
	r.replacementMu.Lock()
	if known && (expected == "" || expected == b.IID) {
		delete(r.refusals, ref)
		r.replacementMu.Unlock()
		return b, b.Raw, nil
	}
	previous := r.refusals[ref]
	r.replacementMu.Unlock()
	if previous.Expected == expected && (edgesETag == "" || previous.EdgesETag == edgesETag) && r.now().Before(previous.Next) {
		return b, previous.Raw, previous.Err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	store, err := r.store(ctx)
	var raw []byte
	revision := previous.Revision
	if err == nil {
		raw, revision, err = store.Get(ctx, boxid.Key(ref))
		if err == nil {
			if revision == "" {
				revision = fmt.Sprintf("%x", sha256.Sum256(raw))
			}
			var replacement registry.HABoxIdentity
			replacement, err = r.verify(ctx, ref, raw)
			if err == nil {
				r.replacementMu.Lock()
				delete(r.refusals, ref)
				r.replacementMu.Unlock()
				return replacement, raw, nil
			}
		} else {
			revision = previous.Revision
		}
	}
	if previous.Expected != expected || (known && previous.Revision != revision) || (edgesETag != "" && previous.EdgesETag != edgesETag) {
		previous.Attempts = 0
	}
	waits := [...]time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second}
	if len(raw) > 64*1024 {
		raw = nil
	}
	r.replacementMu.Lock()
	if r.refusals == nil {
		r.refusals = map[string]departureIdentityRefusal{}
	}
	if edgesETag == "" {
		edgesETag = previous.EdgesETag
	}
	r.refusals[ref] = departureIdentityRefusal{Unbound: !known, EdgesETag: edgesETag, Expected: expected, Revision: revision, Raw: raw, Err: err, Next: r.now().Add(waits[previous.Attempts]), Attempts: min(previous.Attempts+1, len(waits)-1)}
	r.replacementMu.Unlock()
	return b, raw, err
}

func (r *departureIdentities) pendingReplacement() (ref, iid string, count int) {
	r.replacementMu.Lock()
	defer r.replacementMu.Unlock()
	refs := make([]string, 0, len(r.refusals))
	for key, refusal := range r.refusals {
		if !refusal.Unbound && r.Fixed[key] == refusal.Expected {
			refs = append(refs, key)
		}
	}
	if len(refs) == 0 {
		return "", "", 0
	}
	slices.Sort(refs)
	ref = refs[0]
	return ref, r.refusals[ref].Expected, len(refs)
}
