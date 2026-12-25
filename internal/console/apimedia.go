package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediajobs"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/storecfg"
)

// The media conversion door (media conversion spec §5.2, §5.3, §11 A1 and
// A3): POST submits a source object of the app's own store for conversion,
// GET reads one job back. Both are Service doors resolved through
// apiAccountApp, like the PDF and scan doors; s.allowWrite does not apply.
//
// Every refusal is jsonErrorCode with the copy deck's message by key
// (media_copy.go). No network call is made inside a SQLite transaction, and
// the store walk lock is taken before any transaction.

// mediaBodyLimit is the POST body's cap: a key of at most 512 bytes and
// two short words.
const mediaBodyLimit = 4 << 10

// mediaSubmitBody is the POST body, decoded strictly.
type mediaSubmitBody struct {
	Key    string `json:"key"`
	Preset string `json:"preset"`
	Class  string `json:"class"`
}

// mediaJobAnswer is a job as both doors answer it.
type mediaJobAnswer struct {
	ID          string           `json:"id"`
	State       string           `json:"state"`
	Key         string           `json:"key"`
	Preset      string           `json:"preset"`
	Class       string           `json:"class"`
	SubmittedAt time.Time        `json:"submitted_at"`
	Percent     *int             `json:"percent,omitempty"` // GET of a running job, once known
	Error       *mediaJobError   `json:"error,omitempty"`
	Source      *mediaJobSource  `json:"source,omitempty"`
	FFmpeg      string           `json:"ffmpeg,omitempty"`
	Outputs     []mediaJobOutput `json:"outputs,omitempty"`
}

// mediaJobError is a failed job's error: its code, and the deck's message
// for that code.
type mediaJobError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// mediaJobSource is what the codec's probe found of a done job's source.
type mediaJobSource struct {
	DurationMS int64  `json:"duration_ms"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	VideoCodec string `json:"video_codec,omitempty"`
	AudioCodec string `json:"audio_codec,omitempty"`
}

// mediaJobOutput is one output of a done job, by its key in the app's
// store.
type mediaJobOutput struct {
	Key         string `json:"key"`
	Bytes       int64  `json:"bytes"`
	ETag        string `json:"etag"`
	ContentType string `json:"content_type"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
}

// mediaAnswer is j as the doors answer it. A failed job's message comes
// from the deck by its code, never from the result object.
func (s *Server) mediaAnswer(j mediajobs.Job) mediaJobAnswer {
	a := mediaJobAnswer{ID: j.ID, State: j.State, Key: j.Key, Preset: j.Preset, Class: j.Class, SubmittedAt: j.SubmittedAt}
	switch j.State {
	case "failed":
		a.Error = &mediaJobError{Code: j.ErrorCode, Message: mediaJobMessage(j, s.mediaCfg().MediaLimits)}
	case "done":
		if r := j.Result; r != nil {
			if r.Source != nil {
				a.Source = &mediaJobSource{DurationMS: r.Source.DurationMS, Width: r.Source.Width, Height: r.Source.Height,
					VideoCodec: r.Source.VideoCodec, AudioCodec: r.Source.AudioCodec}
			}
			a.FFmpeg = r.FFmpeg
			prefix := media.OutputPrefix(j.Key, j.ETag, j.Preset, j.Execution)
			for _, o := range r.Outputs {
				// The content type is the platform's for the name, not
				// the result's (ParseResult also requires them equal).
				a.Outputs = append(a.Outputs, mediaJobOutput{Key: prefix + o.Name, Bytes: o.Bytes, ETag: o.ETag,
					ContentType: media.ContentType(o.Name), Width: o.Width, Height: o.Height})
			}
		}
	}
	return a
}

// mediaRefuse answers one door refusal.
func mediaRefuse(w http.ResponseWriter, status int, code, msg string) {
	jsonErrorCode(w, status, code, msg)
}

// mediaInternal logs err and answers the console's plain 500.
func mediaInternal(w http.ResponseWriter, what string, err error) {
	log.Printf("console: media %s: %v", what, err)
	jsonError(w, http.StatusInternalServerError, "internal error")
}

