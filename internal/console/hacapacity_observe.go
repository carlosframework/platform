package console

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

const haStatusPrefix = "status/boxes/"
const haConfigCopy = "HA capacity configuration is invalid for %s. Check the configured region, data bucket and box identities."
const haStartCopy = "HA capacity observation started. Checking once a minute."
const haFailureCopy = "HA capacity evidence is incomplete for %s. New creates are paused there."
const haRecoveryCopy = "HA capacity evidence is available again for %s."
const haUnboundCopy = "This box has a valid signed identity, but the console has no configured reference binding for it. It is excluded from capacity."

type haObject struct {
	key      string
	modified time.Time
}
type haMetadataLister interface {
	haListStatus(context.Context) ([]haObject, bool, error)
}

// haCapacityStore owns bounded transports, leaving every other reader's client
// and listing semantics unchanged. Unsupported stores cannot form a census.
type haCapacityStore struct {
	release.Store
	s3        *release.S3Store
	directory string
}

func newHACapacityStore(s release.Store, directory string) release.Store {
	b := &haCapacityStore{Store: s}
	switch s := s.(type) {
	case *release.S3Store:
		client := awss3.New(s.Client.Options(), func(o *awss3.Options) { o.Retryer = aws.NopRetryer{}; o.RetryMaxAttempts = 1 })
		// b.s3 is read-only (GET and LIST). A write through it would skip
		// the change-index bump, and openers_test classifies it as a
		// read-only observer; writes go through the embedded Store.
		b.s3 = &release.S3Store{Client: client, Bucket: s.Bucket}
	case *release.DirStore:
		b.directory = directory
	}
	return b
}
func haRef(key, prefix string) (string, bool) {
	if !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, ".json") {
		return "", false
	}
	ref := strings.TrimSuffix(strings.TrimPrefix(key, prefix), ".json")
	return ref, boxid.ValidBox(ref)
}
func (s *haCapacityStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	cap := int64(haCapacityBodyLimit)
	switch {
	case strings.HasPrefix(key, boxid.Prefix):
		cap = haCapacityIdentityLimit
		if _, ok := haRef(key, boxid.Prefix); !ok {
			return nil, "", errHACapacity
		}
	case strings.HasPrefix(key, edgesfile.Prefix):
		if _, ok := haRef(key, edgesfile.Prefix); !ok {
			return nil, "", errHACapacity
		}
	case strings.HasPrefix(key, haStatusPrefix):
		if _, ok := haRef(key, haStatusPrefix); !ok {
			return nil, "", errHACapacity
		}
	default:
		return nil, "", errHACapacity
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	var body io.ReadCloser
	var etag string
	if s.s3 != nil {
		out, err := s.s3.Client.GetObject(ctx, &awss3.GetObjectInput{Bucket: &s.s3.Bucket, Key: &key})
		if err != nil {
			return nil, "", err
		}
		body = out.Body
		etag = aws.ToString(out.ETag)
	} else if s.directory != "" {
		f, err := os.Open(filepath.Join(s.directory, filepath.FromSlash(key)))
		if err != nil {
			return nil, "", err
		}
		body = f
	} else {
		return nil, "", errHACapacity
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, cap+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(raw)) > cap {
		return nil, "", errHACapacity
	}
	return raw, etag, ctx.Err()
}
func (s *haCapacityStore) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	if prefix != edgesfile.Prefix || after != "" || limit != haCapacityKeyLimit+1 {
		return nil, errHACapacity
	}
	if s.s3 != nil {
		// PageLister's bounded branch sends one request. Inspect truncation too:
		// a service may truncate before MaxKeys, which must never imply zero.
		page := &haEdgesPage{store: s.s3}
		return page.ListPage(ctx, prefix, after, limit)
	}
	if s.directory == "" {
		return nil, errHACapacity
	}
	entries, more, err := s.dirPage(ctx, prefix, limit)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		keys = append(keys, e.key)
	}
	if more && len(keys) < limit {
		return nil, errHACapacity
	}
	return keys, nil
}

// haEdgesPage implements release.PageLister with a truncation check missing
// from the general reader. It still performs exactly one bounded S3 LIST.
type haEdgesPage struct{ store *release.S3Store }

var _ release.PageLister = (*haEdgesPage)(nil)

