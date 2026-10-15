package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// claimRunUnsupportedMsg is every run route's answer on a host-claim
// console (index item 12, RUN-C42).
const claimRunUnsupportedMsg = "carlos run is not available on this console yet. it needs the host-claim launch protocol"

const runTooManyMsg = "too many run requests. wait a minute and try again"

// runOpenMsg is refusal 7 (RUN-C24), at the door and at admission.
func runOpenMsg(host string, run provision.RunState) string {
	return fmt.Sprintf("%s already has a run open: %s, started by %s", host, run.ID, run.By)
}

// runMovingMsg is refusal 6 (RUN-C23), at the door and at admission.
func runMovingMsg(host string) string {
	return fmt.Sprintf("%s is moving. run the command once the move has finished", host)
}

// runImportMsg is refusal 9 (RUN-C33), at the door and at admission.
func runImportMsg(host string) string {
	return fmt.Sprintf("%s is an import that is not committed yet. finish or abort the import first", host)
}

// runFilesTooLargeMsg is refusal 8 for the file total (RUN-C30), whether meta
// declares it or the body grows past it.
const runFilesTooLargeMsg = "the files come to more than 64 MB"

const runMalformedMsg = "the run request is malformed"

const runRecordFailedMsg = "could not record the run. try again"

// runClassRefusal is spec §5.1 refusal 5 as a sentence, "" for a
// platform-run, hibernating exec instance on a platform box.
func runClassRefusal(rec provision.Record) string {
	switch {
	case rec.Kind != "" && rec.Kind != "instance":
		return fmt.Sprintf("%s is a %s route. carlos run works on instances", rec.Host, rec.Kind)
	case rec.Addr != "" || len(rec.Addrs) > 0:
		return fmt.Sprintf("%s is served from its own address, so the platform does not run its process", rec.Host)
	case !rec.HibernateOrDefault():
		return fmt.Sprintf("%s does not sleep, so the platform does not run its process", rec.Host)
	case rec.Pool != "":
		return fmt.Sprintf("%s is a pooled instance. carlos run works on instances with a process of their own", rec.Host)
	}
	if fleet, ok := registry.FleetPlacement(rec.Region); ok {
		return fmt.Sprintf("%s runs on your fleet %s. carlos run works on platform boxes only", rec.Host, fleet)
	}
	return ""
}

// runMetaRefusal is refusal 8 as a sentence, "" when meta is valid.
func runMetaRefusal(m runs.Meta) string {
	switch err := runs.CheckArgv(m.Argv); {
	case errors.Is(err, runs.ErrNoArgs):
		return "name the command to run after --"
	case errors.Is(err, runs.ErrTooManyArgs):
		return "a run takes at most 256 arguments"
	case errors.Is(err, runs.ErrArgvTooLarge):
		return "the arguments come to more than 64 KB"
	case errors.Is(err, runs.ErrArgNUL):
		return "an argument holds a NUL byte"
	}
	if runs.CheckTimeout(time.Duration(m.TimeoutS)*time.Second) != nil {
		return "the timeout must be between 1 second and 6 hours"
	}
	err := runs.CheckFiles(m.Files)
	var fe *runs.FileNameError
	switch {
	case errors.Is(err, runs.ErrFilesTooLarge):
		return runFilesTooLargeMsg
	case errors.As(err, &fe) && fe.Twice:
		return fmt.Sprintf("two files are both named %s", fe.Name)
	case errors.As(err, &fe):
		return fmt.Sprintf("%s is not a plain file name", fe.Name)
	}
	return ""
}

// spooled is one uploaded file on the console's disk.
type spooled struct {
	runs.File
	path string
}

