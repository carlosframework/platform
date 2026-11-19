package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var (
	// errNoGPGV is a lock run on a machine that cannot check signatures.
	errNoGPGV = errors.New("gpgv is required to verify Debian's signatures")
	// errBadRelease is a suite's release file that Debian's keys do not
	// vouch for, or that does not describe the requested snapshot.
	errBadRelease = errors.New("unauthenticated release")
)

const (
	clearsignHeader = "-----BEGIN PGP SIGNED MESSAGE-----"
	signatureHeader = "-----BEGIN PGP SIGNATURE-----"
	signatureFooter = "-----END PGP SIGNATURE-----"

	packagesIndex = "main/binary-arm64/Packages.xz"
	// maxIndexBytes bounds a Packages.xz before its size is compared with
	// the release's.
	maxIndexBytes = 256 << 20
)

// verifyInRelease checks a clearsigned InRelease with gpgv against the
// keyring and returns only the bytes the signature covers.
func verifyInRelease(ctx context.Context, keyring string, data []byte) ([]byte, error) {
	if err := checkClearsignShape(data); err != nil {
		return nil, err
	}
	keyring, err := filepath.Abs(keyring)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "mediaimage-gpgv-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		return nil, err
	}
	input, output := filepath.Join(dir, "InRelease"), filepath.Join(dir, "signed")
	if err := os.WriteFile(input, data, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "gpgv", "--homedir", home, "--keyring", keyring, "--status-fd", "1", "--output", output, input)
	// The exit status is not the verdict: gpgv also fails when one of
	// several signatures comes from a key outside the keyring, which is how
	// a new archive key first appears. The status lines decide.
	status, runErr := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var execErr *exec.Error
	if errors.As(runErr, &execErr) {
		return nil, fmt.Errorf("%w: %w", errNoGPGV, runErr)
	}
	if err := checkGPGVStatus(status); err != nil {
		return nil, err
	}
	signed, err := os.ReadFile(output)
	if err != nil {
		return nil, fmt.Errorf("%w: gpgv wrote no signed content", errBadRelease)
	}
	return signed, nil
}

// checkClearsignShape refuses a file with anything outside one signed
// message, so unsigned text can never be read as part of the release.
func checkClearsignShape(data []byte) error {
	text := string(data)
	if !strings.HasPrefix(text, clearsignHeader+"\n") ||
		strings.Count(text, clearsignHeader) != 1 || strings.Count(text, signatureHeader) != 1 {
		return fmt.Errorf("%w: not one clearsigned message", errBadRelease)
	}
	_, tail, ok := strings.Cut(text, signatureFooter)
	if !ok || strings.TrimSpace(tail) != "" {
		return fmt.Errorf("%w: text after the signature", errBadRelease)
	}
	return nil
}

// checkGPGVStatus accepts a release with at least one good signature from
// a key in the keyring and no bad one.
func checkGPGVStatus(status []byte) error {
	good, valid := false, false
	for _, line := range strings.Split(string(status), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "[GNUPG:]" {
			continue
		}
		switch fields[1] {
		case "BADSIG":
			return fmt.Errorf("%w: a signature does not match", errBadRelease)
		case "GOODSIG":
			good = true
		case "VALIDSIG":
			valid = true
		}
	}
	if !good || !valid {
		return fmt.Errorf("%w: no good signature from a Debian archive key", errBadRelease)
	}
	return nil
}

// indexHash is one file a release vouches for.
type indexHash struct {
	sum  string
	size int64
}

// release is the authenticated content of an InRelease.
type release struct {
	codename         string
	date, validUntil time.Time
	files            map[string]indexHash
}