func (p *haEdgesPage) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	out, err := p.store.Client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{Bucket: &p.store.Bucket, Prefix: &prefix, MaxKeys: aws.Int32(int32(limit))})
	if err != nil {
		return nil, err
	}
	if aws.ToBool(out.IsTruncated) {
		return nil, errHACapacity
	}
	keys := make([]string, 0, len(out.Contents))
	for _, o := range out.Contents {
		keys = append(keys, aws.ToString(o.Key))
	}
	return keys, nil
}
func (s *haCapacityStore) haListStatus(ctx context.Context) ([]haObject, bool, error) {
	if s.s3 != nil {
		out, err := s.s3.Client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{Bucket: &s.s3.Bucket, Prefix: aws.String(haStatusPrefix), MaxKeys: aws.Int32(haCapacityRawStatusLimit)})
		if err != nil {
			return nil, false, err
		}
		mods := make([]haObject, 0, len(out.Contents))
		for _, o := range out.Contents {
			mods = append(mods, haObject{aws.ToString(o.Key), aws.ToTime(o.LastModified)})
		}
		return mods, aws.ToBool(out.IsTruncated), nil
	}
	if s.directory != "" {
		return s.dirPage(ctx, haStatusPrefix, haCapacityRawStatusLimit)
	}
	return nil, false, errHACapacity
}
func (s *haCapacityStore) dirPage(ctx context.Context, prefix string, limit int) ([]haObject, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	dir, err := os.Open(filepath.Join(s.directory, filepath.FromSlash(prefix)))
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(limit + 1)
	if err != nil && err != io.EOF {
		return nil, false, err
	}
	more := len(entries) > limit
	if more {
		entries = entries[:limit]
	}
	mods := make([]haObject, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		if !e.Type().IsRegular() {
			return nil, false, errHACapacity
		}
		info, err := e.Info()
		if err != nil {
			return nil, false, err
		}
		mods = append(mods, haObject{prefix + e.Name(), info.ModTime()})
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].key < mods[j].key })
	return mods, more, ctx.Err()
}

// haStatusView gives LoadBoxesComplete the bounded, horizon-filtered list.
// Embedding Store deliberately hides ModLister, preventing a second LIST.
type haStatusView struct {
	release.Store
	keys   []string
	labels map[string]string
	bad    map[string]bool
}

func (v *haStatusView) List(context.Context, string) ([]string, error) {
	return append([]string(nil), v.keys...), nil
}
func (v *haStatusView) Get(ctx context.Context, key string) ([]byte, string, error) {
	raw, tag, err := v.Store.Get(ctx, key)
	if err != nil {
		v.bad[key] = true
		return nil, "", err
	}
	if haJSON(raw, false) != nil {
		v.bad[key] = true
		return nil, "", errHACapacity
	}
	// Match the status parser's field-name handling, including JSON case
	// aliases, so a report cannot borrow another reference through "Label".
	var header struct {
		Label string `json:"label"`
	}
	if json.Unmarshal(raw, &header) != nil {
		v.bad[key] = true
		return nil, "", errHACapacity
	}
	v.labels[key] = header.Label
	return raw, tag, nil
}

type haClock interface {
	Now() time.Time
	Ticker(time.Duration) (<-chan time.Time, func())
	Timeout(context.Context, time.Duration) (context.Context, context.CancelFunc)
}
type haWallClock struct{}

func (haWallClock) Now() time.Time { return time.Now() }
func (haWallClock) Ticker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}
func (haWallClock) Timeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

type haObserver struct {
	config      *haCapacityConfig
	store       release.Store
	verifier    boxid.Verifier
	fingerprint string
	current     atomic.Pointer[HACapacityObservation]
	sequence    atomic.Uint64
	once        sync.Once
	done        chan struct{}
	ready       chan struct{}
	readyOnce   sync.Once
	clock       haClock
}

