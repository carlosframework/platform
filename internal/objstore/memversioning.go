package objstore

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// MemVersion is one version of one key in the fake, oldest first in
// MemBucketVersioning.History.
type MemVersion struct {
	ID           string
	Body         []byte
	DeleteMarker bool
	Modified     time.Time
}

// MemBucketVersioning is the fake's versioning state for one bucket: the
// versioning status, the platform's rule (KeepDays, 0 for none), whether some
// other lifecycle rule is on the bucket, and every key's history.
type MemBucketVersioning struct {
	Status      string
	KeepDays    int
	ForeignRule bool
	History     map[string][]MemVersion
}

// errMemBucketNotEmpty is the fake's BucketNotEmpty: DeleteBucket on a bucket
// still holding versions or delete markers, as S3 refuses it.
var errMemBucketNotEmpty = errors.New("objstore: mem: bucket still holds versions (BucketNotEmpty)")

var _ Versioner = (*MemProvisioner)(nil)

// versioningLocked is bucket's state, made on first use. Caller holds p.mu.
func (p *MemProvisioner) versioningLocked(bucket string) *MemBucketVersioning {
	if p.Versioning == nil {
		p.Versioning = map[string]*MemBucketVersioning{}
	}
	v := p.Versioning[bucket]
	if v == nil {
		v = &MemBucketVersioning{History: map[string][]MemVersion{}}
		p.Versioning[bucket] = v
	}
	return v
}

// nextVersionLocked mints a deterministic version id. Caller holds p.mu.
func (p *MemProvisioner) nextVersionLocked() (string, time.Time) {
	p.nextVersion++
	return fmt.Sprintf("v%04d", p.nextVersion), time.Date(2026, 11, 22, 0, 0, p.nextVersion, 0, time.UTC)
}

// PutObject is an app's PutObject through its own credential: the current
// object changes and, on a versioned bucket, a version is added.
func (p *MemProvisioner) PutObject(bucket, key string, body []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Buckets[bucket] == nil {
		p.Buckets[bucket] = map[string][]byte{}
	}
	p.Buckets[bucket][key] = append([]byte(nil), body...)
	v := p.versioningLocked(bucket)
	p.writeVersionLocked(v, key, MemVersion{Body: append([]byte(nil), body...)})
}

// writeVersionLocked adds ver as key's newest version, as S3 does: with
// versioning Enabled it gets a fresh id and every older version stays; in a
// bucket never versioned, or Suspended, it is the "null" version and
// REPLACES any null version the key already had (the S3 behaviour that
// makes suspension unsafe, store versioning spec decision 3).
func (p *MemProvisioner) writeVersionLocked(v *MemBucketVersioning, key string, ver MemVersion) {
	id, at := p.nextVersionLocked()
	ver.Modified = at
	if v.Status == "Enabled" {
		ver.ID = id
		v.History[key] = append(v.History[key], ver)
		return
	}
	ver.ID = "null"
	h := v.History[key][:0]
	for _, old := range v.History[key] {
		if old.ID != "null" {
			h = append(h, old)
		}
	}
	if v.Status == "" && ver.DeleteMarker {
		v.History[key] = h // an unversioned delete leaves nothing behind
		return
	}
	v.History[key] = append(h, ver)
}

// SetStatus sets bucket's versioning status by hand ("", "Enabled",
// "Suspended"), as an operator's console edit would.
func (p *MemProvisioner) SetStatus(bucket, status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.versioningLocked(bucket).Status = status
}

// DeleteObject is an app's DeleteObject with no version id: the object is
// gone and, on a versioned bucket, a delete marker is added.
func (p *MemProvisioner) DeleteObject(bucket, key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deleteObjectLocked(bucket, key)
}

func (p *MemProvisioner) deleteObjectLocked(bucket, key string) {
	delete(p.Buckets[bucket], key)
	p.writeVersionLocked(p.versioningLocked(bucket), key, MemVersion{DeleteMarker: true})
}

// VersioningOf is a copy of bucket's versioning state.
func (p *MemProvisioner) VersioningOf(bucket string) MemBucketVersioning {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.versioningLocked(bucket)
	out := *v
	out.History = map[string][]MemVersion{}
	for k, h := range v.History {
		out.History[k] = append([]MemVersion(nil), h...)
	}
	return out
}