// mediaConfigured is whether this console can convert: an engine, object
// access, the engine's region to hold stores to, and a way to read store
// buckets for the store check. Plan 3's boot wiring sets them together;
// any one missing is not_configured, never a 500 or a refusal naming an
// empty region.
func (s *Server) mediaConfigured() bool {
	return s.mediaCfg().MediaEngine != nil && s.mediaCfg().MediaGrants != nil && s.mediaCfg().MediaRegion != "" && s.mediaCfg().StoreBuckets != nil
}

// mediaSource is one HEAD of a source: the bucket asked, and its answer.
type mediaSource struct {
	bucket string
	head   media.ObjectHead
	err    error
}

// handleAPIMediaSubmit is POST /api/cli/apps/{account}/{app}/media/conversions.
// After apiAccountApp (so a stranger meets its 404 first), its checks run
// in the order below and stop at the first failure; none writes a row.
//
//  1. host-claim console: 503 claims_console (spec §11 A1)
//  2. no engine configured: 503 not_configured
//  3. body not strict JSON of at most 4 KiB: readJSONStrictLimit's refusal
//  4. key: 400 bad_key; preset: 400 unknown_preset; class: 400 unknown_class
//  5. a repeat POST of an existing job answers 200 with it (mediaRepeat),
//     before the walk lock and the bucket's incarnation tag (an app polls
//     with POST). It HEADs only when the table already holds a candidate
//     row for the key, and answers only where checks 7 to 10 pass, so for
//     a request with no row the refusals below keep the spec's order
//     exactly, and a new key is never HEADed before the store check.
//
// Then, under the app's store walk lock:
//
//  6. mediaStoreEligible: 409 no_store, 409 store_unverified
//  7. store region not the engine's: 409 no_engine_in_region
//  8. store writes denied: 402 store_writes_denied
//  9. HEAD of the key: 404 source_not_found, 409 source_unreadable
//  10. size 0 or over the preset's maximum: 413 source_too_large
//  11. the class and job id; an existing row answers 200 with it
//  12. the engine's revision gate: 503 engine_misconfigured
//  13. plan cap: 402 plan_limit
//  14. fair use: 429 too_many_jobs, 503 queue_full, 429 rate_limited
//
// And then Submit, 202 with the new job. Submit counts the account's and
// the deployment's rows again in its own transaction (the lock holds one
// app only), answering 429 too_many_jobs or 503 queue_full when another
// app or account took the last place meanwhile.
func (s *Server) handleAPIMediaSubmit(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		mediaRefuse(w, http.StatusServiceUnavailable, "claims_console", mediaText("media.claims_console"))
		return
	}
	if !s.mediaConfigured() {
		mediaRefuse(w, http.StatusServiceUnavailable, "not_configured", mediaText("media.not_configured"))
		return
	}
	var body mediaSubmitBody
	if !readJSONStrictLimit(w, r, &body, mediaBodyLimit) {
		return
	}
	if !media.ValidKey(body.Key) {
		mediaRefuse(w, http.StatusBadRequest, "bad_key", mediaText("media.bad_key"))
		return
	}
	preset := body.Preset
	if preset == "" {
		preset = media.PresetVideo720p
	}
	if preset != media.PresetVideo720p && preset != media.PresetAudioAAC {
		mediaRefuse(w, http.StatusBadRequest, "unknown_preset", mediaText("media.unknown_preset"))
		return
	}
	switch body.Class {
	case "", media.ClassShort, media.ClassLong:
	default:
		mediaRefuse(w, http.StatusBadRequest, "unknown_class", mediaText("media.unknown_class"))
		return
	}
	ctx := r.Context()
	// readAt is when mediaRepeat reads the store record, to the millisecond
	// ended_at is stamped in.
	readAt := s.now().Truncate(time.Millisecond)
	job, found, src, err := s.mediaRepeat(ctx, acct.Sqid, app, body.Key, preset, body.Class)
	if err != nil {
		mediaInternal(w, "repeat lookup "+acct.Sqid+"/"+app, err)
		return
	}
	if found {
		// The repeat path read the store record once, without the lock. A
		// dispatch that failed the row on a store refusal at or after that
		// read saw a newer store than it: answer the refusal the ordered
		// path would give, not 200 (Astra fix round 2). A row that had
		// already failed before this request began answers 200 as it is,
		// its own error saying why, so a poll never meets "try again"
		// forever. Any other row answers as it is.
		raced := job.State == "failed" && !job.EndedAt.Before(readAt)
		switch {
		case raced && job.ErrorCode == media.CodeStoreWritesDenied:
			mediaRefuse(w, http.StatusPaymentRequired, media.CodeStoreWritesDenied, mediaText("media.store_writes_denied"))
		case raced && job.ErrorCode == media.CodeStoreChanged:
			mediaRefuse(w, http.StatusConflict, media.CodeStoreChanged, mediaText("media.job.store_changed"))
		default:
			writeJSON(w, http.StatusOK, s.mediaAnswer(job))
		}
		return
	}
	defer s.storeWalks.lock(acct.Sqid, app, "")()

	rec, code, check, err := s.mediaStoreEligible(ctx, acct, app)
	if err != nil {
		mediaInternal(w, "store check "+acct.Sqid+"/"+app, err)
		return
	}
	switch code {
	case "":
	case mediaCodeNoStore:
		mediaRefuse(w, http.StatusConflict, mediaCodeNoStore, mediaText("media.no_store", app, app))
		return
	case mediaCodeStoreUnverified:
		mediaRefuse(w, http.StatusConflict, mediaCodeStoreUnverified, mediaText("media.store_unverified", mediaText("media.check."+check)))
		return
	case mediaCodeStoreRegion:
		mediaRefuseStoreRegion(w, check)
		return
	default:
		mediaInternal(w, "store check "+acct.Sqid+"/"+app, errors.New("unknown code "+code))
		return
	}
	if rec.Provisioned.Region != s.mediaCfg().MediaRegion {
		mediaRefuse(w, http.StatusConflict, "no_engine_in_region", mediaText("media.no_engine_in_region", s.mediaCfg().MediaRegion, rec.Provisioned.Region))
		return
	}
	if rec.DenyMode() != objstore.DenyNone {
		mediaRefuse(w, http.StatusPaymentRequired, media.CodeStoreWritesDenied, mediaText("media.store_writes_denied"))
		return
	}
	bucket := rec.Provisioned.Bucket
	if src == nil || src.bucket != bucket {
		h, err := s.mediaCfg().MediaGrants.Head(ctx, bucket, body.Key)
		src = &mediaSource{bucket: bucket, head: h, err: err}
	}
	switch {
	case errors.Is(src.err, media.ErrNotFound):
		mediaRefuse(w, http.StatusNotFound, media.CodeSourceNotFound, mediaText("media.source_not_found"))
		return
	case errors.Is(src.err, media.ErrDenied):
		mediaRefuse(w, http.StatusConflict, media.CodeSourceUnreadable, mediaText("media.source_unreadable"))
		return
	case src.err != nil:
		mediaInternal(w, "head "+acct.Sqid+"/"+app, src.err)
		return
	}
	size, limit := src.head.Size, s.mediaCfg().MediaLimits.MaxBytes(preset)
	if size <= 0 {
		mediaRefuse(w, http.StatusRequestEntityTooLarge, media.CodeSourceTooLarge, mediaText("media.source_empty"))
		return
	}
	if size > limit {
		mediaRefuse(w, http.StatusRequestEntityTooLarge, media.CodeSourceTooLarge,
			mediaText("media.source_too_large", billingBytes(size), preset, billingBytes(limit)))
		return
	}
	class := media.PickClass(preset, body.Class, size)
	inc := rec.Conversion.Incarnation
	id := media.JobID(body.Key, src.head.ETag, preset, class)
	if job, found, err := s.mediaJobs().Lookup(ctx, acct.Sqid, app, inc, id); err != nil {
		mediaInternal(w, "lookup "+acct.Sqid+"/"+app, err)
		return
	} else if found {
		writeJSON(w, http.StatusOK, s.mediaAnswer(job))
		return
	}

	if err := s.mediaCfg().MediaEngine.CheckRevision(ctx, media.ClassKey{Preset: preset, Class: class}); err != nil {
		var mis *media.Misconfigured
		if errors.As(err, &mis) {
			log.Printf("console: media engine %s/%s: %v", preset, class, err)
			mediaRefuse(w, http.StatusServiceUnavailable, "engine_misconfigured", mediaText("media.engine_misconfigured"))
			return
		}
		mediaInternal(w, "revision check "+preset+"/"+class, err)
		return
	}
	now := s.now()
	if ref, err := s.mediaFairUse(ctx, acct, now); err != nil {
		mediaInternal(w, "admission "+acct.Sqid, err)
		return
	} else if ref != nil {
		if ref.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(ref.RetryAfter))
		}
		mediaRefuse(w, ref.Status, ref.Code, ref.Msg)
		return
	}

	if s.mediaBeforeSubmit != nil {
		s.mediaBeforeSubmit()
	}
	job, created, err := s.mediaJobs().Submit(ctx, mediajobs.SubmitRequest{
		Account: acct.Sqid, App: app, Incarnation: inc, Bucket: bucket,
		Key: body.Key, ETag: src.head.ETag, Preset: preset, Class: class,
		Bytes: size, Now: now,
	})
	if errors.Is(err, mediajobs.ErrRetired) {
		// Pre-flight F3: the row exists for this incarnation but was retired
		// (a teardown that failed after the retire kept the store).
		mediaRefuse(w, http.StatusConflict, media.CodeStoreChanged, mediaText("media.job.store_changed"))
		return
	}
	// The fair-use counts again, in Submit's own transaction: the walk lock
	// holds one app, so another app of the account, or another account,
	// may have taken the last place since mediaFairUse counted (Astra P1).
	if errors.Is(err, mediajobs.ErrAccountBusy) {
		w.Header().Set("Retry-After", "30")
		mediaRefuse(w, http.StatusTooManyRequests, "too_many_jobs", mediaText("media.busy_account", s.mediaCfg().MediaLimits.AccountActive))
		return
	}
	if errors.Is(err, mediajobs.ErrQueueFull) {
		w.Header().Set("Retry-After", "60")
		mediaRefuse(w, http.StatusServiceUnavailable, "queue_full", mediaText("media.queue_full"))
		return
	}
	if err != nil {
		mediaInternal(w, "submit "+acct.Sqid+"/"+app, err)
		return
	}
	status := http.StatusAccepted
	if !created {
		status = http.StatusOK
	}
	writeJSON(w, status, s.mediaAnswer(job))
}