func newHAObserver(c *haCapacityConfig, s release.Store, v boxid.Verifier, fp string) *haObserver {
	return &haObserver{config: c, store: s, verifier: v, fingerprint: fp, done: make(chan struct{}), ready: make(chan struct{}), clock: haWallClock{}}
}
func (o *haObserver) fresh(start time.Time) *HACapacityObservation {
	return &HACapacityObservation{id: fmt.Sprintf("%d-%d", start.UnixNano(), o.sequence.Add(1)), started: start, completed: start, config: o.config, fingerprint: o.fingerprint}
}
func (o *haObserver) observe(ctx context.Context, start time.Time) *HACapacityObservation {
	obs := o.fresh(start)
	fail := func(code string) *HACapacityObservation { obs.unavailable = code; return obs }
	if o.config == nil {
		return fail("configuration_invalid")
	}
	pl, ok := o.store.(release.PageLister)
	if !ok {
		return fail("listing_unsupported")
	}
	keys, err := pl.ListPage(ctx, edgesfile.Prefix, "", haCapacityKeyLimit+1)
	if err != nil {
		return fail("edges_list_failed")
	}
	if len(keys) > haCapacityKeyLimit {
		return fail("edges_list_capped")
	}
	ml, ok := o.store.(haMetadataLister)
	if !ok {
		return fail("listing_unsupported")
	}
	mods, truncated, err := ml.haListStatus(ctx)
	if err != nil {
		return fail("status_list_failed")
	}
	if truncated || len(mods) > haCapacityRawStatusLimit {
		return fail("status_list_capped")
	}
	view := &haStatusView{Store: o.store, labels: map[string]string{}, bad: map[string]bool{}}
	seenStatus := map[string]bool{}
	for _, m := range mods {
		if !m.modified.IsZero() && m.modified.Before(start.Add(-24*time.Hour)) {
			continue
		}
		if _, ok := haRef(m.key, haStatusPrefix); !ok || seenStatus[m.key] {
			return fail("status_key_invalid")
		}
		seenStatus[m.key] = true
		view.keys = append(view.keys, m.key)
	}
	if len(view.keys) > haCapacityKeyLimit {
		return fail("status_list_capped")
	}
	// Per-key outcomes below scope failed reports to their exact reference. A
	// self-stale edges file needs no status, including an unreadable counterpart.
	boxes, _, err := status.LoadBoxesComplete(ctx, view)
	if err != nil {
		return fail("status_list_failed")
	}
	reports := map[string]*status.Box{}
	statusCodes := map[string]string{}
	for _, b := range boxes {
		if reports[b.Label] != nil {
			statusCodes[b.Label] = "status_duplicate"
		}
		copy := b
		reports[b.Label] = &copy
	}
	labels := map[string]int{}
	for _, label := range view.labels {
		labels[label]++
	}
	for key, label := range view.labels {
		ref, _ := haRef(key, haStatusPrefix)
		if ref != label || !boxid.ValidBox(label) {
			statusCodes[ref] = "status_reference_conflict"
			statusCodes[label] = "status_reference_conflict"
		}
		if labels[label] > 1 {
			statusCodes[label] = "status_duplicate"
		}
		if reports[label] == nil {
			statusCodes[ref] = "status_unreadable"
		}
	}
	for key := range view.bad {
		ref, _ := haRef(key, haStatusPrefix)
		statusCodes[ref] = "status_unreadable"
	}
	refs := map[string]bool{}
	for _, key := range keys {
		ref, ok := haRef(key, edgesfile.Prefix)
		if !ok || refs[ref] {
			return fail("edges_key_invalid")
		}
		refs[ref] = true
		f := haCapacityFile{key: key, ref: ref, report: reports[ref], statusCode: statusCodes[ref]}
		raw, _, err := o.store.Get(ctx, key)
		if err != nil || haJSON(raw, false) != nil || json.Unmarshal(raw, &f.fields) != nil || f.fields == nil {
			f.malformed = true
		}
		obs.files = append(obs.files, f)
	}
	instances := map[string][]int{}
	refConflicts := map[string]bool{}
	for i := range obs.files {
		f := &obs.files[i]
		region := ""
		for _, r := range o.config.universe {
			excluded, code := obs.scope(*f, r, start)
			if !excluded && code == "" {
				region = r
				break
			}
		}
		if region == "" {
			continue
		}
		box, bok := haField[string](f.fields, "box")
		id, iok := haField[string](f.fields, "box_id")
		if !bok || !iok || box != f.ref || id != f.ref {
			refConflicts[f.ref] = true
			if bok {
				refConflicts[box] = true
			}
			if iok {
				refConflicts[id] = true
			}
			continue
		}
		raw, err := boxid.Load(ctx, o.store, f.ref)
		if err != nil {
			f.identityCode = "identity_missing"
			continue
		}
		ev, code := o.enrollIdentity(raw, f.ref, o.config.Regions[region].AWSRegion)
		if code != "" {
			f.identityCode = code
			continue
		}
		f.instance = ev.Cloud.InstanceID
		f.region = region
		f.group = strings.HasPrefix(f.ref, "g-") && f.ref == haGroupReference(ev.Cloud.Account, f.instance)
		instances[f.instance] = append(instances[f.instance], i)
		if strings.HasPrefix(f.ref, "g-") && f.ref != haGroupReference(ev.Cloud.Account, f.instance) {
			f.identityCode = "instance_conflict"
		} else if pin, ok := o.config.FixedBoxes[f.ref]; ok {
			if pin.RegionCode != region || pin.InstanceID != f.instance {
				f.identityCode = "instance_conflict"
			}
		} else if f.ref != haGroupReference(ev.Cloud.Account, f.instance) {
			f.identityCode = "identity_unbound"
		}
	}
	for _, indices := range instances {
		if len(indices) > 1 {
			for _, i := range indices {
				obs.files[i].identityCode = "identity_duplicate"
			}
		}
	}
	for i := range obs.files {
		if refConflicts[obs.files[i].ref] {
			obs.files[i].identityCode = "reference_conflict"
		}
	}
	if ctx.Err() != nil {
		return fail("observation_failed")
	}
	return obs
}

