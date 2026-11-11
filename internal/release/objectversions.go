package release

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// Optional version-level capabilities. A bucket with versioning keeps every
// rewrite of a key as a noncurrent version, and a plain Delete only adds a
// delete marker on top, so "delete this key for good" needs the version
// identities. These are type-asserted like PageLister and BatchDeleter, NOT
// Store methods: DirStore has no versions and does not implement them.

// maxVersionPage is the most entries one ListObjectVersions request returns
// and the most identifiers one DeleteObjects request may carry.
const maxVersionPage = 1000

// ErrVersionAccessDenied is wrapped into every error caused by the backend
// refusing a version listing or a version delete (S3 AccessDenied, as a whole
// request or for one object). Callers test it with errors.Is to fall back to
// current-key deletion and say which permission is missing.
var ErrVersionAccessDenied = errors.New("release: object versions: access denied")

// ObjectVersion names one stored version of a key, or one delete marker.
// VersionID is opaque; "null" is a real ID for objects written before
// versioning was enabled.
type ObjectVersion struct {
	Key            string
	VersionID      string
	IsDeleteMarker bool
}

// VersionPager lists the versions and delete markers under a prefix, one
// bounded page at a time. Entries come back sorted by nondecreasing Key; the
// order of versions within one key is the backend's and opaque to callers.
// keyMarker and versionMarker are "" for the first page, then the two
// returned markers, passed back unchanged (a page may end in the middle of a
// key's versions). Both returned markers are empty when the listing is
// complete. limit is clamped to 1..1000 (<=0 means 1000).
type VersionPager interface {
	ListVersionsPage(ctx context.Context, prefix, keyMarker, versionMarker string, limit int) (versions []ObjectVersion, nextKeyMarker, nextVersionMarker string, err error)
}

// VersionDeleter permanently deletes the exact versions named, never a bare
// key. It returns nil only if every one was deleted, otherwise a
// *VersionDeleteError naming each that was not. An entry with an empty Key or
// empty VersionID fails alone and is never sent. Duplicates count once.
type VersionDeleter interface {
	DeleteVersions(ctx context.Context, versions []ObjectVersion) error
}

// VersionDirLister lists the immediate "directories" under a prefix by
// version listing, so a tree whose every key is currently a delete marker
// (invisible to ListDirs) is still found. It reports the number of LIST
// requests made, like CountedDirLister. Results are sorted and deduplicated.
type VersionDirLister interface {
	ListVersionDirsWithCount(ctx context.Context, prefix string) ([]string, int, error)
}

var (
	_ VersionPager     = (*S3Store)(nil)
	_ VersionDeleter   = (*S3Store)(nil)
	_ VersionDirLister = (*S3Store)(nil)
)

// VersionDeleteError reports the versions a DeleteVersions call did not
// delete. The keys are the exact identities passed in (IsDeleteMarker
// included), so a caller counts successes as len(input) minus len(Failed).
type VersionDeleteError struct {
	Failed map[ObjectVersion]error // never empty
}

func (e *VersionDeleteError) sorted() []ObjectVersion {
	out := make([]ObjectVersion, 0, len(e.Failed))
	for v := range e.Failed {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		if out[i].VersionID != out[j].VersionID {
			return out[i].VersionID < out[j].VersionID
		}
		return !out[i].IsDeleteMarker && out[j].IsDeleteMarker
	})
	return out
}

func (e *VersionDeleteError) Error() string {
	vs := e.sorted()
	first := vs[0]
	return fmt.Sprintf("release: delete versions: %d version(s) not deleted, first %q version %q: %v", len(vs), first.Key, first.VersionID, e.Failed[first])
}

// Unwrap exposes every per-version error to errors.Is and errors.As.
func (e *VersionDeleteError) Unwrap() []error {
	vs := e.sorted()
	out := make([]error, 0, len(vs))
	for _, v := range vs {
		out = append(out, e.Failed[v])
	}
	return out
}

