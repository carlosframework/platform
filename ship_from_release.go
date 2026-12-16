package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// `carlos ship --from-release <dir>` (#1389 item 1): the target half of
// copying a shipped release from one console to another, and the way to
// declare a released build stateless without building it again. It ships the
// files `carlos releases pull` wrote into dir under the release's own
// version and settings, sends the source's digests as expect_artifacts so
// the console stores those exact bytes or nothing, and checks the digests
// the console answers with. The target console hashes what it receives and
// writes and signs its own manifest; only the artifact digests and the
// release's settings come from the source manifest.

const (
	shipFromReleaseUsage        = "usage: carlos ship --from-release <dir> [--app <a>] [--version <new version> --stateless] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>] [--program-change] [--message <text>]"
	shipFromReleaseNeedsConsole = "carlos ship --from-release needs a console. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then set CARLOS_CONSOLE or run carlos login"
	shipFromReleaseFlagConflict = "--from-release ships the release's own settings, so it cannot be combined with --%s"
	shipFromReleaseNoFileArgs   = "--from-release ships the files in its directory, so it takes no file arguments"
	shipFromReleaseNoManifest   = "%s has no manifest.json. run carlos releases pull first"
	shipFromReleaseFileDiffers  = "%s does not match manifest.json, so nothing was shipped"
	shipFromReleaseDigestDiffer = "the console stored %s with a different digest than the source release. do not promote this version"
	shipFromReleaseDone         = "shipped %s %s from %s. every digest matches the source release"
	shipFromReleaseNoOp         = "already shipped %s %s with identical content, nothing to do"
	shipFromReleasePair         = "--from-release takes --version and --stateless only together. they ship the same files under a new version that keeps no database"
	shipFromReleaseOwnVersion   = "%s is this release's own version, and a shipped version cannot change. give --version a new one"
	shipFromReleaseStateless    = "%s is already stateless. ship it without --version and --stateless"
)

// shipFromReleaseFlags are the flags --from-release may be given with:
// where to ship, and the operator's own say on the ship. Everything else
// is a setting the release already carries.
var shipFromReleaseFlags = map[string]bool{
	"from-release": true, "app": true, "a": true, "account": true, "account-id": true,
	"console": true, "destination": true, "d": true, "message": true, "no-prompt": true,
	"program-change": true,
	// Only together (statelessRelease).
	"version": true, "v": true, "stateless": true,
}

// fromReleaseOpts is runShip's flags as --from-release reads them.
type fromReleaseOpts struct {
	dir, app, console  string
	acctRaw, acctIDRaw *string
	programChange      bool
	messageFlags       mutationMessageFlags
	// version and stateless go together: the release's files and settings
	// under a new version that keeps no database (#1969).
	version   string
	stateless bool
}

// fromReleaseConflicts refuses a flag the release's own settings would
// contradict, the first in name order, then any file argument.
func fromReleaseConflicts(fs *flag.FlagSet) error {
	var other string
	// fs.Visit walks the set flags in name order, so the first is named.
	fs.Visit(func(f *flag.Flag) {
		if other == "" && !shipFromReleaseFlags[f.Name] {
			other = f.Name
		}
	})
	if other != "" {
		return fmt.Errorf(shipFromReleaseFlagConflict, other)
	}
	if fs.NArg() > 0 {
		return errors.New(shipFromReleaseNoFileArgs)
	}
	return nil
}

// statelessRelease is m as --version version --stateless ships it: the same
// files and settings under a new version, declared stateless. A shipped
// version never changes, so the release's own version is refused.
func statelessRelease(m *release.Manifest, version string) (*release.Manifest, error) {
	switch {
	case m.Stateless:
		return nil, fmt.Errorf(shipFromReleaseStateless, m.Version)
	case version == m.Version:
		return nil, fmt.Errorf(shipFromReleaseOwnVersion, version)
	case !release.ValidVersion(version):
		return nil, fmt.Errorf("invalid version %q (allowed: letters, digits, . _ -)", version)
	}
	out := *m
	out.Version, out.Stateless = version, true
	return &out, release.ValidateStateless(&out)
}