// parseRelease reads signed release content.
func parseRelease(content []byte) (release, error) {
	var r release
	count := 0
	err := stanzas(bytes.NewReader(content), func(fields map[string]string) error {
		count++
		r.codename = fields["Codename"]
		var err error
		if r.date, err = parseReleaseTime(fields["Date"]); err != nil {
			return fmt.Errorf("%w: Date: %w", errBadRelease, err)
		}
		if until := fields["Valid-Until"]; until != "" {
			if r.validUntil, err = parseReleaseTime(until); err != nil {
				return fmt.Errorf("%w: Valid-Until: %w", errBadRelease, err)
			}
		}
		r.files = map[string]indexHash{}
		list := strings.Fields(fields["SHA256"])
		if len(list)%3 != 0 {
			return fmt.Errorf("%w: the SHA256 list is damaged", errBadRelease)
		}
		for i := 0; i < len(list); i += 3 {
			size, err := strconv.ParseInt(list[i+1], 10, 64)
			if err != nil || !sha256Pattern.MatchString(list[i]) {
				return fmt.Errorf("%w: the SHA256 list is damaged", errBadRelease)
			}
			r.files[list[i+2]] = indexHash{sum: list[i], size: size}
		}
		return nil
	})
	if err != nil {
		return release{}, err
	}
	if count != 1 {
		return release{}, fmt.Errorf("%w: not one release stanza", errBadRelease)
	}
	return r, nil
}

func parseReleaseTime(value string) (time.Time, error) {
	t, err := time.Parse(time.RFC1123, value)
	if err != nil {
		return time.Parse(time.RFC1123Z, value)
	}
	return t, nil
}

// checkFor refuses a release that is not this suite's at this snapshot.
//
// Validity is judged at the snapshot's time, never the wall clock: a
// snapshot is history, so its release has usually passed Valid-Until by the
// time anyone reads it. That is the only allowance. The release must still
// have been valid at the snapshot, and gpgv still judges the signing key
// as it stands today.
func (r release) checkFor(suite string, snapshot time.Time) error {
	if r.codename != suite {
		return fmt.Errorf("%w: the release is %q, want %q", errBadRelease, r.codename, suite)
	}
	if r.date.After(snapshot) {
		return fmt.Errorf("%w: %s is dated after the snapshot", errBadRelease, suite)
	}
	if !r.validUntil.IsZero() && r.validUntil.Before(snapshot) {
		return fmt.Errorf("%w: %s had expired at the snapshot", errBadRelease, suite)
	}
	return nil
}

// readBounded reads a URL into memory, at most limit bytes and one more.
func readBounded(ctx context.Context, target string, limit int64) ([]byte, error) {
	body, err := httpGet(ctx, target)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(io.LimitReader(body, limit+1))
}

// fetchPackages downloads one suite's index and parses it only after
// Debian's signature has vouched for the release and the release for the
// index's exact bytes.
func fetchPackages(ctx context.Context, origin, suite, keyring string, snapshot time.Time) ([]debPackage, error) {
	var packages []debPackage
	err := withRetry(ctx, func() error {
		data, err := readBounded(ctx, origin+"dists/"+suite+"/InRelease", maxManifestBytes)
		if err != nil {
			return err
		}
		signed, err := verifyInRelease(ctx, keyring, data)
		if err != nil {
			return err
		}
		rel, err := parseRelease(signed)
		if err != nil {
			return err
		}
		if err := rel.checkFor(suite, snapshot); err != nil {
			return err
		}
		want, ok := rel.files[packagesIndex]
		if !ok || want.size > maxIndexBytes {
			return fmt.Errorf("%w: %s does not list %s", errBadRelease, suite, packagesIndex)
		}
		index, err := readBounded(ctx, origin+"dists/"+suite+"/"+packagesIndex, want.size)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(index)
		if got := hex.EncodeToString(sum[:]); int64(len(index)) != want.size || got != want.sum {
			return fmt.Errorf("%w: %s %s is not the file its release names", errBadHash, suite, packagesIndex)
		}
		xz, err := xzReader(ctx, bytes.NewReader(index))
		if err != nil {
			return err
		}
		defer xz.Close()
		packages, err = parsePackages(xz, origin)
		return err
	})
	return packages, err
}
