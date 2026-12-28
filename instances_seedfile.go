package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
)

// `carlos instances create --seed-file` (#1139): the new instance's
// database starts as an uploaded file. The begin and the upload ride the
// import door (import{kind:"file"}, PUT .../import?seed=<id>); the seed then
// follows --from's states, so the wait is the same poller. The copy is the
// approved table of docs/superpowers/plans/2026-11-20-fleet-seeded-create.md
// (FS-1 to FS-12, FS-14, FS-17).
const (
	// seedFileMaxBytes is the console's cap on one seed file.
	seedFileMaxBytes = 4 << 30

	cliSeedFileCopyFlag     = "start the new instance from this SQLite database file, at most 4 GiB. Not with --from"        // FS-1
	cliSeedFileCopyBoth     = "use --seed-file or --from, not both"                                                          // FS-2
	cliSeedFileCopyRead     = "could not read %s. Check the path, then try again."                                           // FS-3
	cliSeedFileCopySize     = "%s must be more than 0 bytes and at most 4 GiB"                                               // FS-4
	cliSeedFileCopyChecking = "checking %s. A large database can take several minutes."                                      // FS-6
	cliSeedFileCopyAwaiting = "seed file awaiting upload"                                                                    // FS-7
	cliSeedFileCopyReady    = "seed file awaiting first start"                                                               // FS-8
	cliSeedFileCopyPlaced   = "seeded from a file %s"                                                                        // FS-9
	cliSeedFileCopyNotMade  = "not created: %s"                                                                              // FS-10
	cliSeedFileCopyNotKept  = "the seed file was not kept, so %s was not created. Try again."                                // FS-11
	cliSeedFileCopyHeld     = "the hostname is free again once its box has cleaned up, unless other data is stored under it" // FS-12
	cliSeedFileCopyRestore  = "a restore is a plain instance. Drop --seed-file."                                             // FS-14
)

// restoreRefusal is the sentence for --restore beside a seeded flag: FS-14
// for --seed-file, the existing one (which names --from) otherwise.
func restoreRefusal(seedFile string) string {
	if seedFile != "" {
		return cliSeedFileCopyRestore
	}
	return "a restore is a plain instance. Drop --from, --kind, --addr and --role."
}

// seededFlagsRefusal is the flags' check for a seeded create (--from or
// --seed-file), "" when the flags are fine: FS-2 for both, then the
// existing SD-N36 for any flag a seeded instance does not take.
func seededFlagsRefusal(from, seedFile, kind string, addrSet bool, role, replicas string) string {
	if from != "" && seedFile != "" {
		return cliSeedFileCopyBoth
	}
	if (from != "" || seedFile != "") && (kind != "" || addrSet || role != "" || replicas != "") {
		return "a seeded instance is an ordinary instance. Drop --kind, --addr and --role."
	}
	return ""
}

// runSeededAny is the one seeded-create call: --seed-file, else --from.
func (s *apiSession) runSeededAny(ctx context.Context, w io.Writer, a apiAcct, app, host, region, channel, environment, from, seedFile string, at uint64, message string) error {
	if seedFile != "" {
		return s.runSeedFileCreate(ctx, w, a, app, host, region, channel, environment, seedFile, message)
	}
	return s.runSeededCreate(ctx, w, a, app, host, region, channel, environment, from, at, message)
}

// seedFileSizeRefusal is FS-4: a seed file is more than 0 bytes and at most
// 4 GiB.
func seedFileSizeRefusal(name string, size int64) error {
	if size <= 0 || size > seedFileMaxBytes {
		return fmt.Errorf(cliSeedFileCopySize, name)
	}
	return nil
}

// seedFileBegin is the begin of a file seed: the ordinary create body plus
// import{kind:"file",sha256,bytes}, with no replaces and no verify token.
// Begin may provision a private store, so it gets importBegin's longer
// client.
func (s *apiSession) seedFileBegin(ctx context.Context, a apiAcct, app, host, region, channel, environment, sha string, size int64, message string) (apiInstanceRecord, error) {
	in := struct {
		Host        string `json:"host"`
		Region      string `json:"region,omitempty"`
		Channel     string `json:"channel,omitempty"`
		Environment string `json:"environment,omitempty"`
		Message     string `json:"message,omitempty"`
		Import      struct {
			Kind   string `json:"kind"`
			SHA256 string `json:"sha256"`
			Bytes  int64  `json:"bytes"`
		} `json:"import"`
	}{Host: host, Region: region, Channel: channel, Environment: environment, Message: message}
	in.Import.Kind, in.Import.SHA256, in.Import.Bytes = "file", sha, size
	clone := *s
	client := *s.c
	httpc := *s.c.httpc
	httpc.Timeout = storeProvisionHTTPTimeout
	client.httpc = &httpc
	clone.c = &client
	status, body, err := clone.postJSON(ctx, apiPath(a, app, "/instances"), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status != http.StatusCreated {
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var rec apiInstanceRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("instances create: unreadable response: %w", err)
	}
	if rec.Seed == nil || rec.Seed.ID == "" {
		return apiInstanceRecord{}, errors.New("instances create: unreadable response")
	}
	return rec, nil
}

// seedFileUpload is importUpload that also returns the status of a
// refusal: a 422 means the door aborted the seed (FS-17), which the caller
// must tell apart from a refusal that left it waiting.
func (s *apiSession) seedFileUpload(ctx context.Context, a apiAcct, app, host, id string, f *os.File, size int64) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, importUploadDeadline)
	defer cancel()
	res, err := s.c.doStream(ctx, http.MethodPut, apiPath(a, app, importDoor(host, "", id)), f, size,
		http.Header{"Content-Type": {"application/octet-stream"}, "Expect": {"100-continue"}})
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusAccepted {
		return res.StatusCode, apiErrorFromBody(res.StatusCode, raw)
	}
	return res.StatusCode, nil
}