// spoolRunFiles reads the file parts, one per meta file in meta's order,
// into temp files, checking each name and size and hashing it. The caller
// removes the files. A short, long, misnamed or missing part is
// malformed; a body past the cap is the 64 MB refusal.
func spoolRunFiles(mr *multipart.Reader, files []runs.MetaFile) ([]spooled, error) {
	var out []spooled
	fail := func(err error) ([]spooled, error) {
		for _, f := range out {
			os.Remove(f.path)
		}
		return nil, err
	}
	for _, want := range files {
		part, err := mr.NextPart()
		if err != nil {
			return fail(err)
		}
		if part.FormName() != "file" || part.FileName() != want.Name {
			return fail(errRunMalformed)
		}
		tmp, err := os.CreateTemp("", "carlos-run-*")
		if err != nil {
			return fail(err)
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(part, want.Size+1))
		cerr := tmp.Close()
		out = append(out, spooled{File: runs.File{Name: want.Name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, path: tmp.Name()})
		if err != nil {
			return fail(err)
		}
		if cerr != nil {
			return fail(cerr)
		}
		if n != want.Size {
			return fail(errRunMalformed)
		}
	}
	if _, err := mr.NextPart(); err != io.EOF {
		return fail(errRunMalformed)
	}
	return out, nil
}

var errRunMalformed = errors.New("console: run request disagrees with its meta")

// handleAPIRunCreate is POST …/instances/{host}/runs (run spec §5.1). The
// refusals come in the spec's order; nothing is written before every one
// that needs no body has passed.
func (s *Server) handleAPIRunCreate(w http.ResponseWriter, r *http.Request) {
	if p, ok := principalFrom(r.Context()); !ok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return
	}
	actor, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimRunUnsupportedMsg)
		return
	}
	if !s.cli.instances.allow(hashToken(bearer(r)), time.Now()) {
		jsonError(w, http.StatusTooManyRequests, runTooManyMsg)
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, runRecordFailedMsg)
		return
	}
	ctx := r.Context()
	host := r.PathValue("host")
	notInstance := fmt.Sprintf("%s is not an instance of %s", host, app)
	if !provision.ValidHostShape(host) {
		jsonError(w, http.StatusNotFound, notInstance)
		return
	}
	rec, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		jsonError(w, http.StatusNotFound, notInstance)
		return
	}
	if err != nil {
		log.Printf("console: api run %s/%s/%s: read record: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	if msg := runClassRefusal(*rec); msg != "" {
		jsonError(w, http.StatusConflict, msg)
		return
	}
	if rec.Move != nil {
		jsonError(w, http.StatusConflict, runMovingMsg(host))
		return
	}
	if rec.ActiveRun.Open() {
		jsonError(w, http.StatusConflict, runOpenMsg(host, *rec.ActiveRun))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, runs.MaxFileBytes+runs.MetaAllowance)
	mr, err := r.MultipartReader()
	if err != nil {
		jsonError(w, http.StatusBadRequest, runMalformedMsg)
		return
	}
	var meta runs.Meta
	part, err := mr.NextPart()
	if err == nil && part.FormName() == "meta" {
		err = json.NewDecoder(io.LimitReader(part, runs.MetaAllowance)).Decode(&meta)
	} else if err == nil {
		err = errRunMalformed
	}
	if err != nil {
		jsonError(w, http.StatusBadRequest, runMalformedMsg)
		return
	}
	if msg := runMetaRefusal(meta); msg != "" {
		jsonError(w, http.StatusBadRequest, msg)
		return
	}
	if rec.ImportUncommitted() {
		jsonError(w, http.StatusConflict, runImportMsg(host))
		return
	}
	files, err := spoolRunFiles(mr, meta.Files)
	defer func() {
		for _, f := range files {
			os.Remove(f.path)
		}
	}()
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		jsonError(w, http.StatusRequestEntityTooLarge, runFilesTooLargeMsg)
		return
	case err != nil:
		jsonError(w, http.StatusBadRequest, runMalformedMsg)
		return
	}
	id, err := runs.MintID()
	if err != nil {
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	inc, err := hostclaim.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	now := time.Now().UTC()
	req := runs.Request{Schema: 1, ID: id, Account: acct.Sqid, App: app, Host: host, Incarnation: inc,
		Argv: meta.Argv, TimeoutS: meta.TimeoutS, By: actor, RequestedAt: now}
	for _, f := range files {
		req.Files = append(req.Files, f.File)
	}
	if err := s.writeRunObjects(ctx, req, files); err != nil {
		log.Printf("console: api run %s/%s/%s: write %s: %v", acct.Sqid, app, host, id, err)
		_ = runs.DeleteRun(context.WithoutCancel(ctx), s.cfg.Releases, acct.Sqid, app, id)
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	// The pickup window opens at admission, not at the first byte: a slow
	// upload must not eat the box's 60 seconds.
	//
	// The admission runs to its end even if the caller has gone: a conditional
	// Put that is cancelled may or may not have landed, and deleting the
	// objects of a run the record holds would leave a queued run no box can
	// read. The outcome is then settled from the record, not from the error.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	state, err := s.admitRun(wctx, acct.Sqid, app, host, id, actor)
	if err != nil && !runAdmitRefused(err) {
		// The outcome is unknown (a lost response, a cancelled request, a
		// transport error after the write): ask the record whose run it holds.
		cur, rerr := provision.GetRecord(wctx, s.cfg.Releases, acct.Sqid, app, host)
		switch {
		case rerr != nil:
			// Still unknown. Keep the objects: if the run was admitted a box
			// needs them, and if not, the orphan sweep ages them out by
			// request.json (Task 5).
			log.Printf("console: api run %s/%s/%s: admit %s: %v; record unreadable: %v", acct.Sqid, app, host, id, err, rerr)
			jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
			return
		case cur.ActiveRun != nil && cur.ActiveRun.ID == id:
			state, err = cur.ActiveRun.State, nil
		}
	}
	if err != nil {
		_ = runs.DeleteRun(context.WithoutCancel(ctx), s.cfg.Releases, acct.Sqid, app, id)
		var open *provision.RunOpenError
		switch {
		case errors.As(err, &open):
			jsonError(w, http.StatusConflict, runOpenMsg(host, open.Run))
		case errors.Is(err, provision.ErrRunMoving):
			jsonError(w, http.StatusConflict, runMovingMsg(host))
		case errors.Is(err, provision.ErrRunImport):
			jsonError(w, http.StatusConflict, runImportMsg(host))
		case errors.Is(err, os.ErrNotExist):
			jsonError(w, http.StatusNotFound, notInstance)
		default:
			log.Printf("console: api run %s/%s/%s: admit %s: %v", acct.Sqid, app, host, id, err)
			jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		}
		return
	}
	// The serial bump and the run-start row belong to the admission, so they
	// run on its context too: a caller that left after it must not cost the
	// box its prompt pickup or the row its version.
	s.bumpSerial(wctx)
	s.auditActivity(acct, app, actor, Activity{Action: "run-start", TargetType: "instance", Target: host,
		Detail: runStartDetail(req, s.runVersion(wctx, acct.Sqid, app, rec.Channel))})
	writeJSON(w, http.StatusAccepted, runs.Created{ID: id, Host: host, State: state})
}

// admitRun is the admission CAS. A RunOpenError naming id itself means an
// earlier attempt of this same call committed (updateRecord retries after a
// lost-response conflict, and finds its own run queued): that is admitted.
func (s *Server) admitRun(ctx context.Context, sqid, app, host, id, by string) (string, error) {
	got, err := provision.SetRecordRun(ctx, s.cfg.Releases, sqid, app, host,
		provision.RunAdmit(provision.RunAdmission{ID: id, By: by, Deadline: time.Now().UTC().Add(runs.PickupWindow)}))
	var open *provision.RunOpenError
	switch {
	case err == nil:
		return got.ActiveRun.State, nil
	case errors.As(err, &open) && open.Run.ID == id:
		return open.Run.State, nil
	}
	return "", err
}

// runAdmitRefused reports whether err is the record saying no (another run,
// a move, an uncommitted import, no record) rather than a failure whose
// outcome the record has to settle.
func runAdmitRefused(err error) bool {
	var open *provision.RunOpenError
	return errors.As(err, &open) || errors.Is(err, provision.ErrRunMoving) ||
		errors.Is(err, provision.ErrRunImport) || errors.Is(err, os.ErrNotExist)
}

// writeRunObjects writes request.json first (the orphan sweep ages a run
// directory by it, Task 5), then the files. The record CAS comes after
// both, so no box ever sees a run whose objects are partial.
func (s *Server) writeRunObjects(ctx context.Context, req runs.Request, files []spooled) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if _, err := s.cfg.Releases.Put(ctx, runs.RequestKey(req.Account, req.App, req.ID), body, ""); err != nil {
		return err
	}
	for _, f := range files {
		fh, err := os.Open(f.path)
		if err != nil {
			return err
		}
		_, err = release.PutObjectFrom(ctx, s.cfg.Releases, runs.InputKey(req.Account, req.App, req.ID, f.Name), fh, f.Size, "")
		fh.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// runVersion is the release the instance's channel serves, "" when it
// cannot be read: the audit row's version is a record, not a gate.
func (s *Server) runVersion(ctx context.Context, sqid, app, channel string) string {
	ptr, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app, channel)
	if err != nil || ptr == nil {
		return ""
	}
	return ptr.Version
}

// runStartDetail is the run-start row's detail (run spec §6): the run id,
// argv, the file names and sizes and the version, as JSON. Output never
// goes in the audit log; argv does, and the docs say so.
func runStartDetail(req runs.Request, version string) string {
	type file struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	d := struct {
		ID      string   `json:"id"`
		Argv    []string `json:"argv"`
		Files   []file   `json:"files"`
		Version string   `json:"version"`
	}{ID: req.ID, Argv: req.Argv, Version: version}
	for _, f := range req.Files {
		d.Files = append(d.Files, file{f.Name, f.Size})
	}
	raw, _ := json.Marshal(d)
	return string(raw)
}