// enrollIdentity separates malformed evidence from proven verification failures.
// boxid.ErrUnverified covers both, so its presence alone cannot establish zero.
func (o *haObserver) enrollIdentity(raw []byte, ref, region string) (boxid.Evidence, string) {
	var record haFields
	if haJSON(raw, false) != nil || json.Unmarshal(raw, &record) != nil || record == nil {
		return boxid.Evidence{}, "identity_malformed"
	}
	if version, ok := haField[int](record, "v"); !ok || version != 1 {
		return boxid.Evidence{}, "identity_version"
	}
	for key := range record {
		switch key {
		case "v", "box", "identity_document", "identity_signature", "written_at":
		default:
			return boxid.Evidence{}, "identity_malformed"
		}
	}
	for _, key := range []string{"box", "identity_document", "identity_signature", "written_at"} {
		if _, present := record[key]; key == "written_at" && !present {
			continue
		}
		if _, ok := haField[string](record, key); !ok {
			return boxid.Evidence{}, "identity_malformed"
		}
	}
	var rec boxid.Record
	if json.Unmarshal(raw, &rec) != nil {
		return boxid.Evidence{}, "identity_malformed"
	}
	doc, err := base64.StdEncoding.DecodeString(rec.IdentityDocument)
	if err != nil {
		return boxid.Evidence{}, "identity_malformed"
	}
	sig, err := base64.StdEncoding.DecodeString(rec.IdentitySignature)
	if err != nil {
		return boxid.Evidence{}, "identity_malformed"
	}
	var fields haFields
	if haJSON(doc, false) != nil || json.Unmarshal(doc, &fields) != nil || fields == nil {
		return boxid.Evidence{}, "identity_malformed"
	}
	// AWS documents contain additional fields (including nullable fields).
	// Check the types consumed by Enroll, without rejecting that AWS schema.
	for _, key := range []string{"accountId", "region", "instanceId"} {
		if _, present := fields[key]; present {
			if _, ok := haField[string](fields, key); !ok {
				return boxid.Evidence{}, "identity_malformed"
			}
		}
	}
	account, _ := haField[string](fields, "accountId")
	docRegion, _ := haField[string](fields, "region")
	instance, _ := haField[string](fields, "instanceId")
	if o.verifier.Account == "" || o.verifier.Certs[region] == nil {
		return boxid.Evidence{}, "identity_verifier_unavailable"
	}
	ev, err := o.verifier.Enroll(raw, boxid.Expect{Box: ref, AWSRegion: region})
	if err == nil {
		return ev, ""
	}
	// Prove the failure independently instead of matching untyped error text.
	// Any remaining verifier failure stays unknown, including missing certs.
	if rec.Box != ref {
		return boxid.Evidence{}, "identity_invalid"
	}
	if cert := o.verifier.Certs[docRegion]; cert != nil {
		signatureErr := cert.CheckSignature(x509.SHA256WithRSA, doc, sig)
		if errors.Is(signatureErr, rsa.ErrVerification) ||
			(signatureErr == nil && (account != o.verifier.Account || docRegion != region || instance == "")) {
			return boxid.Evidence{}, "identity_invalid"
		}
	}
	return boxid.Evidence{}, "identity_unreadable"
}