// SetForeignRule puts (or clears) a lifecycle rule the platform did not
// write on bucket, as an operator's own or browser uploads' would be.
func (p *MemProvisioner) SetForeignRule(bucket string, on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.versioningLocked(bucket).ForeignRule = on
}

func (p *MemProvisioner) EnsureVersioning(ctx context.Context, bucket string, want VersioningWant) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("EnsureVersioning"); err != nil {
		return err
	}
	if !ValidKeepDays(want.KeepDays) {
		return fmt.Errorf("objstore: mem: keep_days %d", want.KeepDays)
	}
	if _, ok := p.Buckets[bucket]; !ok {
		return fmt.Errorf("objstore: mem: no such bucket %q", bucket)
	}
	v := p.versioningLocked(bucket)
	if v.ForeignRule {
		return ErrLifecycleInUse
	}
	v.KeepDays = want.KeepDays
	v.Status = "Enabled"
	return nil
}

func (p *MemProvisioner) ReadVersioning(ctx context.Context, bucket string) (BucketVersioning, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("ReadVersioning"); err != nil {
		return BucketVersioning{}, err
	}
	v := p.versioningLocked(bucket)
	out := BucketVersioning{Status: v.Status, Rule: RuleNone}
	switch {
	case v.ForeignRule:
		out.Rule = RuleForeign
	case v.KeepDays > 0:
		out.Rule, out.KeepDays = RuleOurs, v.KeepDays
	}
	return out, nil
}

func (p *MemProvisioner) ListVersions(ctx context.Context, bucket, key, after string, max int) ([]ObjectVersion, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("ListVersions"); err != nil {
		return nil, "", err
	}
	if max <= 0 || max > MaxListedVersions {
		max = MaxListedVersions
	}
	h := p.versioningLocked(bucket).History[key]
	start := len(h) - 1
	if after != "" {
		start = -1
		for i := range h {
			if h[i].ID == after {
				start = i - 1
			}
		}
	}
	var out []ObjectVersion
	i := start
	for ; i >= 0 && len(out) < max; i-- {
		out = append(out, memObjectVersion(h, i))
	}
	next := ""
	if i >= 0 && len(out) > 0 {
		next = out[len(out)-1].VersionID
	}
	return out, next, nil
}

// memObjectVersion is h[i] as ObjectVersion; the last entry is current.
func memObjectVersion(h []MemVersion, i int) ObjectVersion {
	return ObjectVersion{VersionID: h[i].ID, Current: i == len(h)-1,
		DeleteMarker: h[i].DeleteMarker, Size: int64(len(h[i].Body)), Modified: h[i].Modified}
}

func (p *MemProvisioner) StatVersion(ctx context.Context, bucket, key, versionID string) (ObjectVersion, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("StatVersion"); err != nil {
		return ObjectVersion{}, err
	}
	h := p.versioningLocked(bucket).History[key]
	for i := range h {
		if h[i].ID == versionID {
			return memObjectVersion(h, i), nil
		}
	}
	return ObjectVersion{}, ErrNoSuchVersion
}

func (p *MemProvisioner) RestoreVersion(ctx context.Context, bucket, key, versionID string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("RestoreVersion"); err != nil {
		return "", err
	}
	v := p.versioningLocked(bucket)
	for _, ver := range v.History[key] {
		if ver.ID != versionID {
			continue
		}
		if ver.DeleteMarker {
			return "", fmt.Errorf("objstore: mem: %s is a delete marker", versionID)
		}
		body := append([]byte(nil), ver.Body...)
		p.writeVersionLocked(v, key, MemVersion{Body: body})
		id := v.History[key][len(v.History[key])-1].ID
		if p.Buckets[bucket] == nil {
			p.Buckets[bucket] = map[string][]byte{}
		}
		p.Buckets[bucket][key] = append([]byte(nil), ver.Body...)
		p.Restores = append(p.Restores, bucket+"/"+key+"@"+versionID)
		return id, nil
	}
	return "", fmt.Errorf("objstore: mem: no version %s of %s", versionID, key)
}

func (p *MemProvisioner) EmptyVersions(ctx context.Context, bucket string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("EmptyVersions"); err != nil {
		return err
	}
	if b, ok := p.Buckets[bucket]; ok {
		for k := range b {
			delete(b, k)
		}
	}
	if v, ok := p.Versioning[bucket]; ok {
		v.History = map[string][]MemVersion{}
	}
	return nil
}