// runShipFromRelease is `carlos ship --from-release <dir>`. dir is read and
// every file checked against manifest.json before the console is asked
// anything.
func runShipFromRelease(fs *flag.FlagSet, o fromReleaseOpts) error {
	if err := fromReleaseConflicts(fs); err != nil {
		return err
	}
	again := flagWasSet(fs, "version") || flagWasSet(fs, "stateless")
	if again && (o.version == "" || !o.stateless) {
		return errors.New(shipFromReleasePair)
	}
	sess, err := resolveMode(o.console)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New(shipFromReleaseNeedsConsole)
	}
	m, parts, err := loadReleaseDir(o.dir)
	if err != nil {
		return err
	}
	if again {
		if m, err = statelessRelease(m, o.version); err != nil {
			return err
		}
	}
	printUsing(stdout, sess)
	ctx := context.Background()
	acct := apiAccount(o.acctRaw, o.acctIDRaw)
	if acct.Seg == "" {
		if acct, err = sess.defaultAccount(ctx); err != nil {
			return err
		}
	}
	app := strings.TrimSpace(o.app)
	if app == "" {
		if app, err = sess.defaultApp(ctx, acct, true); err != nil {
			return err
		}
		if app == "" {
			return errors.New(shipFromReleaseUsage)
		}
	}
	message, err := resolveMutationMessage(fs, o.messageFlags)
	if err != nil {
		return err
	}
	res, err := sess.shipFromRelease(ctx, acct, app, m, parts, o.programChange, message)
	if err != nil {
		return err
	}
	if res.NoOp {
		mutedf(stdout, shipFromReleaseNoOp+"\n", app, m.Version)
	} else {
		fmt.Fprintf(stdout, shipFromReleaseDone+"\n", app, m.Version, o.dir)
	}
	if again {
		mutedf(stdout, "%s\n", shipStatelessNote)
	}
	if m.Swap == release.DemandHold {
		mutedf(stdout, shipHoldNote)
	}
	return nil
}

// loadReleaseDir reads dir/manifest.json and checks every file it names
// against its size and sha256. parts maps each artifact key to its file.
func loadReleaseDir(dir string) (*release.Manifest, map[string]string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf(shipFromReleaseNoManifest, dir)
	}
	if err != nil {
		return nil, nil, err
	}
	var m release.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, nil, fmt.Errorf("%s: manifest.json does not parse: %w", dir, err)
	}
	switch m.Kind {
	case "binary", "static", release.KindRootfs:
	default:
		return nil, nil, fmt.Errorf("%s: manifest.json has kind %q, not binary, static or rootfs", dir, m.Kind)
	}
	// An empty version would have the console mint one: the copy would land
	// under a name the source never shipped.
	if m.Version == "" || len(m.Artifacts) == 0 {
		return nil, nil, fmt.Errorf("%s: manifest.json must name a version and at least one file", dir)
	}
	for _, art := range m.Artifacts {
		if !validPulledFile(art.File) {
			return nil, nil, fmt.Errorf("%s: manifest.json names a file %q that cannot be read safely", dir, art.File)
		}
	}
	parts := make(map[string]string, len(m.Artifacts))
	for key, art := range m.Artifacts {
		path := filepath.Join(dir, art.File)
		size, sum, err := hashReleaseFile(path)
		if err != nil {
			return nil, nil, err
		}
		if size != art.Size || sum != art.SHA256 {
			return nil, nil, fmt.Errorf(shipFromReleaseFileDiffers, path)
		}
		parts[key] = path
	}
	return &m, parts, nil
}

// hashReleaseFile is path's length and hex sha256.
func hashReleaseFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// fromReleaseMeta is the ship door's meta part for a copied release: every
// setting the source manifest carries, and its digests as expect_artifacts.
type fromReleaseMeta struct {
	Version         string                     `json:"version"`
	Kind            string                     `json:"kind"`
	Label           string                     `json:"label,omitempty"`
	Notes           string                     `json:"notes,omitempty"`
	Message         string                     `json:"message,omitempty"`
	Capabilities    json.RawMessage            `json:"capabilities,omitempty"`
	ProgramChange   bool                       `json:"program_change,omitempty"`
	Swap            string                     `json:"swap,omitempty"`
	Stateless       bool                       `json:"stateless,omitempty"`
	Mail            string                     `json:"mail,omitempty"`
	Assets          *release.Assets            `json:"assets,omitempty"`
	Processes       json.RawMessage            `json:"processes,omitempty"`
	Hibernate       bool                       `json:"hibernate,omitempty"`
	JIT             bool                       `json:"jit,omitempty"`
	RootfsSize      int64                      `json:"rootfs_size,omitempty"`
	ExpectArtifacts map[string]shippedArtifact `json:"expect_artifacts"`
}

