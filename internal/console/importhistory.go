package console

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

var releaseEvidence = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)

type importAdmissionKey struct{}
type importAdmission struct {
	accountID int64
	evidence  string
	rec       provision.Record
}

// Both create writers reach this point under the app and hostname locks.
// Never erase the first writer, even for an operator release. The new seed
// ID consumes a release or a rollback in the same conditional write.
func (s *Server) markImport(ctx context.Context, u provision.HostUse, a importAdmission) (markObservation, *doorRefusal) {
	// Keep diagnostics to fixed check classes. Store errors can include
	// private object keys, and an ownership reference is audit data.
	unchecked := func(check string) (markObservation, *doorRefusal) {
		log.Printf("console: import history for %s: could not check %s", u.Host, check)
		return markObservation{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostUnchecked(u.Host)}
	}
	refused := func(check string) (markObservation, *doorRefusal) {
		log.Printf("console: import history for %s: refused (%s)", u.Host, check)
		msg := msgHostUsed(u.Host)
		if a.evidence != "" {
			msg = "Could not release " + u.Host + " for import. Check the hostname history and any remaining data in the home region."
		}
		return markObservation{}, &doorRefusal{Status: http.StatusConflict, Msg: msg}
	}
	life, err := s.store.AppLifeContext(ctx, a.accountID, u.App)
	if err != nil || life == nil || life.Lifetime == "" || life.Trashed() {
		return unchecked("app lifetime")
	}
	rec, seed := a.rec, a.rec.Seed
	input, _ := json.Marshal([]string{u.Account, u.App, life.Lifetime, u.Host, rec.Environment, rec.Region, seed.Replaces, seed.SHA256, fmt.Sprint(seed.Bytes)})
	attempt := &provision.ImportUse{ID: seed.ID, Fingerprint: fmt.Sprintf("%x", sha256.Sum256(input))}
	key := provision.HostsUsedKey(u.Host)
	if key == "" || !seed.CheckStorage || !s.hostsActive() {
		return refused("history inactive")
	}
	raw, etag, err := s.cfg.Releases.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		if a.evidence != "" {
			return refused("no history")
		}
		u.Import = attempt
		fresh, err := provision.MarkHostUsed(ctx, s.cfg.Releases, u)
		if err != nil {
			return unchecked("mark creation")
		}
		if !fresh {
			return refused("concurrent mark")
		}
		return markObservation{active: true, fresh: true, result: markPass}, nil
	}
	if err != nil {
		return unchecked("history read")
	}
	var old provision.HostUse
	if err := json.Unmarshal(raw, &old); err != nil {
		return unchecked("history decoding")
	}
	if old.Host != u.Host || etag == "" {
		return refused("invalid mark")
	}
	prev := old.Import
	if prev != nil && (!prev.RolledBack || !seeds.ValidID(prev.ID) || !sha256Hex.MatchString(prev.Fingerprint)) {
		return refused("no completed rollback")
	}
	if a.evidence == "" {
		if prev == nil || prev.Fingerprint != attempt.Fingerprint {
			return refused("no matching retry")
		}
		attempt.Evidence, attempt.ReleasedBy, attempt.ReleasedAt = prev.Evidence, prev.ReleasedBy, prev.ReleasedAt
	} else {
		// An operator may bind a changed snapshot after rollback. An exact
		// retry keeps its existing authority and must omit the release flag.
		if prev != nil && prev.Fingerprint == attempt.Fingerprint {
			return refused("already bound")
		}
		inventory := old.Kind == "inventory" && old.Account == "" && old.App == "" && old.Source != ""
		earlier := old.Kind == "instance" && old.Account == u.Account && old.App == u.App && old.Source == "create"
		if !inventory && !earlier {
			return refused("ineligible history owner")
		}
		now := time.Now().UTC()
		attempt.Evidence, attempt.ReleasedBy, attempt.ReleasedAt = a.evidence, seed.By, &now
	}
	if s.cfg.MovesEnabled || s.cfg.HostClaim || !s.leftoverCheckApplies(rec.Region, rec.Pool) {
		return refused("storage outside home checks")
	}
	rule := &seedProtocolRule{min: seeds.ImportReuseProtocol, belowFloor: "Reusing a hostname needs seeds protocol 5. Ask a system operator to update the seeds floor."}
	if ref := s.seedRegionReadyForEdges(ctx, rec.Region, true, rule, nil); ref != nil {
		log.Printf("console: import history for %s: refused (seeds readiness)", u.Host)
		return markObservation{}, ref
	}
	check, err := s.importNameBlock(ctx, rec)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			check += ": timed out"
		}
		return unchecked(check)
	}
	if check != "" {
		return refused(check)
	}
	old.Import = attempt
	if err := s.putImportMark(ctx, old, etag); err != nil {
		return unchecked("mark update")
	}
	if a.evidence != "" {
		s.auditSystem(seed.By, "import-release", fmt.Sprintf("%s/%s/%s seed %s evidence %s", u.Account, u.App, u.Host, seed.ID, a.evidence))
	}
	return markObservation{active: true, result: markPass}, nil
}

