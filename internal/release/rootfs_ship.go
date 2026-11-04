package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"os"
	"strings"
	"time"
)

// An app's kind and hibernation are fixed by its first ship (rootfs apps
// Plan 1, spec §5.0). A rootfs app takes only rootfs releases and a binary
// or static app never takes one; a rootfs app's releases all hibernate or
// are all always on. JIT is per release and is no part of the kind
// (deviation 11).
//
// Two things speak for an app's kind: its newest readable release (AppKind)
// and, before any release is published, the kind marker its first ship
// wrote create-only (AppKindMarker). The marker is what makes two first
// ships of different kinds safe: both may read an empty app, only one
// create-only put of the marker wins, and the loser is refused before it
// writes a byte (deviation 10).

// AppKindInfo is an app's kind as its releases tell it. Kind == "" means the
// app has no readable release.
type AppKindInfo struct {
	Kind, Version string
	Hibernate     bool
}

// AppKind is the one reader of an app's kind from its releases (deviation 5):
// the newest readable, valid manifest among every version the store lists,
// newest first. A missing manifest (an in-flight or interrupted ship) is
// skipped, and so is one that does not decode or validate (logged); a store
// error is returned, so a caller fails closed. The scan is bounded by the
// store's listing and not by a count of candidates: with a cap, twenty
// interrupted ships over a binary release would hide it and let a rootfs
// ship change the app's kind (final review finding 1). In the ordinary case
// the newest version has a valid manifest and one read decides.
func AppKind(ctx context.Context, s Store, acct, app string) (AppKindInfo, error) {
	info, _, err := appKind(ctx, s, acct, app)
	return info, err
}

// appKind is AppKind that also counts the manifests it skipped because they
// exist but do not decode or validate, so the first-ship rule can tell an
// app with no release from one whose releases cannot be read (preflight
// 2.3c, as refined by the controller). A version with no manifest object at
// all (artifacts only: a ship that died before publishing, since the manifest
// is written last) is not a release and is not counted.
func appKind(ctx context.Context, s Store, acct, app string) (AppKindInfo, int, error) {
	vers, _, err := VersionCandidates(ctx, s, acct, app, math.MaxInt)
	if err != nil {
		return AppKindInfo{}, 0, err
	}
	unreadable := 0
	for _, v := range vers {
		raw, _, err := GetQualified(ctx, s, ManifestKey(acct, app, v))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return AppKindInfo{}, unreadable, err
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			log.Printf("app kind: manifest %s/%s: decode error: %v", app, v, err)
			unreadable++
			continue
		}
		if err := validateManifest(&m); err != nil {
			log.Printf("app kind: manifest %s/%s: validation error: %v", app, v, err)
			unreadable++
			continue
		}
		if m.App != app || m.Version != v {
			log.Printf("app kind: manifest %s/%s: declares wrong app/version", app, v)
			unreadable++
			continue
		}
		return AppKindInfo{Kind: m.Kind, Version: m.Version, Hibernate: m.Hibernate}, unreadable, nil
	}
	return AppKindInfo{}, unreadable, nil
}

// EstablishedKind is AppKind, and when the app has no readable release, the
// kind its first ship fixed in the marker: the reader for a door that must
// honour a first ship whose publication is not complete (Plan 4's instance
// create, placement and first-rootfs-ship refusal). A marker that cannot be
// believed is an error.
func EstablishedKind(ctx context.Context, s Store, acct, app string) (AppKindInfo, error) {
	info, err := AppKind(ctx, s, acct, app)
	if err != nil || info.Kind != "" {
		return info, err
	}
	mk, err := readAppKindMarker(ctx, s, acct, app)
	if err != nil || mk == nil {
		return AppKindInfo{}, err
	}
	return AppKindInfo{Kind: mk.Kind, Version: mk.Version, Hibernate: mk.Hibernate}, nil
}