// FailedVersions returns the undeleted set from err, or nil if err is not
// (and does not wrap) a *VersionDeleteError.
func FailedVersions(err error) map[ObjectVersion]error {
	var ve *VersionDeleteError
	if errors.As(err, &ve) {
		return ve.Failed
	}
	return nil
}

func isAccessDeniedCode(code string) bool { return code == "AccessDenied" }

// versionRequestErr marks a whole-request AccessDenied with the sentinel,
// keeping the original error reachable.
func versionRequestErr(op string, err error) error {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && isAccessDeniedCode(apiErr.ErrorCode()) {
		return fmt.Errorf("release: %s: %w: %w", op, ErrVersionAccessDenied, err)
	}
	return fmt.Errorf("release: %s: %w", op, err)
}

// ListVersionsPage is one ListObjectVersions request. Versions and delete
// markers arrive as separate lists; they are merged back into key order, and
// within a key into the order S3 reports (newest first, by LastModified).
// The markers are returned exactly as S3 gave them.
func (s *S3Store) ListVersionsPage(ctx context.Context, prefix, keyMarker, versionMarker string, limit int) ([]ObjectVersion, string, string, error) {
	if limit <= 0 || limit > maxVersionPage {
		limit = maxVersionPage
	}
	in := &awss3.ListObjectVersionsInput{
		Bucket:  aws.String(s.Bucket),
		Prefix:  aws.String(prefix),
		MaxKeys: aws.Int32(int32(limit)),
	}
	if keyMarker != "" {
		in.KeyMarker = aws.String(keyMarker)
	}
	if versionMarker != "" {
		in.VersionIdMarker = aws.String(versionMarker)
	}
	out, err := s.Client.ListObjectVersions(ctx, in)
	if err != nil {
		return nil, "", "", versionRequestErr("list object versions", err)
	}
	type entry struct {
		v  ObjectVersion
		at int64
	}
	entries := make([]entry, 0, len(out.Versions)+len(out.DeleteMarkers))
	for _, v := range out.Versions {
		e := entry{v: ObjectVersion{Key: aws.ToString(v.Key), VersionID: aws.ToString(v.VersionId)}}
		if v.LastModified != nil {
			e.at = v.LastModified.UnixNano()
		}
		entries = append(entries, e)
	}
	for _, m := range out.DeleteMarkers {
		e := entry{v: ObjectVersion{Key: aws.ToString(m.Key), VersionID: aws.ToString(m.VersionId), IsDeleteMarker: true}}
		if m.LastModified != nil {
			e.at = m.LastModified.UnixNano()
		}
		entries = append(entries, e)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].v.Key != entries[j].v.Key {
			return entries[i].v.Key < entries[j].v.Key
		}
		return entries[i].at > entries[j].at
	})
	res := make([]ObjectVersion, len(entries))
	for i, e := range entries {
		res[i] = e.v
	}
	if !aws.ToBool(out.IsTruncated) {
		return res, "", "", nil
	}
	nk, nv := aws.ToString(out.NextKeyMarker), aws.ToString(out.NextVersionIdMarker)
	if nk == "" {
		return nil, "", "", errors.New("release: list object versions: truncated page without a next key marker")
	}
	if nk == keyMarker && nv == versionMarker {
		return nil, "", "", errors.New("release: list object versions: markers did not advance")
	}
	return res, nk, nv, nil
}