// mediaRepeat is the repeat POST's answer (Review Focus 3): an app that
// polls with POST must not cost a bucket tag read, a rate-limit token or a
// fair-use count each time, nor hold the app's walk lock (which dispatch
// takes, one row at a time) over its network reads. It runs before the
// lock. It reads the store record (no tag); only when the record is
// verified, in the engine's region and not write-denied (so no refusal of
// the ordered path could come first), and the table already holds a live
// row of that incarnation for the key and preset (Jobs.Submitted), does it
// HEAD the source, for the ETag the job id needs, and look the job up.
// found is a live row; otherwise src is the HEAD made, if any, for the
// ordered path to reuse. A key with no row is never HEADed here, so it
// meets the store check before any HEAD.
//
// It trusts the record's incarnation without the tag, as GET does. That
// only ever answers a row that exists: a row of a stale incarnation never
// dispatches (dispatch re-reads the tag, mediaStoreFacts), and a new job is
// never admitted here.
func (s *Server) mediaRepeat(ctx context.Context, sqid, app, key, preset, class string) (job mediajobs.Job, found bool, src *mediaSource, err error) {
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, sqid, app, "")
	if err != nil {
		return mediajobs.Job{}, false, nil, err
	}
	inc := recordIncarnation(rec)
	if inc == "" || rec.Provisioned.Region != s.mediaCfg().MediaRegion || rec.DenyMode() != objstore.DenyNone {
		return mediajobs.Job{}, false, nil, nil
	}
	if ok, err := s.mediaJobs().Submitted(ctx, sqid, app, inc, key, preset, class); err != nil || !ok {
		return mediajobs.Job{}, false, nil, err
	}
	bucket := rec.Provisioned.Bucket
	h, herr := s.mediaCfg().MediaGrants.Head(ctx, bucket, key)
	src = &mediaSource{bucket: bucket, head: h, err: herr}
	if herr != nil || h.Size <= 0 || h.Size > s.mediaCfg().MediaLimits.MaxBytes(preset) {
		return mediajobs.Job{}, false, src, nil
	}
	id := media.JobID(key, h.ETag, preset, media.PickClass(preset, class, h.Size))
	job, found, err = s.mediaJobs().Lookup(ctx, sqid, app, inc, id)
	return job, found, src, err
}