// KindConflictError refuses a release whose kind is not the app's: a rootfs
// release to a binary or static app, or the reverse. Have and HaveVersion are
// the app's (its newest release, or with FirstShip the ship that fixed its
// kind, which may not have published); Want is the refused release's kind.
type KindConflictError struct {
	App, Have, HaveVersion, Want string
	FirstShip                    bool
}

func (e *KindConflictError) Error() string {
	switch {
	case e.Want == KindRootfs && e.FirstShip:
		return fmt.Sprintf("%s's first ship, %s, made it an app for %s releases, so it cannot take a rootfs release. ship rootfs releases to an app of their own, made with carlos apps create", e.App, e.HaveVersion, e.Have)
	case e.Want == KindRootfs:
		return fmt.Sprintf("%s ships %s releases (%s is one), so it cannot take a rootfs release. ship rootfs releases to an app of their own, made with carlos apps create", e.App, e.Have, e.HaveVersion)
	case e.FirstShip:
		return fmt.Sprintf("%s's first ship, %s, made it an app for rootfs releases, so it cannot take a %s release. ship that release to another app", e.App, e.HaveVersion, e.Want)
	default:
		return fmt.Sprintf("%s ships rootfs releases (%s is one), so it cannot take a %s release. ship that release to another app", e.App, e.HaveVersion, e.Want)
	}
}

// HibernateConflictError refuses a rootfs release whose hibernation is not
// the app's. Hibernate is the app's setting (the refused release asks for
// the other); HaveVersion and FirstShip are as in KindConflictError.
type HibernateConflictError struct {
	App, HaveVersion     string
	Hibernate, FirstShip bool
}

func (e *HibernateConflictError) Error() string {
	switch {
	case e.Hibernate && e.FirstShip:
		return fmt.Sprintf("%s's first ship, %s, made its rootfs releases hibernate, so this release must too. ship it with --hibernate, or use a new app", e.App, e.HaveVersion)
	case e.Hibernate:
		return fmt.Sprintf("%s's rootfs releases hibernate (%s is one), so this release must too. ship it with --hibernate, or use a new app", e.App, e.HaveVersion)
	case e.FirstShip:
		return fmt.Sprintf("%s's first ship, %s, made its rootfs releases always on, so this release cannot opt into hibernation. ship it without --hibernate, or use a new app", e.App, e.HaveVersion)
	default:
		return fmt.Sprintf("%s's rootfs releases are always on (%s is one), so this release cannot opt into hibernation. ship it without --hibernate, or use a new app", e.App, e.HaveVersion)
	}
}

// AppKindMarker is the kind an app's first ship fixed, written create-only
// at AppKindMarkerKey before that ship's first artifact and never rewritten
// (deviation 10). Kind, Hibernate and Version are the first ship's
// manifest's. The app's purge deletes it with the rest of the app's prefix.
type AppKindMarker struct {
	Schema    int       `json:"schema"`
	Account   string    `json:"account"`
	App       string    `json:"app"`
	Kind      string    `json:"kind"`
	Hibernate bool      `json:"hibernate,omitempty"`
	Version   string    `json:"version"`
	CreatedAt time.Time `json:"created_at"`
}

// AppKindMarkerKey is where an app's kind marker lives in the bucket.
func AppKindMarkerKey(acct, app string) string { return appPrefix(acct, app) + "kind.json" }

// errAppKindUnreadable refuses a first ship to an app that has manifests but
// none readable, and no marker: its kind is unknown, so no ship may fix it
// (preflight 2.3c). The console answers it as any other
// failure to check the app's releases.
var errAppKindUnreadable = errors.New("the app has release manifests but none is readable, so its kind is unknown")

// ErrAppKindCheck marks a kind check that could not be made: a store error,
// an app whose manifests cannot be read, a marker that cannot be believed.
// It is no refusal of the release, so a door answers it as a failure to
// check the app's releases (RFS-1-C79), never with this text.
var ErrAppKindCheck = errors.New("ship: app kind")

