package release

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// s3DeleteBatch is the most keys one S3 DeleteObjects request may carry.
const s3DeleteBatch = 1000

// BatchDeleter is an optional Store capability: delete many keys in as few
// requests as the backend allows. Callers type-assert for it and fall back to
// per-key Delete, as with PageLister; it is deliberately not part of Store.
//
// Semantics match Delete: a missing key is not an error, and a successful
// delete of a key that has a change scope bumps that scope (analytics and
// the other data prefixes have none, see ChangeScope).
//
// The error is nil only if every key was deleted. Otherwise it is a
// *BatchDeleteError naming every key that was not deleted and why, so a
// caller can count the successes exactly: len(keys) minus len(Failed). A key
// appears in Failed when its request failed, when S3 reported it, or when it
// was never attempted (cancelled context). An invalid key (empty) fails
// alone and does not stop the others. Duplicate keys count once.
type BatchDeleter interface {
	DeleteKeys(ctx context.Context, keys []string) error
}

// BatchDeleteError reports the keys a DeleteKeys call did not delete.
type BatchDeleteError struct {
	Failed map[string]error // key -> why; never empty
}

func (e *BatchDeleteError) Error() string {
	keys := e.sortedKeys()
	first := keys[0]
	return fmt.Sprintf("release: batch delete: %d key(s) not deleted, first %q: %v", len(keys), first, e.Failed[first])
}

// Unwrap exposes each per-key error to errors.Is and errors.As.
func (e *BatchDeleteError) Unwrap() []error {
	keys := e.sortedKeys()
	out := make([]error, 0, len(keys))
	for _, k := range keys {
		out = append(out, e.Failed[k])
	}
	return out
}

func (e *BatchDeleteError) sortedKeys() []string {
	keys := make([]string, 0, len(e.Failed))
	for k := range e.Failed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// FailedKeys returns the set of undeleted keys from err, or nil if err is not
// (and does not wrap) a *BatchDeleteError.
func FailedKeys(err error) map[string]error {
	var be *BatchDeleteError
	if errors.As(err, &be) {
		return be.Failed
	}
	return nil
}

func batchResult(failed map[string]error) error {
	if len(failed) == 0 {
		return nil
	}
	return &BatchDeleteError{Failed: failed}
}

// uniqueKeys drops duplicates, preserving order; empty keys go straight to failed.
func uniqueKeys(keys []string, failed map[string]error) []string {
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		if k == "" {
			failed[k] = errors.New("release: batch delete: empty key")
			continue
		}
		out = append(out, k)
	}
	return out
}

var (
	_ BatchDeleter = (*DirStore)(nil)
	_ BatchDeleter = (*S3Store)(nil)
)

// DeleteKeys deletes key by key, bumping the index after each as Delete
// does; a missing key is success. It counts one DeleteObjects per 1,000
// keys, the requests S3Store would send, and none for a chunk the context
// stopped before it began.
func (d *DirStore) DeleteKeys(ctx context.Context, keys []string) error {
	failed := map[string]error{}
	for i, k := range uniqueKeys(keys, failed) {
		if err := ctx.Err(); err != nil {
			failed[k] = err
			continue
		}
		if i%s3DeleteBatch == 0 {
			d.Requests.Count(opDeleteObjects, "")
		}
		if err := d.deleteRaw(ctx, k); err != nil {
			failed[k] = err
			continue
		}
		d.bump(ctx, k)
	}
	return batchResult(failed)
}

// DeleteKeys sends DeleteObjects in chunks of at most 1000 keys. A request
// that fails outright marks every key in it failed with that error; the next
// chunk is still tried unless ctx is done.
func (s *S3Store) DeleteKeys(ctx context.Context, keys []string) error {
	failed := map[string]error{}
	todo := uniqueKeys(keys, failed)
	for len(todo) > 0 {
		n := min(len(todo), s3DeleteBatch)
		chunk := todo[:n]
		todo = todo[n:]
		if err := ctx.Err(); err != nil {
			for _, k := range chunk {
				failed[k] = err
			}
			continue
		}
		s.deleteChunk(ctx, chunk, failed)
	}
	return batchResult(failed)
}

func (s *S3Store) deleteChunk(ctx context.Context, chunk []string, failed map[string]error) {
	ids := make([]s3types.ObjectIdentifier, len(chunk))
	for i, k := range chunk {
		ids[i] = s3types.ObjectIdentifier{Key: aws.String(k)}
	}
	out, err := s.Client.DeleteObjects(ctx, &awss3.DeleteObjectsInput{
		Bucket: aws.String(s.Bucket),
		Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(true)},
	})
	if err != nil {
		err = fmt.Errorf("release: delete objects (%d keys): %w", len(chunk), err)
		for _, k := range chunk {
			failed[k] = err
		}
		return
	}
	inChunk := make(map[string]bool, len(chunk))
	for _, k := range chunk {
		inChunk[k] = true
	}
	for _, e := range out.Errors {
		perKey := fmt.Errorf("release: delete %s: %s: %s", aws.ToString(e.Key), aws.ToString(e.Code), aws.ToString(e.Message))
		if e.Key == nil || !inChunk[*e.Key] {
			// An error we cannot attribute: fail the whole chunk rather than
			// report keys deleted that may not be.
			for _, k := range chunk {
				if failed[k] == nil {
					failed[k] = perKey
				}
			}
			continue
		}
		failed[*e.Key] = perKey
	}
	// Bump each change scope once per chunk, for the keys that went.
	bumped := map[string]bool{}
	for _, k := range chunk {
		if failed[k] != nil {
			continue
		}
		scope, ok := ChangeScope(k)
		if !ok || bumped[scope] {
			continue
		}
		bumped[scope] = true
		s.bump(ctx, k)
	}
}