// recordIncarnation is the incarnation a store record says its store has:
// "" for no record, no provisioned store, or no verified conversion block.
func recordIncarnation(rec *objstore.Record) string {
	if rec == nil || rec.Provisioned == nil || rec.Conversion == nil || rec.Conversion.VerifiedAt == nil ||
		!storecfg.ValidIncarnation(rec.Conversion.Incarnation) {
		return ""
	}
	return rec.Conversion.Incarnation
}

// mediaFairUse is the plan cap and the fair-use limits (spec §7.2, §7.3),
// in order: 402 plan_limit at twice the allowance, 429 too_many_jobs, 503
// queue_full, and last the rate limiter, so only a submission that passes
// everything else takes a token.
func (s *Server) mediaFairUse(ctx context.Context, acct *Account, now time.Time) (*mediaRefusal, error) {
	limit, err := s.mediaAllowance(ctx, acct.Sqid)
	if err != nil {
		return nil, err
	}
	if limit > 0 {
		used, err := s.mediaJobs().ChargedMinutes(ctx, acct.Sqid, pdfMonthStart(now))
		if err != nil {
			return nil, err
		}
		if used/2 >= limit {
			return &mediaRefusal{Status: http.StatusPaymentRequired, Code: "plan_limit", Msg: capMessage("cli.cap.media_minutes", used, limit)}, nil
		}
	}
	l := s.mediaCfg().MediaLimits
	active, queued, err := s.mediaJobs().Counts(ctx, acct.Sqid)
	if err != nil {
		return nil, err
	}
	if active >= l.AccountActive {
		return &mediaRefusal{Status: http.StatusTooManyRequests, Code: "too_many_jobs", Msg: mediaText("media.busy_account", l.AccountActive), RetryAfter: 30}, nil
	}
	if queued >= l.Queue {
		return &mediaRefusal{Status: http.StatusServiceUnavailable, Code: "queue_full", Msg: mediaText("media.queue_full"), RetryAfter: 60}, nil
	}
	return s.mediaRate().acquire(acct.Sqid, now), nil
}