func validMarkerKind(kind string) bool {
	return kind == "binary" || kind == "static" || kind == KindRootfs
}

// ReadAppKindMarker is readAppKindMarker for a box's reconcile pass, which
// reads the marker alone (one GET) before it mints a row for a record with
// no runtime (whole-branch review P1-2): the marker is create-only and
// never rewritten, and every rootfs app's first ship wrote one.
func ReadAppKindMarker(ctx context.Context, s Store, acct, app string) (*AppKindMarker, error) {
	return readAppKindMarker(ctx, s, acct, app)
}

// readAppKindMarker reads and validates an app's kind marker. (nil, nil)
// when absent. A body that does not decode strictly, has another schema,
// names another account or app, or carries no valid kind or version is an
// error: a kind check never skips a marker it cannot believe.
func readAppKindMarker(ctx context.Context, s Store, acct, app string) (*AppKindMarker, error) {
	body, _, err := s.Get(ctx, AppKindMarkerKey(acct, app))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read kind marker for %s/%s: %w", acct, app, err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var mk AppKindMarker
	if err := dec.Decode(&mk); err != nil {
		return nil, fmt.Errorf("kind marker for %s/%s: %v", acct, app, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("kind marker for %s/%s: trailing data", acct, app)
	}
	switch {
	case mk.Schema != 1:
		return nil, fmt.Errorf("kind marker for %s/%s: unsupported schema %d", acct, app, mk.Schema)
	case mk.Account != acct || mk.App != app:
		return nil, fmt.Errorf("kind marker at %s names %s/%s", AppKindMarkerKey(acct, app), mk.Account, mk.App)
	case !validMarkerKind(mk.Kind) || !ValidVersion(mk.Version):
		return nil, fmt.Errorf("kind marker for %s/%s: invalid kind %q or version %q", acct, app, mk.Kind, mk.Version)
	}
	return &mk, nil
}

// kindRefusal compares a release with the app's kind: rootfs-ness first,
// then, between rootfs releases, hibernation. binary and static are one
// family here, as they were before rootfs existed.
func kindRefusal(m *Manifest, have, haveVersion string, haveHibernate, first bool) error {
	if (have == KindRootfs) != (m.Kind == KindRootfs) {
		return &KindConflictError{App: m.App, Have: have, HaveVersion: haveVersion, Want: m.Kind, FirstShip: first}
	}
	if have == KindRootfs && haveHibernate != m.Hibernate {
		return &HibernateConflictError{App: m.App, HaveVersion: haveVersion, Hibernate: haveHibernate, FirstShip: first}
	}
	return nil
}

// shipKindState is what a kind check reads, once: the app's newest readable
// release, how many manifests exist but could not be read, and the marker
// when the release
// does not decide.
type shipKindState struct {
	info       AppKindInfo
	unreadable int
	marker     *AppKindMarker
}

func readShipKindState(ctx context.Context, s Store, acct string, m *Manifest) (shipKindState, error) {
	info, unreadable, err := appKind(ctx, s, acct, m.App)
	if err != nil {
		return shipKindState{}, err
	}
	st := shipKindState{info: info, unreadable: unreadable}
	if info.Kind != "" && info.Version != m.Version {
		return st, nil
	}
	st.marker, err = readAppKindMarker(ctx, s, acct, m.App)
	return st, err
}

// decide answers the refusal for m, and whether m is the app's first ship
// (no release, no marker, no unreadable manifest), which must write the marker.
// Another release decides; else the marker does, with no version skip (a
// re-ship of the marker's version as the other kind is still the other
// kind); else the readable release of m's own version does too, so a
// re-ship of it as the other kind or hibernation is refused here, before a
// byte is written, rather than by the manifest's immutability after the
// image has streamed (an identical re-ship passes); else an app with a
// manifest that exists but cannot be read is refused (preflight 2.3c).
func (st shipKindState) decide(m *Manifest) (first bool, err error) {
	switch {
	case st.info.Kind != "" && st.info.Version != m.Version:
		return false, kindRefusal(m, st.info.Kind, st.info.Version, st.info.Hibernate, false)
	case st.marker != nil:
		return false, kindRefusal(m, st.marker.Kind, st.marker.Version, st.marker.Hibernate, true)
	case st.info.Kind != "":
		return false, kindRefusal(m, st.info.Kind, st.info.Version, st.info.Hibernate, false)
	case st.unreadable > 0:
		return false, errAppKindUnreadable
	}
	return true, nil
}

// CheckShipKind reports whether m may ship to its app as far as kind and
// hibernation go: a KindConflictError, a HibernateConflictError, a store
// error (wrapped), or nil. It writes nothing; the door runs it before
// taking a body, and publication runs establishShipKind, which is
// authoritative.
func CheckShipKind(ctx context.Context, s Store, acct string, m *Manifest) error {
	_, err := checkShipKind(ctx, s, acct, m)
	return err
}

// checkShipKind is CheckShipKind that also reports whether m is the app's
// first ship.
func checkShipKind(ctx context.Context, s Store, acct string, m *Manifest) (first bool, err error) {
	st, err := readShipKindState(ctx, s, acct, m)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrAppKindCheck, err)
	}
	first, err = st.decide(m)
	if errors.Is(err, errAppKindUnreadable) {
		return false, fmt.Errorf("%w: %w", ErrAppKindCheck, err)
	}
	return first, err
}

