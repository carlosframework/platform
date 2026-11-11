package analytics

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

// PruneOptions bounds a console retention pass. StartAt resumes at a box's
// days prefix (or its app/account prefix if discovery timed out), always
// listing that box from the beginning so failed deletes
// are retried. A completed pass clears NextBox and the next pass starts over.
type PruneOptions struct {
	// RetentionDays is the operator-selected age limit; zero keeps everything.
	RetentionDays int
	DryRun        bool
	PageSize      int
	MaxDeletes    int
	MaxKeys       int
	StartAt       string
	Logf          func(string, ...any)
}

type PruneStats struct {
	Apps, Boxes, Listed, Deleted, WouldDelete, Malformed, Errors int
	ListCalls, DeleteCalls                                       int
	KeysListed, VersionsListed, KeysDeleted, VersionsDeleted     int
	KeysWouldDelete, VersionsWouldDelete                         int
	NextBox                                                      string
}

// RetentionCutoff is midnight UTC retentionDays calendar days before today.
// Exactly N days ago is kept; N+1 days ago expires, regardless of time or zone.
func RetentionCutoff(now time.Time, retentionDays int) time.Time {
	today := now.UTC().Truncate(24 * time.Hour)
	// No valid YYYY-MM-DD leaf predates year zero. Clamp there so a very
	// large positive setting cannot overflow AddDate and expire recent data.
	earliest := time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)
	if int64(retentionDays) >= today.Unix()/86400-earliest.Unix()/86400 {
		return earliest
	}
	return today.AddDate(0, 0, -retentionDays)
}