// withHeldLine appends FS-12 to an error as its indented second line.
func withHeldLine(err error) error {
	return fmt.Errorf("%v\n  %s", err, cliSeedFileCopyHeld)
}

// runSeedFileCreate is the --seed-file create end to end: size and hash the
// file, begin, upload, then follow the seed until it leaves reserving. Begin
// comes before the uploading line, so a refusal prints no upload line. An
// aborted seed returns its reason followed by FS-12, on a region and a
// fleet alike; so does a 422 on the upload, which aborted it. No other
// upload refusal does: those leave the seed reserving.
func (s *apiSession) runSeedFileCreate(ctx context.Context, w io.Writer, a apiAcct, app, host, region, channel, environment, file, message string) error {
	f, err := os.Open(file)
	if err != nil {
		return fmt.Errorf(cliSeedFileCopyRead, file)
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return fmt.Errorf(cliSeedFileCopyRead, file)
	}
	if err := seedFileSizeRefusal(file, size); err != nil {
		return err
	}
	rec, err := s.seedFileBegin(ctx, a, app, host, region, channel, environment, hex.EncodeToString(h.Sum(nil)), size, message)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, fmt.Sprintf("uploading %s (%s)", file, humanBytes(&size)))
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if status, err := s.seedFileUpload(ctx, a, app, host, rec.Seed.ID, f, size); err != nil {
		if status == http.StatusUnprocessableEntity {
			return withHeldLine(err)
		}
		return err
	}
	fmt.Fprintln(w, fmt.Sprintf(cliSeedFileCopyChecking, file))
	id := rec.Seed.ID
	final, err := s.pollSeed(ctx, a, app, host, 0, func(r apiInstanceRecord) (bool, error) {
		if r.Seed == nil || r.Seed.ID != id {
			return false, withHeldLine(fmt.Errorf(cliSeedFileCopyNotKept, host))
		}
		switch r.Seed.State {
		case "reserving":
			return false, nil
		case "aborted", "rolled-back", "refused":
			if r.Seed.Reason != "" {
				return false, withHeldLine(errors.New(r.Seed.Reason))
			}
			return false, withHeldLine(fmt.Errorf(cliSeedFileCopyNotKept, host))
		}
		return true, nil
	})
	// A record gone between polls was never created: FS-11, with the held
	// line, as the mocks show for every seed that did not make it.
	var gone seedGone
	if errors.As(err, &gone) {
		return withHeldLine(fmt.Errorf(cliSeedFileCopyNotKept, host))
	}
	if err != nil {
		return err
	}
	// The look at one record does not carry where the create placed it: the
	// begin answer's are kept, as --from's create does.
	final.RegionName, final.RegionFrom, final.RegionLabel = rec.RegionName, rec.RegionFrom, rec.RegionLabel
	fmt.Fprintf(w, "%s %s\n", colorFor(w).ok("created instance"), instanceCreatedLine(final, environmentSuffix(final.Environment)))
	mutedf(w, "  %s", seedCell(final))
	mutedf(w, "  the host comes live on the next reconcile pass on its box")
	return nil
}

// fileSeedCell is the SEED cell of a file seed (FS-7 to FS-10); ok is false
// for any other kind. An aborted seed without a reason, and a rolled-back
// one, read "aborting" as every seed does.
func fileSeedCell(s *apiSeed) (string, bool) {
	if s.Kind != "file" {
		return "", false
	}
	switch s.State {
	case "reserving":
		return cliSeedFileCopyAwaiting, true
	case "ready":
		return cliSeedFileCopyReady, true
	case "placed":
		sha := s.SHA256
		if len(sha) > 12 {
			sha = sha[:12]
		}
		return fmt.Sprintf(cliSeedFileCopyPlaced, sha), true
	case "aborted":
		if s.Reason != "" {
			return fmt.Sprintf(cliSeedFileCopyNotMade, s.Reason), true
		}
	}
	return "", false
}