// establishShipKind is the kind check at publication. It refuses as
// CheckShipKind does, returning a conflict unwrapped so its Error() is the
// deck sentence, and for the app's first ship puts the marker create-only.
// Losing that put means another first ship won: its marker is read and
// compared, so a ship of the other kind is refused before it writes a byte.
// Apps whose history predates the marker never get one: their manifests
// already fix their kind.
func establishShipKind(ctx context.Context, s Store, acct string, m *Manifest) error {
	if !ValidAccount(acct) || !ValidApp(m.App) || !ValidVersion(m.Version) || m.Version == "dev" || !validMarkerKind(m.Kind) {
		return fmt.Errorf("%w: invalid account %q, app %q, version %q or kind %q", ErrAppKindCheck, acct, m.App, m.Version, m.Kind)
	}
	first, err := checkShipKind(ctx, s, acct, m)
	if err != nil || !first {
		return err
	}
	body, err := json.Marshal(AppKindMarker{Schema: 1, Account: acct, App: m.App, Kind: m.Kind,
		Hibernate: m.Hibernate, Version: m.Version, CreatedAt: time.Now().UTC()})
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, AppKindMarkerKey(acct, m.App), body, "")
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrCASConflict) {
		return fmt.Errorf("%w: %w", ErrAppKindCheck, err)
	}
	mk, err := readAppKindMarker(ctx, s, acct, m.App)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAppKindCheck, err)
	}
	if mk == nil {
		return fmt.Errorf("%w: the kind marker conflicted and then could not be found", ErrAppKindCheck)
	}
	return kindRefusal(m, mk.Kind, mk.Version, mk.Hibernate, true)
}

// EstablishFirstKind is establishShipKind for a caller that fixes an app's
// first kind inside its own mutation boundary before a slow publication
// (Plan 4 Task 5). The publication that follows runs establishShipKind
// again, finds the marker of its own kind and passes; nothing is written
// twice.
func EstablishFirstKind(ctx context.Context, s Store, acct string, m *Manifest) error {
	return establishShipKind(ctx, s, acct, m)
}

// IsRootfsArtifactKey reports whether key is exactly a release's rootfs
// image: apps/<acct>/<app>/releases/<version>/rootfs.squashfs, each part
// valid. The claim boundary streams a create-only put of such a key.
func IsRootfsArtifactKey(key string) bool {
	p := strings.Split(key, "/")
	return len(p) == 6 && p[0] == "apps" && p[3] == "releases" && p[5] == RootfsArtifactFile &&
		ValidAccount(p[1]) && ValidApp(p[2]) && ValidVersion(p[4])
}