// ListVersionDirsWithCount lists CommonPrefixes under prefix with
// delimiter "/" through ListObjectVersions, following every page. Directories
// whose keys are all delete markers still appear.
func (s *S3Store) ListVersionDirsWithCount(ctx context.Context, prefix string) ([]string, int, error) {
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	requests := 0
	seen := map[string]bool{}
	var keyMarker, versionMarker string
	for {
		in := &awss3.ListObjectVersionsInput{
			Bucket:    aws.String(s.Bucket),
			Prefix:    aws.String(prefix),
			Delimiter: aws.String("/"),
			MaxKeys:   aws.Int32(maxVersionPage),
		}
		if keyMarker != "" {
			in.KeyMarker = aws.String(keyMarker)
		}
		if versionMarker != "" {
			in.VersionIdMarker = aws.String(versionMarker)
		}
		requests++
		out, err := s.Client.ListObjectVersions(ctx, in)
		if err != nil {
			return nil, requests, versionRequestErr("list object version dirs", err)
		}
		for _, cp := range out.CommonPrefixes {
			seen[aws.ToString(cp.Prefix)] = true
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		nk, nv := aws.ToString(out.NextKeyMarker), aws.ToString(out.NextVersionIdMarker)
		if nk == "" || (nk == keyMarker && nv == versionMarker) {
			return nil, requests, errors.New("release: list object version dirs: markers did not advance")
		}
		keyMarker, versionMarker = nk, nv
	}
	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs, requests, nil
}

// DeleteVersions sends DeleteObjects with explicit version IDs in chunks of
// at most 1000. A request that fails outright marks every version in it
// failed; later chunks are still tried unless ctx is done, and every version
// not attempted is reported failed with the context error. A bare key is
// never deleted: an empty VersionID is rejected before anything is sent.
func (s *S3Store) DeleteVersions(ctx context.Context, versions []ObjectVersion) error {
	failed := map[ObjectVersion]error{}
	seen := map[[2]string]bool{}
	todo := make([]ObjectVersion, 0, len(versions))
	for _, v := range versions {
		id := [2]string{v.Key, v.VersionID}
		if seen[id] {
			continue
		}
		seen[id] = true
		switch {
		case v.Key == "":
			failed[v] = errors.New("release: delete versions: empty key")
		case v.VersionID == "":
			failed[v] = fmt.Errorf("release: delete versions: %s: empty version id", v.Key)
		default:
			todo = append(todo, v)
		}
	}
	for len(todo) > 0 {
		n := min(len(todo), maxVersionPage)
		chunk := todo[:n]
		todo = todo[n:]
		if err := ctx.Err(); err != nil {
			for _, v := range chunk {
				failed[v] = err
			}
			continue
		}
		s.deleteVersionChunk(ctx, chunk, failed)
	}
	if len(failed) == 0 {
		return nil
	}
	return &VersionDeleteError{Failed: failed}
}

func (s *S3Store) deleteVersionChunk(ctx context.Context, chunk []ObjectVersion, failed map[ObjectVersion]error) {
	ids := make([]s3types.ObjectIdentifier, len(chunk))
	byID := make(map[[2]string]ObjectVersion, len(chunk))
	for i, v := range chunk {
		ids[i] = s3types.ObjectIdentifier{Key: aws.String(v.Key), VersionId: aws.String(v.VersionID)}
		byID[[2]string{v.Key, v.VersionID}] = v
	}
	out, err := s.Client.DeleteObjects(ctx, &awss3.DeleteObjectsInput{
		Bucket: aws.String(s.Bucket),
		Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(true)},
	})
	if err != nil {
		err = versionRequestErr(fmt.Sprintf("delete object versions (%d)", len(chunk)), err)
		for _, v := range chunk {
			failed[v] = err
		}
		return
	}
	for _, e := range out.Errors {
		perItem := fmt.Errorf("release: delete %s version %s: %s: %s", aws.ToString(e.Key), aws.ToString(e.VersionId), aws.ToString(e.Code), aws.ToString(e.Message))
		if isAccessDeniedCode(aws.ToString(e.Code)) {
			perItem = fmt.Errorf("%w: %w", ErrVersionAccessDenied, perItem)
		}
		v, ok := byID[[2]string{aws.ToString(e.Key), aws.ToString(e.VersionId)}]
		if e.Key == nil || e.VersionId == nil || !ok {
			// Cannot attribute it: fail the chunk rather than report deleted
			// what may not be.
			for _, c := range chunk {
				if failed[c] == nil {
					failed[c] = perItem
				}
			}
			continue
		}
		failed[v] = perItem
	}
	bumped := map[string]bool{}
	for _, v := range chunk {
		if failed[v] != nil {
			continue
		}
		scope, ok := ChangeScope(v.Key)
		if !ok || bumped[scope] {
			continue
		}
		bumped[scope] = true
		s.bump(ctx, v.Key)
	}
}