// handleAPIMediaGet is GET /api/cli/apps/{account}/{app}/media/conversions/{id}:
// the job under the store record's current incarnation, read without the
// walk lock. A host-claim console refuses first (pre-flight F22); an absent
// or retired row, or a store with no verified incarnation, is 404
// job_not_found.
func (s *Server) handleAPIMediaGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		mediaRefuse(w, http.StatusServiceUnavailable, "claims_console", mediaText("media.claims_console"))
		return
	}
	ctx := r.Context()
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, "")
	if err != nil {
		mediaInternal(w, "store record "+acct.Sqid+"/"+app, err)
		return
	}
	inc := recordIncarnation(rec)
	if inc == "" {
		mediaRefuse(w, http.StatusNotFound, "job_not_found", mediaText("media.job_not_found"))
		return
	}
	job, found, err := s.mediaJobs().Lookup(ctx, acct.Sqid, app, inc, r.PathValue("id"))
	if err != nil {
		mediaInternal(w, "lookup "+acct.Sqid+"/"+app, err)
		return
	}
	if !found {
		mediaRefuse(w, http.StatusNotFound, "job_not_found", mediaText("media.job_not_found"))
		return
	}
	a := s.mediaAnswer(job)
	a.Percent = s.mediaPercent(ctx, job)
	writeJSON(w, http.StatusOK, a)
}

// mediaProgressTimeout bounds the read of a running job's progress, which
// must not hold up the answer it is only a part of.
const mediaProgressTimeout = 2 * time.Second

// mediaPercent is how much of a running job's video has been encoded, nil
// when nothing says: no engine, a job that is not running, a preset or an
// engine image that reports none, an encode not yet begun, or a store that
// did not answer. The object is a hint (media.Progress), so its absence is
// never an error, nor logged on every poll.
func (s *Server) mediaPercent(ctx context.Context, j mediajobs.Job) *int {
	grants := s.mediaCfg().MediaGrants
	if grants == nil || j.State != "running" || j.Preset != media.PresetVideo720p || j.Execution == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, mediaProgressTimeout)
	defer cancel()
	b, err := grants.ReadProgress(ctx, j.Execution)
	if err != nil {
		return nil
	}
	p, err := media.ParseProgress(b)
	if err != nil {
		return nil
	}
	return &p.Percent
}