// ManifestGate admits the small manifest publication after artifact upload.
// Its returned context bounds publication and its release function runs after
// the immutable manifest write. Callers without a gate retain the old path.
type ManifestGate func(context.Context, *Manifest) (context.Context, func(), error)

// claimRawShipSpooled is claimRawShip over files on disk, for an image too
// large to hold in memory: paths maps each artifact key to a local file.
// The same checks, then each file hashed and sized by streaming it once,
// the kind established before the first write, each artifact streamed
// create-only, and the manifest last.
func claimRawShipSpooled(ctx context.Context, s Store, acct string, m Manifest, paths map[string]string, gates ...ManifestGate) error {
	if !ValidAccount(acct) {
		return fmt.Errorf("ship: invalid account %q", acct)
	}
	m.Schema = 1
	if m.Swap != "" && m.Swap != DemandHold {
		return fmt.Errorf("ship: swap %q: a release can demand %q or nothing", m.Swap, DemandHold)
	}
	m.Artifacts = maps.Clone(m.Artifacts)
	for k, a := range m.Artifacts {
		p, ok := paths[k]
		if !ok {
			return fmt.Errorf("ship: manifest artifact %q has no file", k)
		}
		sum, size, err := hashSpooledFile(p)
		if err != nil {
			return fmt.Errorf("ship: artifact %q: %w", k, err)
		}
		if a.SHA256 != "" && a.SHA256 != sum {
			return fmt.Errorf("ship: artifact %q sha256 mismatch (manifest %s, bytes %s)", k, a.SHA256, sum)
		}
		a.SHA256, a.Size = sum, size
		if a.File == "" {
			a.File = k
		}
		m.Artifacts[k] = a
	}
	for k := range paths {
		if _, ok := m.Artifacts[k]; !ok {
			return fmt.Errorf("ship: file %q has no manifest artifact entry", k)
		}
	}
	if err := validateManifest(&m); err != nil {
		return fmt.Errorf("ship: %w", err)
	}
	if err := establishShipKind(ctx, s, acct, &m); err != nil {
		return err
	}
	for k, a := range m.Artifacts {
		if err := putImmutableFrom(ctx, s, ArtifactKey(acct, m.App, m.Version, a.File), paths[k], a.SHA256, a.Size); err != nil {
			return fmt.Errorf("ship: artifact %s: %w", k, err)
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	for _, gate := range gates {
		var done func()
		ctx, done, err = gate(ctx, &m)
		if err != nil {
			return err
		}
		defer done()
	}
	if err := putImmutableManifest(ctx, s, acct, &m, raw); err != nil {
		return fmt.Errorf("ship: manifest: %w", err)
	}
	return nil
}

// hashSpooledFile streams a spooled file once: its hex sha256 and size.
func hashSpooledFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// putImmutableFrom is putImmutable for a file on disk: a create-only
// streamed put, and on a lost race the existing object streamed through
// sha256, which passes only for the same bytes.
func putImmutableFrom(ctx context.Context, s Store, key, path, sha string, size int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = PutObjectFrom(ctx, s, key, f, size, "")
	if !errors.Is(err, ErrCASConflict) {
		return err
	}
	rc, _, err := OpenObject(ctx, s, key)
	if err != nil {
		return fmt.Errorf("%s exists but is unreadable: %w", key, err)
	}
	defer rc.Close()
	h := sha256.New()
	n, err := io.Copy(h, rc)
	if err != nil {
		return fmt.Errorf("%s exists but is unreadable: %w", key, err)
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != sha {
		return fmt.Errorf("%s already exists with different content. refusing to overwrite an immutable release object", key)
	}
	return nil
}
