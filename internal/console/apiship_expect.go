package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// A release copied from one console to another (#1389 item 1) carries the
// digests it was copied with, in the meta part's expect_artifacts. The door
// refuses an upload whose bytes differ from them, so the target stores the
// exact bytes the source tested or nothing at all. A ship without the field
// behaves exactly as before.

// shipExpect is one artifact's expected digest and length.
type shipExpect struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

var shipExpectSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// checkShipExpectShape refuses an expect_artifacts the release's kind could
// never satisfy, before any part is read. nil when expect is nil.
func checkShipExpectShape(kind string, expect map[string]shipExpect, rootfsSize int64) error {
	if expect == nil {
		return nil
	}
	maxKeys, valid := apiShipMaxPartsBinary, targetRe.MatchString
	switch kind {
	case "static":
		maxKeys, valid = apiShipMaxPartsStatic, func(k string) bool { return k == "site.tar.gz" }
	case release.KindRootfs:
		maxKeys, valid = 1, func(k string) bool { return k == release.RootfsArtifactKey }
	}
	for i, key := range sortedExpectKeys(expect) {
		if !valid(key) || i >= maxKeys {
			return fmt.Errorf("the copied release names an invalid artifact %s for a %s release", key, kind)
		}
		e := expect[key]
		if !shipExpectSHA256.MatchString(e.SHA256) || e.Size <= 0 {
			return fmt.Errorf("the copied release's %s artifact needs a 64-character SHA-256 value and a size above zero", key)
		}
		if kind == release.KindRootfs && e.Size != rootfsSize {
			return fmt.Errorf("the copied release's %s artifact is %d bytes, but its rootfs is %d bytes", key, e.Size, rootfsSize)
		}
	}
	return nil
}

// checkShipExpected refuses an upload whose artifacts differ from expect,
// before anything is stored. Keys are checked in sorted order over both
// maps; the first failure wins. nil when expect is nil.
func checkShipExpected(expect map[string]shipExpect, got map[string]release.Artifact) error {
	if expect == nil {
		return nil
	}
	keys := sortedExpectKeys(expect)
	for k := range got {
		if _, ok := expect[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		e, expected := expect[k]
		a, sent := got[k]
		switch {
		case !sent:
			return fmt.Errorf("the copied release's %s artifact was not sent, so nothing was stored", k)
		case !expected:
			return fmt.Errorf("the upload included unexpected artifact %s, so nothing was stored", k)
		case a.SHA256 != e.SHA256 || a.Size != e.Size:
			return fmt.Errorf("artifact %s does not match the source release, so nothing was stored", k)
		}
	}
	return nil
}

func sortedExpectKeys(expect map[string]shipExpect) []string {
	keys := make([]string, 0, len(expect))
	for k := range expect {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// refuseShipPreflight runs the checks a ship makes before any part is read:
// the expect_artifacts shape, then the app's kind and hibernation, which a
// first ship fixes. A release of another kind, or a rootfs release with the
// other hibernation, is refused here. The kind check is advisory:
// release.Ship and release.ShipSpooled repeat it at publication, which is
// what decides a race between two first ships. It writes the refusal and
// returns true when the ship must stop.
func (s *Server) refuseShipPreflight(w http.ResponseWriter, r *http.Request, acct *Account, app, ver string, meta shipMeta) bool {
	if err := checkShipExpectShape(meta.Kind, meta.ExpectArtifacts, meta.RootfsSize); err != nil {
		refuseUnread(w, http.StatusBadRequest, err.Error())
		return true
	}
	kctx, kcancel := context.WithTimeout(r.Context(), 20*time.Second)
	stub := release.Manifest{App: app, Version: ver, Kind: meta.Kind, Hibernate: meta.Hibernate}
	kerr := release.CheckShipKind(kctx, s.cfg.Releases, acct.Sqid, &stub)
	kcancel()
	if kerr == nil {
		return false
	}
	if msg, ok := shipKindConflict(kerr); ok {
		refuseUnread(w, http.StatusConflict, msg)
		return true
	}
	log.Printf("console: api ship %s/%s %s: kind check: %v", acct.Sqid, app, ver, kerr)
	refuseUnread(w, http.StatusServiceUnavailable, shipKindUnchecked)
	return true
}

// refuseShipUpload refuses a ship with no artifact parts, or whose artifacts
// differ from expect, before anything is stored. It writes the refusal and
// returns true when the ship must stop.
func refuseShipUpload(w http.ResponseWriter, files map[string][]byte, expect map[string]shipExpect, got map[string]release.Artifact) bool {
	if len(files) == 0 {
		jsonError(w, http.StatusBadRequest, "no artifact parts in the upload")
		return true
	}
	if err := checkShipExpected(expect, got); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return true
	}
	return false
}
