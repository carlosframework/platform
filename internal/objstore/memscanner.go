package objstore

import (
	"context"
	"sync"
)

// MemScanner is the in-memory Scanner every walk test runs against, mirroring
// MemProvisioner: no network, no clamd, and a failure hook so a test can make
// any single method fail once and prove the walk survives it.
type MemScanner struct {
	mu       sync.Mutex
	enabled  map[string]bool
	verdicts map[string]scanRecord
	failures map[string]error
	scanAs   map[string]Verdict
}

// scanRecord is one object's verdict AND the object version it was judged
// against. The version is not decoration: Verdict answers Unknown when it
// disagrees, which is what stops a rewritten object inheriting the old bytes'
// verdict.
type scanRecord struct {
	version string
	verdict Verdict
}

func NewMemScanner() *MemScanner {
	return &MemScanner{
		enabled:  map[string]bool{},
		verdicts: map[string]scanRecord{},
		failures: map[string]error{},
	}
}

func memScanKey(bucket, key string) string { return bucket + "\x00" + key }

// Fail arms a one-shot failure for the named method, the same shape
// MemProvisioner.takeFailure gives the provisioner walks.
func (s *MemScanner) Fail(method string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[method] = err
}

// Put seeds a verdict so a test can start from a partly-scanned bucket.
func (s *MemScanner) Put(bucket, key, version string, v Verdict) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.verdicts[memScanKey(bucket, key)] = scanRecord{version: version, verdict: v}
}

// IsEnabled lets Teardown's test prove the scanner was disabled while the
// record that named it still existed.
func (s *MemScanner) IsEnabled(bucket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled[bucket]
}

func (s *MemScanner) takeFailure(method string) error {
	if err, ok := s.failures[method]; ok {
		delete(s.failures, method)
		return err
	}
	return nil
}

func (s *MemScanner) EnsureEnabled(ctx context.Context, bucket string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takeFailure("EnsureEnabled"); err != nil {
		return err
	}
	s.enabled[bucket] = true // already enabled is a success
	return nil
}

func (s *MemScanner) EnsureDisabled(ctx context.Context, bucket string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takeFailure("EnsureDisabled"); err != nil {
		return err
	}
	delete(s.enabled, bucket) // already gone is a success
	return nil
}

func (s *MemScanner) Verdict(ctx context.Context, bucket, key, version string) (Verdict, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takeFailure("Verdict"); err != nil {
		return VerdictUnknown, err
	}
	rec, ok := s.verdicts[memScanKey(bucket, key)]
	if !ok || rec.version != version {
		return VerdictUnknown, nil
	}
	return rec.verdict, nil
}

func (s *MemScanner) Scan(ctx context.Context, bucket, key, version string, size int64) (Verdict, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takeFailure("Scan"); err != nil {
		return VerdictUnknown, err
	}
	v := VerdictClean
	if got, ok := s.scanAs[key]; ok {
		v = got
	}
	s.verdicts[memScanKey(bucket, key)] = scanRecord{version: version, verdict: v}
	return v, nil
}

// ScanAs makes Scan answer v for key rather than clean, so a test can stage a
// skipped or infected object without a real engine. Skipped in particular is
// not a hypothetical: it is every object over the size ceiling.
func (s *MemScanner) ScanAs(key string, v Verdict) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scanAs == nil {
		s.scanAs = map[string]Verdict{}
	}
	s.scanAs[key] = v
}

func (s *MemScanner) Enforcement() DenyTag {
	return DenyTag{Key: TagVerdict, Value: string(VerdictInfected)}
}

func (s *MemScanner) Capacity(ctx context.Context) (int, int, error) { return -1, -1, nil }

// Provenance answers "clamav" rather than "memscanner" ON PURPOSE. The sweep
// refuses when the record's engine disagrees with the running one (spec §7.4),
// and test fixtures write Engine: "clamav" — a fake that named itself would
// make every one of those fixtures refuse instead of sweep.
func (s *MemScanner) Provenance(ctx context.Context) (string, string, error) {
	return "clamav", "MemScanner/0/never", nil
}

var _ Scanner = (*MemScanner)(nil)
