package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The lazy migration of a fieldless record into a slot-governed lifetime
// (self-serve moves plan 1, Task 5). The console marks the record by CAS
// (incarnation_migrating = the operation id), writes the migration slot
// bound to the marked ETag, then rewrites the record at incarnation 1 with
// the marker removed. While the marker stands, WriteRecord refuses every
// writer that does not carry the marker's own id, so no update can land
// between the marker and the final write and unbind the slot from the body
// it vouches for.

// ErrRecordMigrating is WriteRecord's refusal of a marked record to a writer
// that is not its migration. It is a CAS conflict: the caller reads again.
var ErrRecordMigrating = fmt.Errorf("%w: the record is being migrated; read it again", release.ErrCASConflict)

type recordMigrationKey struct{}

// WithMigration lets WriteRecord rewrite a record marked with id. Only the
// migration that wrote the marker, and a fence that rewrites the exact bytes
// it read, carry it.
func WithMigration(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, recordMigrationKey{}, id)
}

func migrationFrom(ctx context.Context) string {
	id, _ := ctx.Value(recordMigrationKey{}).(string)
	return id
}

// RecordMarker is the migration marker a record body carries: the value
// DecodeRecord reads for incarnation_migrating (encoding/json's own rule
// across every spelling of the name), "" for none. A value that is not a
// string is ErrRecordSequence. WriteRecord's refusal and every caller that
// writes under a record's marker (the fence, an adoption) read it here, so
// they can never disagree about which marker a body carries.
func RecordMarker(raw []byte) (string, error) {
	var probe struct {
		Marker *string `json:"incarnation_migrating"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return "", ErrRecordSequence
	}
	if probe.Marker == nil {
		return "", nil
	}
	return *probe.Marker, nil
}

// checkRecordMarker refuses a write over before when it carries a marker
// other than the one ctx's migration owns.
func checkRecordMarker(ctx context.Context, before []byte) error {
	marker, err := RecordMarker(before)
	if err != nil {
		return err
	}
	if marker != "" && marker != migrationFrom(ctx) {
		return ErrRecordMigrating
	}
	return nil
}

// dropSpellings removes every spelling of name from fields.
func dropSpellings(fields map[string]json.RawMessage, name string) {
	for k := range fields {
		if strings.EqualFold(k, name) {
			delete(fields, k)
		}
	}
}

// MarkMigrating is raw with incarnation_migrating set to id (any earlier
// marker, in any spelling, replaced), every other field kept as read. Write
// it with WriteRecord against raw.
func MarkMigrating(raw []byte, id string) ([]byte, error) {
	if id == "" {
		return nil, errors.New("provision: a migration marker needs an id")
	}
	fields, _, err := RecordSequence(raw)
	if err != nil {
		return nil, err
	}
	value, err := json.Marshal(id)
	if err != nil {
		return nil, err
	}
	dropSpellings(fields, "incarnation_migrating")
	fields["incarnation_migrating"] = value
	return json.Marshal(fields)
}

// FinishMigration is a marked record's body at incarnation 1 with the marker
// removed, every other field kept as read. Write it with WriteRecord (under
// WithMigration) against marked.
func FinishMigration(marked []byte) ([]byte, error) {
	fields, _, err := RecordSequence(marked)
	if err != nil {
		return nil, err
	}
	dropSpellings(fields, "incarnation_migrating")
	dropSpellings(fields, "incarnation")
	fields["incarnation"] = json.RawMessage(strconv.FormatUint(1, 10))
	return json.Marshal(fields)
}

// recordMigrationWait bounds how long an ordinary update waits for a marked
// record's migration to finish; recordMigrationPoll is how often it reads
// the record again meanwhile.
const (
	recordMigrationWait = 30 * time.Second
	recordMigrationPoll = time.Second
)

// migrationWaitForTest and migrationPollForTest, when positive, replace them.
var migrationWaitForTest, migrationPollForTest atomic.Int64

func migrationWait() (wait, poll time.Duration) {
	wait, poll = recordMigrationWait, recordMigrationPoll
	if v := migrationWaitForTest.Load(); v > 0 {
		wait = time.Duration(v)
	}
	if v := migrationPollForTest.Load(); v > 0 {
		poll = time.Duration(v)
	}
	return wait, poll
}

// SetRecordMigrationWaitForTest shortens the updaters' wait for a marked
// record and returns the restore. A TEST SEAM.
func SetRecordMigrationWaitForTest(wait, poll time.Duration) (restore func()) {
	oldWait := migrationWaitForTest.Swap(int64(wait))
	oldPoll := migrationPollForTest.Swap(int64(poll))
	return func() {
		migrationWaitForTest.Store(oldWait)
		migrationPollForTest.Store(oldPoll)
	}
}