// Prune removes expired analytics day files and, where supported, every
// version and delete marker. Stores without bounded paging fail closed.
// MaxDeletes and MaxKeys count versions in version mode, keys otherwise;
// the console also supplies a deadline. A saved box restarts at its oldest
// remaining entry, including when the previous cap fell within one key.
func Prune(ctx context.Context, st release.Store, now time.Time, opt PruneOptions) (stats PruneStats, result error) {
	stats.NextBox = opt.StartAt
	if opt.RetentionDays < 0 {
		stats.Errors++
		return stats, fmt.Errorf("analytics prune: retention days must not be negative")
	}
	if opt.RetentionDays == 0 {
		return stats, nil
	}
	if opt.Logf == nil {
		opt.Logf = log.Printf
	}
	if opt.PageSize <= 0 || opt.PageSize > 1000 {
		opt.PageSize = 1000
	}
	if opt.MaxDeletes <= 0 {
		opt.MaxDeletes = 10000
	}
	if opt.MaxKeys <= 0 {
		opt.MaxKeys = 100000
	}
	pages, keyPaging := st.(release.PageLister)
	versionPages, versionPaging := st.(release.VersionPager)
	versionDeletes, versionDeleting := st.(release.VersionDeleter)
	useVersions := versionPaging && versionDeleting
	if !keyPaging && !useVersions {
		stats.Errors++
		return stats, fmt.Errorf("analytics prune: store has no bounded paging")
	}
	cutoff := RetentionCutoff(now, opt.RetentionDays)
	var errs []error
	fail := func(err error) { stats.Errors++; errs = append(errs, err); opt.Logf("analytics prune: %v", err) }
	malformed := func(key string) { stats.Malformed++; opt.Logf("analytics prune: skipped malformed key %q", key) }
	defer func() { result = errors.Join(append(errs, result)...) }()
	permissionFailure := func(permission string, err error) {
		useVersions = false
		fail(fmt.Errorf("analytics prune: missing %s permission; noncurrent versions remain; falling back to current-key deletion for this pass: %w", permission, err))
	}
	// Version-aware discovery also finds an entire app/box whose current
	// objects are delete markers. ListObjects delimiter listings hide it.
	dirs := func(prefix string) ([]string, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if versionDirs, ok := st.(release.VersionDirLister); useVersions && ok {
			dirs, calls, err := versionDirs.ListVersionDirsWithCount(ctx, prefix)
			stats.ListCalls += calls
			if !errors.Is(err, release.ErrVersionAccessDenied) {
				sort.Strings(dirs)
				return dirs, err
			}
			permissionFailure("s3:ListBucketVersions", err)
		}
		if counted, ok := st.(release.CountedDirLister); ok {
			dirs, calls, err := counted.ListDirsWithCount(ctx, prefix)
			stats.ListCalls += calls
			sort.Strings(dirs)
			return dirs, err
		}
		stats.ListCalls++
		dirs, err := st.ListDirs(ctx, prefix)
		sort.Strings(dirs)
		return dirs, err
	}
	accounts, err := dirs("apps/")
	if err != nil {
		fail(err)
		return stats, nil
	}
	attempted := 0
	for _, accountDir := range accounts {
		acct, valid := pruneChild("apps/", accountDir)
		if !valid || !release.ValidAccount(acct) {
			malformed(accountDir)
			continue
		}
		if accountDir < opt.StartAt && !strings.HasPrefix(opt.StartAt, accountDir) {
			continue
		}
		if accountDir > stats.NextBox {
			stats.NextBox = accountDir
		}
		apps, err := dirs(accountDir)
		if err != nil {
			fail(err)
			if ctx.Err() != nil {
				return stats, nil
			}
			continue
		}
		for _, appDir := range apps {
			app, valid := pruneChild(accountDir, appDir)
			if !valid || applog.CheckApp(acct, app) != nil {
				malformed(appDir)
				continue
			}
			// Account and app listings are small delimiter listings. Skip whole apps
			// preceding the saved box, without listing their analytics again.
			prefix, _ := Prefix(acct, app)
			if opt.StartAt != "" && prefix < opt.StartAt && !strings.HasPrefix(opt.StartAt, prefix) {
				continue
			}
			stats.Apps++
			if prefix > stats.NextBox {
				stats.NextBox = prefix
			}
			boxes, err := dirs(prefix)
			if err != nil {
				fail(err)
				if ctx.Err() != nil {
					return stats, nil
				}
				continue
			}
			for _, boxDir := range boxes {
				box, valid := pruneChild(prefix, boxDir)
				if !valid || applog.CheckSegment("box", box) != nil {
					malformed(boxDir)
					continue
				}
				days, err := BoxPrefix(acct, app, box)
				if err != nil {
					malformed(boxDir)
					continue
				}
				if days < opt.StartAt {
					continue
				}
				stats.NextBox = days
				if err := ctx.Err(); err != nil {
					fail(err)
					return stats, nil
				}
				stats.Boxes++
				after, versionMarker := "", ""
				seenVersions := map[[2]string]bool{}
				listedKeys, deletedKeys, wouldKeys := map[string]bool{}, map[string]bool{}, map[string]bool{}
				// A mature box normally has one expired day and many retained
				// days. Start small so retained files do not exhaust the pass budget;
				// grow only while catching up an older backlog.
				pageSize := min(8, opt.PageSize)
				for {
					if err := ctx.Err(); err != nil {
						fail(err)
						return stats, nil
					}
					if attempted >= opt.MaxDeletes || stats.Listed >= opt.MaxKeys {
						return stats, nil
					}
					limit := min(pageSize, opt.MaxKeys-stats.Listed)
					stats.ListCalls++
					var keys []string
					var versions []release.ObjectVersion
					nextKey, nextVersion := "", ""
					versionPage := useVersions
					if versionPage {
						versions, nextKey, nextVersion, err = versionPages.ListVersionsPage(ctx, days, after, versionMarker, limit)
						if errors.Is(err, release.ErrVersionAccessDenied) {
							permissionFailure("s3:ListBucketVersions", err)
							after, versionMarker = "", ""
							continue
						}
						for _, v := range versions {
							keys = append(keys, v.Key)
						}
					} else if keyPaging {
						keys, err = pages.ListPage(ctx, days, after, limit)
					} else {
						err = fmt.Errorf("analytics prune: store has no bounded current-key paging for fallback")
					}
					if err != nil {
						fail(err)
						if ctx.Err() != nil {
							return stats, nil
						}
						break
					}
					// Refuse unordered, repeated or oversized pages before using the
					// date ordering to stop. Version IDs are opaque, not sortable.
					previous := after
					for i, key := range keys {
						bad := key < previous || (!versionPage && key == previous) || len(keys) > limit
						if versionPage {
							v := versions[i]
							id := [2]string{v.Key, v.VersionID}
							bad = bad || v.VersionID == "" || seenVersions[id]
							seenVersions[id] = true
						}
						if bad {
							fail(fmt.Errorf("analytics prune: invalid page after %q", after))
							return stats, nil
						}
						previous = key
					}
					if versionPage && ((nextKey == "" && nextVersion != "") ||
						(nextKey != "" && (len(keys) == 0 || nextKey != previous || nextVersion == "" || (nextKey == after && nextVersion == versionMarker)))) {
						fail(fmt.Errorf("analytics prune: invalid version continuation after %q", after))
						return stats, nil
					}
					stats.Listed += len(keys)
					if versionPage {
						stats.VersionsListed += len(versions)
					}
					for _, key := range keys {
						if !listedKeys[key] {
							stats.KeysListed++
							listedKeys[key] = true
						}
					}
					var batch []string
					var versionBatch []release.ObjectVersion
					stop := false
					for i, key := range keys {
						expired, valid := pruneEligible(days, key, cutoff)
						if !valid {
							malformed(key)
							continue
						}
						if !expired {
							stop = true
							break
						}
						if attempted+len(batch) >= opt.MaxDeletes {
							break
						}
						batch = append(batch, key)
						if versionPage {
							versionBatch = append(versionBatch, versions[i])
						}
					}
					// This is the sole deletion boundary: revalidate every key against the
					// expected prefix and UTC cutoff immediately before handing it to Store.
					guarded := batch[:0]
					guardedVersions := versionBatch[:0]
					for i, key := range batch {
						if expired, valid := pruneEligible(days, key, cutoff); valid && expired {
							guarded = append(guarded, key)
							if versionPage {
								guardedVersions = append(guardedVersions, versionBatch[i])
							}
						} else {
							malformed(key)
						}
					}
					attempted += len(guarded)
					if opt.DryRun {
						for i, key := range guarded {
							if versionPage {
								v := guardedVersions[i]
								opt.Logf("analytics prune: would delete %q version=%q delete_marker=%t", key, v.VersionID, v.IsDeleteMarker)
							} else {
								opt.Logf("analytics prune: would delete %q", key)
							}
						}
						stats.WouldDelete += len(guarded)
						if versionPage {
							stats.VersionsWouldDelete += len(guarded)
						}
						for _, key := range guarded {
							if !wouldKeys[key] {
								stats.KeysWouldDelete++
								wouldKeys[key] = true
							}
						}
					} else if len(guarded) > 0 {
						if versionPage {
							stats.DeleteCalls++
							err := versionDeletes.DeleteVersions(ctx, guardedVersions)
							var partial *release.VersionDeleteError
							known := err == nil || errors.As(err, &partial)
							for _, v := range guardedVersions {
								if known && (partial == nil || partial.Failed[v] == nil) {
									stats.Deleted++
									stats.VersionsDeleted++
									if !deletedKeys[v.Key] {
										stats.KeysDeleted++
										deletedKeys[v.Key] = true
									}
								}
							}
							if errors.Is(err, release.ErrVersionAccessDenied) {
								permissionFailure("s3:DeleteObjectVersion", err)
								after, versionMarker = "", ""
								continue
							}
							if err != nil {
								fail(err)
							}
						} else if batcher, ok := st.(release.BatchDeleter); ok {
							stats.DeleteCalls++
							err := batcher.DeleteKeys(ctx, guarded)
							if err == nil {
								stats.Deleted += len(guarded)
								for _, key := range guarded {
									if !deletedKeys[key] {
										stats.KeysDeleted++
										deletedKeys[key] = true
									}
								}
							} else {
								var partial *release.BatchDeleteError
								if errors.As(err, &partial) {
									for _, key := range guarded {
										if perKey, failed := partial.Failed[key]; failed {
											opt.Logf("analytics prune: delete %q: %v", key, perKey)
										} else {
											stats.Deleted++
											if !deletedKeys[key] {
												stats.KeysDeleted++
												deletedKeys[key] = true
											}
										}
									}
								}
								fail(err)
							}
						} else {
							for _, key := range guarded {
								stats.DeleteCalls++
								if err := st.Delete(ctx, key); err != nil {
									fail(err)
								} else {
									stats.Deleted++
									if !deletedKeys[key] {
										stats.KeysDeleted++
										deletedKeys[key] = true
									}
								}
							}
						}
					}
					if attempted >= opt.MaxDeletes || stats.Listed >= opt.MaxKeys {
						return stats, nil
					}
					if stop || (versionPage && nextKey == "") || (!versionPage && len(keys) < limit) {
						break
					}
					if versionPage {
						after, versionMarker = nextKey, nextVersion
					} else {
						after = keys[len(keys)-1]
					}
					pageSize = min(pageSize*2, opt.PageSize)
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		fail(err)
		return stats, nil
	}
	stats.NextBox = ""
	return stats, nil
}

func pruneChild(prefix, dir string) (string, bool) {
	rest, ok := strings.CutPrefix(dir, prefix)
	leaf, slash := strings.CutSuffix(rest, "/")
	return leaf, ok && slash && leaf != "." && leaf != ".." && !strings.ContainsAny(leaf, "/\\") && leaf != ""
}

// pruneEligible accepts only one exact date leaf under the supplied days
// prefix. Neither a nested object nor an adjacent family can become a delete.
func pruneEligible(prefix, key string, cutoff time.Time) (expired, valid bool) {
	leaf, ok := strings.CutPrefix(key, prefix)
	if !ok || len(leaf) != len("2006-01-02.json") || !strings.HasSuffix(leaf, ".json") {
		return false, false
	}
	date := strings.TrimSuffix(leaf, ".json")
	d, err := time.Parse("2006-01-02", date)
	if err != nil || d.Format("2006-01-02") != date {
		return false, false
	}
	return d.Before(cutoff), true
}
