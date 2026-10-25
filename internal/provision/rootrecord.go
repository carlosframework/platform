package provision

import (
	"context"

	"os"

	"github.com/carlosframework/platform/internal/release"
)

type RecordIndex struct {
	keys map[string][][2]string
}

func IndexRecords(ctx context.Context, s release.Store) (*RecordIndex, error) {
	known, partial, err := knownAccounts(ctx, s)
	if err != nil {
		return nil, err
	}
	if partial {
		return nil, ErrRecordIndexRetry
	}
	keys, partial, err := listAppSubtree(ctx, s, known, "instances/")
	if err != nil {
		return nil, err
	}
	if partial {
		return nil, ErrRecordIndexRetry
	}
	out := &RecordIndex{keys: make(map[string][][2]string)}
	for _, key := range keys {
		a, p, h, ok := ParseRecordKey(key, known)
		if !ok {
			continue
		}
		out.keys[h] = append(out.keys[h], [2]string{a, p})
	}
	return out, nil
}

type recordIndexRetry struct{}

func (recordIndexRetry) Error() string   { return os.ErrDeadlineExceeded.Error() }
func (recordIndexRetry) Temporary() bool { return true }

var ErrRecordIndexRetry error = recordIndexRetry{}

func (i *RecordIndex) Find(ctx context.Context, s release.Store, host string) (*Record, string, error) {
	names, ok := i.keys[host]
	if !ok {
		return nil, "", os.ErrNotExist
	}
	j := JudgeFrom(ctx)
	if j == nil && len(names) > 1 {
		return nil, "", os.ErrPermission
	}
	var rec *Record
	var etag string
	valid := 0
	for _, candidate := range names {
		obs := j.Observe(ctx, s, candidate[0], candidate[1], host)
		if obs.Verdict == LifetimeCorrupt || obs.Verdict == LifetimeUnreadable {
			return nil, "", obs.Err
		}
		if !obs.Present || obs.Verdict == LifetimeStale || obs.Rec.Retired {
			continue
		}
		valid++
		rec, etag = obs.Rec, obs.ETag
	}
	if valid == 0 {
		return nil, "", os.ErrNotExist
	}
	if valid > 1 {
		return nil, "", os.ErrPermission
	}
	account, app := rec.Account, rec.App
	if etag == "" || rec.Schema != 1 || !release.ValidAccount(account) || !release.ValidApp(app) {
		return nil, "", os.ErrPermission
	}
	if err := ValidateShape(*rec); err != nil {
		return nil, "", err
	}
	return rec, etag, nil
}

func FindRecordByHost(ctx context.Context, s release.Store, host string) (*Record, string, error) {
	index, err := IndexRecords(ctx, s)
	if err != nil {
		return nil, "", err
	}
	return index.Find(ctx, s, host)
}