func haLogUnboundChanges(obs *HACapacityObservation, previous map[string]bool) map[string]bool {
	if obs.unavailable != "" {
		return previous
	}
	current := map[string]bool{}
	for _, f := range obs.files {
		if f.identityCode == "identity_unbound" {
			current[f.ref] = true
			if !previous[f.ref] {
				log.Printf(haUnboundCopy+" code=C11 state=enter observation=%s box=%s", obs.id, f.ref)
			}
		}
	}
	for ref := range previous {
		if !current[ref] {
			// C11's approved prose describes exclusion, so only use it on entry.
			log.Printf("code=C11 state=leave observation=%s box=%s", obs.id, ref)
		}
	}
	return current
}

func (o *haObserver) start(ctx context.Context) <-chan struct{} {
	o.once.Do(func() { go o.run(ctx) })
	return o.done
}
func (o *haObserver) run(ctx context.Context) {
	defer close(o.done)
	ticks, stop := o.clock.Ticker(haCapacityInterval)
	defer stop()
	log.Print(haStartCopy)
	incomplete := map[string]bool{}
	unbound := map[string]bool{}
	for {
		if ctx.Err() != nil {
			return
		}
		start := o.clock.Now()
		pass, cancel := o.clock.Timeout(ctx, haCapacityDeadline)
		result := make(chan *HACapacityObservation, 1)
		go func() { result <- o.observe(pass, start) }()
		var obs *HACapacityObservation
		published := false
		select {
		case obs = <-result:
			if pass.Err() != nil {
				obs.unavailable = "observation_failed"
			}
		case <-pass.Done():
			obs = o.fresh(start)
			obs.unavailable = "observation_failed"
			obs.completed = o.clock.Now()
			o.current.Store(obs)
			o.readyOnce.Do(func() { close(o.ready) })
			published = true
			// Do not overlap a canceled pass with its successor, even if a store is
			// slow to acknowledge cancellation. Readers already see unknown.
			<-result
		}
		cancel()
		if !published {
			obs.completed = o.clock.Now()
			o.current.Store(obs)
			o.readyOnce.Do(func() { close(o.ready) })
		}
		if ctx.Err() != nil {
			return
		}
		unbound = haLogUnboundChanges(obs, unbound)
		for _, r := range o.config.universe {
			bad := !obs.Regional(r, o.clock.Now()).Complete
			if bad && !incomplete[r] {
				log.Printf(haFailureCopy+" observation=%s", r, obs.id)
			}
			if !bad && incomplete[r] {
				log.Printf(haRecoveryCopy+" observation=%s", r, obs.id)
			}
			incomplete[r] = bad
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// StartHACapacityObservation starts at most one lifetime-owned runner. Call it
// from serve, never NewServer. The returned channel closes after shutdown.
func (s *Server) StartHACapacityObservation(ctx context.Context) <-chan struct{} {
	s.haCapacityStart.Do(func() {
		c, err := parseHACapacityConfig(s.cfg.HACapacityConfig, s.cfg.HARegions, s.cfg.HomeRegion)
		o := newHAObserver(c, newHACapacityStore(s.cfg.Releases, s.cfg.HACapacityDirectory), boxid.Verifier{Account: s.cfg.AWSAccount, Certs: s.boxCerts}, s.expectedSecretsFP())
		s.haCapacity.Store(o)
		if err != nil || s.cfg.AWSAccount == "" || o.fingerprint == "" {
			log.Printf(haConfigCopy, strings.Join(s.cfg.HARegions, ","))
			close(o.ready)
			close(o.done)
			return
		}
		o.start(ctx)
	})
	return s.haCapacity.Load().done
}

// HACapacity returns the current immutable generation without loading or waiting.
// False means missing, failed or expired evidence; callers must refuse unknown.
func (s *Server) HACapacity() (*HACapacityObservation, bool) {
	o := s.haCapacity.Load()
	if o == nil {
		return nil, false
	}
	obs := o.current.Load()
	return obs, obs.available(o.clock.Now())
}