// shippedArtifact is one artifact's digest on the wire, both ways.
type shippedArtifact struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// fromReleaseMetaFor builds m's meta part.
func fromReleaseMetaFor(m *release.Manifest, programChange bool, message string) (fromReleaseMeta, error) {
	meta := fromReleaseMeta{
		Version: m.Version, Kind: m.Kind, Label: m.Label, Notes: m.Notes, Message: message,
		ProgramChange: m.ProgramChange || programChange,
		Swap:          m.Swap, Stateless: m.Stateless, Mail: m.Mail, Assets: m.Assets,
		// Every kind: a binary release carries jit too (#405).
		JIT:             m.JIT,
		ExpectArtifacts: make(map[string]shippedArtifact, len(m.Artifacts)),
	}
	for k, a := range m.Artifacts {
		meta.ExpectArtifacts[k] = shippedArtifact{SHA256: a.SHA256, Size: a.Size}
	}
	if m.Capabilities != nil {
		b, err := json.Marshal(m.Capabilities)
		if err != nil {
			return meta, err
		}
		meta.Capabilities = b
	}
	if m.IsRootfs() {
		b, err := json.Marshal(m.Processes)
		if err != nil {
			return meta, err
		}
		meta.Processes = b
		meta.Hibernate = m.Hibernate
		meta.RootfsSize = m.Artifacts[release.RootfsArtifactKey].Size
	}
	return meta, nil
}

// shipFromRelease uploads a pulled release: the meta part, then one file
// part per artifact in key order. On success it checks every echo a plain
// ship checks, then that the console stored exactly the source's digests.
func (s *apiSession) shipFromRelease(ctx context.Context, a apiAcct, app string, m *release.Manifest, parts map[string]string, programChange bool, message string) (apiShipResult, error) {
	meta, err := fromReleaseMetaFor(m, programChange, message)
	if err != nil {
		return apiShipResult{}, err
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return apiShipResult{}, err
	}
	limit := shipTimeout
	if m.IsRootfs() {
		limit = shipRootfsTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	keys := make([]string, 0, len(parts))
	for k := range parts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	status, body, err := s.c.doMultipart(ctx, apiPath(a, app, "/releases"), func(mw *multipart.Writer) error {
		metaPart, err := mw.CreateFormField("meta")
		if err != nil {
			return err
		}
		if _, err := metaPart.Write(metaJSON); err != nil {
			return err
		}
		for _, k := range keys {
			if err := writeFilePart(mw, k, parts[k]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return apiShipResult{}, err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		err := apiErrorFromBody(status, body)
		if m.IsRootfs() && status == http.StatusBadRequest && err.Error() == shipOldConsoleKind {
			return apiShipResult{}, errShipRootfsOldConsole
		}
		return apiShipResult{}, err
	}
	out, err := checkFromReleaseAnswer(m, body)
	if err != nil {
		return apiShipResult{}, err
	}
	return apiShipResult{NoOp: status == http.StatusOK, Version: out.Version, BuildProbe: out.BuildProbe}, nil
}

// fromReleaseAnswer is the part of a ship answer a copied release reads.
type fromReleaseAnswer struct {
	Version    string          `json:"version"`
	BuildProbe string          `json:"build_probe"`
	Assets     *release.Assets `json:"assets"`
}

// checkFromReleaseAnswer checks a successful ship answer for m: every echo
// a plain ship checks, the asset folders, then the stored digests.
func checkFromReleaseAnswer(m *release.Manifest, body []byte) (fromReleaseAnswer, error) {
	var out fromReleaseAnswer
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("ship: malformed response: %w", err)
	}
	var assets []string
	var sizes []int
	if m.Assets != nil {
		assets, sizes = m.Assets.Paths, m.Assets.Sizes
	}
	for _, err := range []error{
		checkCapabilitiesEcho(m.Capabilities, body),
		checkStatelessEcho(m.Stateless, body),
		checkMailEcho(m.Mail, body),
		checkSwapEcho(m.Swap, body),
		checkAssetsEcho(assets, sizes, out.Assets),
		compareShippedArtifacts(m.Artifacts, body),
	} {
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// compareShippedArtifacts refuses a ship answer whose artifacts differ from
// want in any key, digest or size, the first in key order. A console that
// answers with no artifacts at all is refused too: nothing says what it
// stored.
func compareShippedArtifacts(want map[string]release.Artifact, body []byte) error {
	var got struct {
		Artifacts map[string]shippedArtifact `json:"artifacts"`
	}
	_ = json.Unmarshal(body, &got)
	keys := make([]string, 0, len(want)+len(got.Artifacts))
	for k := range want {
		keys = append(keys, k)
	}
	for k := range got.Artifacts {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		w, wok := want[k]
		g, gok := got.Artifacts[k]
		if !wok || !gok || g.SHA256 != w.SHA256 || g.Size != w.Size {
			return fmt.Errorf(shipFromReleaseDigestDiffer, k)
		}
	}
	return nil
}