// Check raw keys across all accounts, including trashed apps. A sidecar's
// hostname lives in its body. A record of unknown shape cannot prove absence.
func (s *Server) importNameBlock(ctx context.Context, rec provision.Record) (string, error) {
	host := rec.Host
	pending, err := s.store.PendingForHost(host, "")
	if err != nil || pending != 0 {
		return "pending operations", err
	}
	slot, _, err := provision.ReadHostIncarnation(ctx, s.cfg.Releases, host)
	if err != nil || slot != nil && (slot.State != provision.SlotRetired || slot.Account != rec.Account || slot.App != rec.App) {
		return "hostname slot", err
	}
	keys, err := importRecordKeys(ctx, s.cfg.Releases, host)
	if err != nil {
		return "record listing", err
	}
	for _, k := range keys {
		if !provision.IsRecordKey(k) {
			continue
		}
		if strings.Split(k, "/")[3] != "sidecars" {
			if strings.HasSuffix(k, "/"+host+".json") {
				return "existing record", nil
			}
			continue
		}
		raw, _, err := s.cfg.Releases.Get(ctx, k)
		if err != nil {
			return "sidecar read", err
		}
		var entry struct{ Host string }
		if err := json.Unmarshal(raw, &entry); err != nil {
			return "sidecar decoding", err
		}
		if !provision.ValidHostShape(entry.Host) || entry.Host == host {
			return "sidecar ownership", nil
		}
	}
	clear, err := provision.ImportStorageClear(ctx, s.cfg.SeedData, s.cfg.HibernatePrefix, host, "")
	if err != nil || !clear {
		return "home storage", err
	}
	// Some stores answer whatever the context says. A check that ran out of
	// time says nothing about the name.
	if err := ctx.Err(); err != nil {
		return "name", err
	}
	return "", nil
}

// importRecordKeys lists every key that could be a record at host, under any
// account and app, trashed and unknown ones included: the host's own
// instance record key, and every sidecar key.
//
// It walks apps/ by its directories, because listing it whole returns every
// log chunk and release artifact too. On a busy deployment that is hundreds
// of thousands of keys and far past the door's timeout, so every release
// import was refused (#2084). A store that does not promise the bucket's
// ListDirs shape is still listed whole: read as a bucket, it could show no
// records at all, and the name would look free.
//
// Any listing that fails is an error, never a short list.
func importRecordKeys(ctx context.Context, store release.Store, host string) ([]string, error) {
	if !release.HasBucketListDirs(store) {
		return store.List(ctx, "apps/")
	}
	accounts, err := store.ListDirs(ctx, "apps/")
	if err != nil {
		return nil, err
	}
	apps, err := listEach(ctx, accounts, store.ListDirs)
	if err != nil {
		return nil, err
	}
	prefixes := make([]string, 0, 2*len(apps))
	for _, app := range apps {
		prefixes = append(prefixes, app+"instances/"+host+".json", app+"sidecars/")
	}
	return listEach(ctx, prefixes, store.List)
}

// listEach is every prefix's listing, joined in the prefixes' order, or an
// error if any of them failed.
func listEach(ctx context.Context, prefixes []string, list func(context.Context, string) ([]string, error)) ([]string, error) {
	keys, errs := make([][]string, len(prefixes)), make([]error, len(prefixes))
	forEachLimit(len(prefixes), readConcurrency, func(i int) {
		keys[i], errs[i] = list(ctx, prefixes[i])
	})
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return slices.Concat(keys...), nil
}

func (s *Server) putImportMark(ctx context.Context, u provision.HostUse, etag string) error {
	if etag == "" {
		return errors.New("missing import mark version")
	}
	raw, err := json.Marshal(u)
	if err != nil {
		return err
	}
	_, err = s.cfg.Releases.Put(ctx, provision.HostsUsedKey(u.Host), raw, etag)
	return err
}

func (s *Server) noteImportRollback(ctx context.Context, host, id string) error {
	raw, etag, err := s.cfg.Releases.Get(ctx, provision.HostsUsedKey(host))
	if err != nil {
		return err
	}
	var u provision.HostUse
	if err := json.Unmarshal(raw, &u); err != nil {
		return err
	}
	if u.Host != host || u.Import == nil || u.Import.ID != id || u.Import.RolledBack {
		return nil
	}
	u.Import.RolledBack = true
	return s.putImportMark(ctx, u, etag)
}
