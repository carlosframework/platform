package activator

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/safefile"
)

// A replica that holds backup files but no chain a restore can start from
// (lease.ErrNoRestorableBackup) fails the wake, like a restore whose copy
// failed its check: the instance stays stopped, the restore writes nothing
// to its replica (a staged move's copy found unrestorable is not promoted
// over it either, promote_guard.go), and the next wake tries again, so a
// repaired replica recovers with no operator action. Booting it fresh
// instead would serve an empty database and then replicate it over the
// backup that is left. Any wake can be the one that finds it, a visitor's
// or a scheduled delivery's with nobody visiting, so the operator is paged
// rather than left to find a log line.
//
// The pages are grouped (Paul's condition for shipping #2053; the design is
// docs/superpowers/notes/unusable-backup-page-grouping.md): a box restart or
// a bucket fault refuses many instances at once, and a person must get one
// page naming them all, not one page each. A refused host not already
// paged becomes OWED a page, in memory and in a file that survives a
// restart. The first owed host opens a window; every host owed inside it
// joins; when it closes, one page names them all (flushUnrestorable). A
// page that reaches a sink ends each host's debt and starts its hour from
// the delivery; one that reaches none is sent again after
// unrestorableRetryEvery. Delivery is at least once: a page may repeat
// after a restart, never go unsent while its file stands. The refusal
// returns to the wake before any page is sent, so a sink never holds a
// wake or changes the stop. Each box groups its own hosts only.

const (
	// unrestorablePageEvery is how often one host's unrestorable replica
	// pages again while its wakes keep failing, from the page's delivery.
	unrestorablePageEvery = time.Hour
	// unrestorablePageWindow is how long the first newly owed host waits
	// for others to join its page: long enough to gather a restart's burst
	// of wakes, which arrive within seconds, and short beside an instance
	// that stays stopped until a person repairs its copy.
	unrestorablePageWindow = time.Minute
	// unrestorableRetryEvery is how long a host whose page no sink
	// accepted waits before it is sent again, with no wake needed. It is
	// the host's own: a window other hosts open meanwhile does not hurry it.
	unrestorableRetryEvery = 5 * time.Minute
	// unrestorablePageMaxHosts is the most hosts one page names; a larger
	// window sends several pages, so each stays inside Slack's and SNS's
	// message limits and every host is still named.
	unrestorablePageMaxHosts = 50
	// unrestorablePageTimeout bounds one page's send.
	unrestorablePageTimeout = 5 * time.Second
	// unrestorableOwedMax is the most an owed file may hold.
	unrestorableOwedMax = 4 << 10
	// unrestorableClockSkew is how far in the future a recorded time may
	// be and still count (round 9, P3): a stamp or an owed file's Since
	// further ahead than this is from a clock that was wrong, and is not
	// believed.
	unrestorableClockSkew = 5 * time.Minute
	// unrestorableStageAge is how old a writer's staging entry in the
	// owed directory must be before the start reaps it.
	unrestorableStageAge = time.Hour
)

// stampCounts is the one rule, in owe and at the start, for whether a
// recorded time can be believed against now.
func stampCounts(at, now time.Time) bool { return !at.After(now.Add(unrestorableClockSkew)) }

// UnrestorablePagedDir is the agent's own directory, under the data
// directory, of when each host's unrestorable-backup page was last
// delivered (review round 2, P1-3): one stamp per host, named by a hash of
// the host, holding the time and the debt it settled. It is the
// platform's, never inside an instance's directory, so no offline move or
// import finds it among the app's files (internal/layout lists it). A
// stamp is removed when the host's restore next succeeds, and one older
// than the hour is ignored. Beneath it, unrestorableOwedDir holds a file
// for each host owed a page (unrestorableOwedPath).
//
// The stamp is advisory. On a box where flat accounts run as the agent's
// own uid, an instance's process can write it, and so can hold back its own
// page for an hour and the five minutes of unrestorableClockSkew at a
// time, or end its debt by copying the id from its owed file. It can never
// make a refusal into a start: it is read only to decide whether to page,
// and nothing that decides whether to restore reads it.
const UnrestorablePagedDir = ".unrestorable-paged"

// unrestorableOwedDir is the directory in UnrestorablePagedDir of the
// hosts owed a page (round 8, P1-1): one file per host, named like its
// stamp, written when the host becomes owed and removed when its page is
// delivered or its restore succeeds, so an agent that stops before then
// pages it at its next start (startUnrestorablePaging). Like the stamp it
// is advisory where an instance shares the agent's uid: such an instance
// can remove its own file, or forge one, but a forged file names at most a
// well-formed host with one of the page's own reasons and copies (the file
// holds a reason code and a flag, never words or a location), and nothing
// that decides whether to restore reads it.
const unrestorableOwedDir = "owed"

// unrestorableName is host's file name in UnrestorablePagedDir and in
// unrestorableOwedDir.
func unrestorableName(host string) string {
	sum := sha256.Sum256([]byte(host))
	return hex.EncodeToString(sum[:16])
}

// unrestorableStampPath is host's file in UnrestorablePagedDir; "" with no
// data directory, when the hour is kept in memory only.
func unrestorableStampPath(dataDir, host string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, UnrestorablePagedDir, unrestorableName(host))
}

// unrestorableOwedPath is host's file in unrestorableOwedDir; "" with no
// data directory, when the debt is kept in memory only.
func unrestorableOwedPath(dataDir, host string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, UnrestorablePagedDir, unrestorableOwedDir, unrestorableName(host))
}

// The single-host page. Approved copy (Paul, #2053).
const (
	unrestorablePageSubject = "%s stays stopped: its backup cannot be restored"
	// host, the copy's location, and why (unrestorableReason).
	unrestorablePageBody = "%s was not started, because the backup at %s cannot be restored: %s. It stays stopped until that copy is repaired or the instance is restored from another one."
)

// unrestorableReasons is the page's words for why a copy cannot be
// restored, by the code an owed file keeps. Approved copy (Paul, #2053).
var unrestorableReasons = map[string]string{
	"short-file":        "one of its files is too short to be a backup file",
	"mixed-formats":     "it holds files in two backup formats",
	"chain-gap":         "it has a gap between its files",
	"trial-failed":      "a trial restore of it failed",
	"trial-damaged":     "the database a trial restore made from it failed its integrity check",
	"staged-no-backup":  "the copy a move staged holds no backup files, while the instance's own backup does",
	"no-chain-start":    "it has files, but no snapshot or first file to restore from",
	"hidden-files":      "it holds newer files that a restore would leave out",
	"not-a-backup-file": "one of its files is not a readable backup file",
}

// unrestorableReasonCode is err's key in unrestorableReasons.
func unrestorableReasonCode(err error) string {
	switch {
	case errors.Is(err, lease.ErrShortBackupFile):
		return "short-file"
	case errors.Is(err, lease.ErrMixedBackupFormats):
		return "mixed-formats"
	case errors.Is(err, lease.ErrChainGap):
		return "chain-gap"
	case errors.Is(err, lease.ErrTrialRestoreFailed):
		return "trial-failed"
	case errors.Is(err, lease.ErrRestoredCopyDamaged):
		return "trial-damaged"
	case errors.Is(err, errStagedNoBackup):
		return "staged-no-backup"
	case errors.Is(err, lease.ErrHiddenFiles):
		return "hidden-files"
	case errors.Is(err, lease.ErrNotABackupFile):
		return "not-a-backup-file"
	}
	return "no-chain-start"
}

// unrestorableReason is the page's words for why the copy cannot be
// restored.
func unrestorableReason(err error) string { return unrestorableReasons[unrestorableReasonCode(err)] }

// The grouped page, for a window holding two or more hosts; a window of
// one sends the single-host page above, word for word.
// Approved copy (Paul, 2026-12-21).
const (
	// the number of hosts.
	unrestorableGroupSubject = "%d instances stay stopped: their backups cannot be restored"
	// followed by a blank line and one unrestorableGroupLine per host.
	unrestorableGroupBody = "These instances were not started, because their backups cannot be restored. Each stays stopped until its copy is repaired or it is restored from another one."
	// host, the copy's location, and why (unrestorableReason).
	unrestorableGroupLine = "%s: the backup at %s cannot be restored: %s."
)

// unrestorableWhere is the copy a page names: the staged copy a promotion
// refused, or the instance's own replica.
func (b *ExecBackend) unrestorableWhere(host string, staged bool) string {
	if staged {
		return fmt.Sprintf("s3://%s/%s", b.Cfg.Bucket, MovesPrefix(host))
	}
	return fmt.Sprintf("s3://%s/%s/", b.Cfg.Bucket, b.Cfg.hibernatePrefix(host))
}

// unrestorablePage is the page naming hosts: the single-host page for one,
// the grouped page for more.
func (b *ExecBackend) unrestorablePage(hosts []owedHost) (subject, body string) {
	if len(hosts) == 1 {
		h := hosts[0]
		return fmt.Sprintf(unrestorablePageSubject, h.host), fmt.Sprintf(unrestorablePageBody, h.host, b.unrestorableWhere(h.host, h.staged), unrestorableReasons[h.reason])
	}
	lines := make([]string, len(hosts))
	for i, h := range hosts {
		lines[i] = fmt.Sprintf(unrestorableGroupLine, h.host, b.unrestorableWhere(h.host, h.staged), unrestorableReasons[h.reason])
	}
	return fmt.Sprintf(unrestorableGroupSubject, len(hosts)), unrestorableGroupBody + "\n\n" + strings.Join(lines, "\n")
}

// owedHost is a host owed a page: which copy, why (a key of
// unrestorableReasons), since when, and when it may next be sent. id names
// this debt (newDebtID), in its file and in the stamp of the page that
// settled it, so a settle acts only on the debt it saw and the start ends
// a debt only on its own stamp, comparing no clocks (round 11). persistDue
// is when a debt no file records yet is next written; zero once one does.
type owedHost struct {
	host, reason string
	staged       bool
	since, due   time.Time
	persistDue   time.Time
	id           string
}

// owedRecord is an owed file's body.
type owedRecord struct {
	Host   string    `json:"host"`
	Staged bool      `json:"staged"`
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
	ID     string    `json:"id"`
}

// newDebtID is a debt's id: random, so no two debts share one across
// restarts (round 11; a counter started again with each process).
func newDebtID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// validDebtID is whether id has newDebtID's shape.
func validDebtID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil
}

// unreadableOwed is an owed file (or the owed directory) the start could
// not read: how many readings in a row failed, the last error, and whether
// a page has said so (round 11, Fable P3).
type unreadableOwed struct {
	reads int
	err   string
	paged bool
}

// unrestorableState is the pages' state in this process: who is owed a
// page, whose page was delivered and when (the hour; the stamp keeps it
// across a restart), the open window, the one timer, and the pages'
// lifetime (startUnrestorablePaging, stopUnrestorablePaging).
type unrestorableState struct {
	mu        sync.Mutex
	owed      map[string]*owedHost
	delivered map[string]time.Time
	// windowEnd is when the open window closes; a host owed before then
	// joins it.
	windowEnd time.Time
	// timerGen names the timer set now (timerStop), so a timer that fired
	// as it was replaced does not forget its successor.
	timerGen  uint64
	timerAt   time.Time
	timerStop func() bool
	// reloadDue is when the owed directory is read again, because the
	// last reading could not list it or read a file in it; zero when it
	// need not be.
	reloadDue time.Time
	// unreadable is what the last reading could not read, by path.
	unreadable map[string]*unreadableOwed
	// files serialises the work on one host's stamp and owed file (round
	// 11, Astra P2-3), so settlePage and the start's reading do their file
	// work holding only the host's stripe (fileLock), not mu; owe,
	// persistOwed and clear still do theirs under mu. The order is always
	// a stripe, then mu, and never two stripes at once.
	files [64]sync.Mutex
	// fileOp is a test seam run before settlePage's and the start's file
	// work; nil in production.
	fileOp func(path string)
	// stopped is set first thing in stopUnrestorablePaging, without s.mu,
	// so a stop never waits on the state to begin.
	stopped atomic.Bool
	// lifeOnce makes life, which bounds every send the timer makes and
	// ends when paging stops; made without s.mu for the same reason.
	lifeOnce sync.Once
	life     context.Context
	endLife  context.CancelFunc
	// slot holds the one flush that may send at a time.
	slot chan struct{}
	now  func() time.Time
	// after runs f once d has passed and returns what stops it; nil is
	// time.AfterFunc. Tests capture the callbacks and run them on a fake
	// clock.
	after func(d time.Duration, f func()) (stop func() bool)
}

// lifetime is the pages' lifetime and what ends it.
func (s *unrestorableState) lifetime() (context.Context, context.CancelFunc) {
	s.lifeOnce.Do(func() {
		s.life, s.endLife = context.WithCancel(context.Background())
		s.slot = make(chan struct{}, 1)
	})
	return s.life, s.endLife
}

// ready makes the state's maps, slot and lifetime. Under s.mu.
func (s *unrestorableState) ready() {
	if s.owed == nil {
		s.owed = map[string]*owedHost{}
	}
	if s.delivered == nil {
		s.delivered = map[string]time.Time{}
	}
	if s.unreadable == nil {
		s.unreadable = map[string]*unreadableOwed{}
	}
	s.lifetime()
}

// fileLock is the stripe of files for the file named name (a host's
// unrestorableName, or an owed directory entry's name), from a hash of all
// of it, so every stripe is used (round 12: a hex name's first character
// reached 16 of 64).
func (s *unrestorableState) fileLock(name string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(name))
	return &s.files[h.Sum32()%uint32(len(s.files))]
}

func (s *unrestorableState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// owe makes h's host owed a page and reports whether it became so: not
// when it is owed already (a wake of a host whose page is waiting or in
// flight adds nothing), nor when its page was delivered inside the hour,
// in this process or by the stamp at stamp. It joins the open window, or
// opens one, and its file is written to owedPath.
func (s *unrestorableState) owe(h owedHost, stamp, owedPath string) bool {
	fl := s.fileLock(unrestorableName(h.host))
	fl.Lock()
	defer fl.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready()
	now := s.clock()
	if _, owed := s.owed[h.host]; owed {
		return false
	}
	if last, seen := s.delivered[h.host]; seen && now.Sub(last) < unrestorablePageEvery {
		return false
	}
	if st, ok := readUnrestorableStamp(h.host, stamp); ok && stampCounts(st.at, now) && now.Sub(st.at) < unrestorablePageEvery {
		return false
	}
	if !s.windowEnd.After(now) {
		s.windowEnd = now.Add(unrestorablePageWindow)
	}
	h.since, h.due, h.id = now, s.windowEnd, newDebtID()
	s.owed[h.host] = &h
	if writeOwedFile(owedPath, h.record()) != nil {
		h.persistDue = now.Add(unrestorableRetryEvery)
	}
	return true
}

// record is h's owed file's body.
func (h *owedHost) record() owedRecord {
	return owedRecord{Host: h.host, Staged: h.staged, Reason: h.reason, Since: h.since, ID: h.id}
}

// persistOwed writes each debt whose file could not be written: those due
// to be tried, or, when all (the stop), every one (round 11, Astra P1: a
// debt kept in memory while the disk refused it is written as the agent
// stops if the disk allows it by then, and so is paged at the next start).
// The write is under mu.
func (s *unrestorableState) persistOwed(dataDir string, all bool) {
	now := s.clock()
	for _, h := range s.owedHosts(func(h *owedHost, now time.Time) bool {
		return !h.persistDue.IsZero() && (all || !h.persistDue.After(now))
	}) {
		fl := s.fileLock(unrestorableName(h.host))
		fl.Lock()
		s.mu.Lock()
		if o, ok := s.owed[h.host]; ok && o.id == h.id && !o.persistDue.IsZero() {
			if writeOwedFile(unrestorableOwedPath(dataDir, o.host), o.record()) != nil {
				o.persistDue = now.Add(unrestorableRetryEvery)
			} else {
				o.persistDue = time.Time{}
				log.Printf("activator: %s: its owed unrestorable page is now recorded on disk", o.host)
			}
		}
		s.mu.Unlock()
		fl.Unlock()
	}
}

// owedHosts is the owed hosts pick chooses, sorted by host.
func (s *unrestorableState) owedHosts(pick func(h *owedHost, now time.Time) bool) []owedHost {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	var hosts []owedHost
	for _, h := range s.owed {
		if pick(h, now) {
			hosts = append(hosts, *h)
		}
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].host < hosts[j].host })
	return hosts
}

// owedDue picks the hosts whose page is due.
func owedDue(h *owedHost, now time.Time) bool { return !h.due.After(now) }

// current is the hosts of page still owed the same debt, checked just
// before it is sent (round 8, P2-4): a host repaired since the flush began
// is left out. It is none once ctx has ended (round 11, Astra P2-2): a
// stop that came while this waited for the state sends nothing.
func (s *unrestorableState) current(ctx context.Context, page []owedHost) []owedHost {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	var still []owedHost
	for _, h := range page {
		if o, ok := s.owed[h.host]; ok && o.id == h.id {
			still = append(still, *o)
		}
	}
	return still
}

// settlePage settles the hosts one page named on the pager's answer, each
// only while it still owes the debt the page was about. A page a sink
// accepted (nil, or alerting.ErrPartlyDelivered) ends each debt and starts
// its hour at the delivery: stamped with the time and the debt's id, then
// its owed file removed. Any other answer, ErrNoSink among them, leaves
// each host owed and unstamped, due again after unrestorableRetryEvery.
func (s *unrestorableState) settlePage(dataDir string, page []owedHost, perr error) {
	delivered := perr == nil || errors.Is(perr, alerting.ErrPartlyDelivered)
	for _, h := range page {
		fl := s.fileLock(unrestorableName(h.host))
		fl.Lock()
		s.mu.Lock()
		now := s.clock()
		o, ok := s.owed[h.host]
		// A host repaired while the page was in flight (clearUnrestorable)
		// leaves no hour behind; one owed afresh since is not this debt.
		settled := ok && o.id == h.id
		if settled && !delivered {
			o.due = now.Add(unrestorableRetryEvery)
		}
		if settled && delivered {
			delete(s.owed, h.host)
			s.delivered[h.host] = now
		}
		s.mu.Unlock()
		// The files, under the host's stripe only.
		if settled && delivered {
			if s.fileOp != nil {
				s.fileOp(unrestorableStampPath(dataDir, h.host))
			}
			writeUnrestorableStamp(h.host, unrestorableStampPath(dataDir, h.host), unrestorableStamp{at: now, debt: h.id})
			removeOwedFile(h.host, unrestorableOwedPath(dataDir, h.host))
		}
		fl.Unlock()
	}
}

// unrestorableStamp is a stamp's body: when a host's page was delivered,
// and the id of the debt it settled ("" in a stamp that names none).
type unrestorableStamp struct {
	at   time.Time
	debt string
}

// readUnrestorableStamp is host's stamp, read without following a link:
// an RFC 3339 time, then optionally a space and a debt id. ok is false
// when there is none or it cannot be read (said in the log, and the
// in-memory hour stands).
func readUnrestorableStamp(host, stamp string) (unrestorableStamp, bool) {
	if stamp == "" {
		return unrestorableStamp{}, false
	}
	b, err := safefile.ReadFile(stamp)
	if errors.Is(err, os.ErrNotExist) {
		return unrestorableStamp{}, false
	}
	var st unrestorableStamp
	if err == nil {
		at, debt, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
		err = st.at.UnmarshalText([]byte(at))
		if err == nil && debt != "" && !validDebtID(debt) {
			err = errors.New("its debt id is not one")
		}
		st.debt = debt
	}
	if err != nil {
		log.Printf("activator: %s: read its unrestorable page stamp: %v (the hour is kept in memory only)", host, err)
		return unrestorableStamp{}, false
	}
	return st, true
}

func writeUnrestorableStamp(host, stamp string, st unrestorableStamp) {
	if stamp == "" {
		return
	}
	body, _ := st.at.UTC().MarshalText()
	if st.debt != "" {
		body = append(append(body, ' '), st.debt...)
	}
	err := safefile.MkdirAll(filepath.Dir(stamp), 0o700)
	if err == nil {
		err = safefile.WriteFile(stamp, append(body, '\n'), 0o600)
	}
	if err != nil {
		log.Printf("activator: %s: write its unrestorable page stamp: %v (the hour is kept in memory only)", host, err)
	}
}

// writeOwedFile records rec's host as owed a page at path, through
// safefile; a failure is logged and returned, and the caller tries again
// on the retry timer.
func writeOwedFile(path string, rec owedRecord) error {
	if path == "" {
		return nil
	}
	body, err := json.Marshal(rec)
	if err == nil {
		err = safefile.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = safefile.WriteFile(path, append(body, '\n'), 0o600)
	}
	if err != nil {
		log.Printf("activator: %s: record its unrestorable page as owed: %v (kept in memory)", rec.Host, err)
	}
	return err
}

// removeOwedFile removes host's owed file at path, logging a failure: the
// next start would page it once more.
func removeOwedFile(host, path string) {
	if path == "" {
		return
	}
	if err := safefile.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("activator: %s: remove its owed unrestorable page: %v", host, err)
	}
}

// errOwedMalformed is an owed file whose contents are not an owed page.
// Any other error reading one is operational (round 9, Astra P1): the file
// is kept and read again, since it may be the only record of a page owed.
var errOwedMalformed = errors.New("not an owed page")

// readOwedFile is the owed host recorded at path, read without following
// a link. It is errOwedMalformed unless it is small, parses, names a
// well-formed host whose file name it is, gives a known reason, and has a
// Since. A Since from the future and a missing or ill-formed id are the
// caller's to mend (loadOwed), never a reason to drop the debt (round 11).
func readOwedFile(path, name string) (owedRecord, error) {
	f, err := safefile.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return owedRecord{}, err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, unrestorableOwedMax+1))
	if err != nil {
		return owedRecord{}, err
	}
	var rec owedRecord
	switch {
	case len(body) > unrestorableOwedMax:
		return owedRecord{}, fmt.Errorf("%w: too large", errOwedMalformed)
	case json.Unmarshal(body, &rec) != nil:
		return owedRecord{}, fmt.Errorf("%w: it does not parse", errOwedMalformed)
	case !controlname.ValidHostShape(rec.Host) || unrestorableName(rec.Host) != name:
		return owedRecord{}, fmt.Errorf("%w: it names no host of its own", errOwedMalformed)
	case unrestorableReasons[rec.Reason] == "":
		return owedRecord{}, fmt.Errorf("%w: it gives no known reason", errOwedMalformed)
	case rec.Since.IsZero():
		return owedRecord{}, fmt.Errorf("%w: it gives no time it was owed since", errOwedMalformed)
	}
	return rec, nil
}

// clearUnrestorable ends host's debt and hour once its restore succeeded,
// in this process and on disk: the backup is whole again, nobody is paged
// about it, and a later fault pages at once (review round 3, P2-2).
func (b *ExecBackend) clearUnrestorable(host string) {
	b.unrestorable.clear(host, unrestorableStampPath(b.DataDir, host), unrestorableOwedPath(b.DataDir, host))
}

func (s *unrestorableState) clear(host, stamp, owedPath string) {
	fl := s.fileLock(unrestorableName(host))
	fl.Lock()
	defer fl.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.owed, host)
	delete(s.delivered, host)
	removeOwedFile(host, owedPath)
	if stamp == "" {
		return
	}
	if err := safefile.Remove(stamp); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("activator: %s: remove its unrestorable page stamp: %v", host, err)
	}
}

// alarmUnrestorable logs a wake of rt that Restore refused with err, when
// err is lease.ErrNoRestorableBackup, and makes rt's host owed a page
// unless it is owed already or paged inside its hour; any other error is
// left to its own path. It sends nothing itself: the page goes when the
// window closes (flushUnrestorable). The page names the copy that cannot
// be restored: the staged copy a promotion refused (unusableCopy), or the
// instance's own replica.
func (b *ExecBackend) alarmUnrestorable(_ context.Context, rt registry.Route, err error) {
	if !errors.Is(err, lease.ErrNoRestorableBackup) {
		return
	}
	var uc *unusableCopy
	staged := errors.As(err, &uc)
	log.Printf("activator: %s NOT started: the backup at %s cannot be restored: %s: %v", rt.Host, b.unrestorableWhere(rt.Host, staged), unrestorableReason(err), err)
	if b.unrestorablePager() == nil {
		return
	}
	h := owedHost{host: rt.Host, staged: staged, reason: unrestorableReasonCode(err)}
	if b.unrestorable.owe(h, unrestorableStampPath(b.DataDir, rt.Host), unrestorableOwedPath(b.DataDir, rt.Host)) {
		b.armUnrestorable()
	}
}

// unrestorablePager is the unrestorable-backup page's sender:
// PageDelivered, or Page without it; nil pages nobody.
func (b *ExecBackend) unrestorablePager() func(ctx context.Context, level, subject, body string) error {
	if b.PageDelivered != nil {
		return b.PageDelivered
	}
	return b.Page
}

// armUnrestorable sets the one timer for the earliest thing due: an owed
// host's page, a debt's write, or a reading of the owed directory. It
// keeps a timer already set by then, and sets none once paging has
// stopped or with no pager (round 9, Fable P2: nobody to page, and a
// timer would only spin); with nothing due it stops the timer.
func (b *ExecBackend) armUnrestorable() {
	s := &b.unrestorable
	life, _ := s.lifetime()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready()
	var next time.Time
	earliest := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	earliest(s.reloadDue)
	for _, h := range s.owed {
		earliest(h.due)
		earliest(h.persistDue)
	}
	if next.IsZero() || s.stopped.Load() || life.Err() != nil || b.unrestorablePager() == nil {
		if s.timerStop != nil {
			s.timerStop()
			s.timerStop, s.timerAt = nil, time.Time{}
		}
		return
	}
	if s.timerStop != nil && !s.timerAt.After(next) {
		return
	}
	if s.timerStop != nil {
		s.timerStop()
	}
	s.timerGen++
	gen := s.timerGen
	fire := func() { b.flushUnrestorable(gen) }
	d := max(next.Sub(s.clock()), 0)
	if s.after != nil {
		s.timerStop = s.after(d, fire)
	} else {
		s.timerStop = time.AfterFunc(d, fire).Stop
	}
	s.timerAt = next
}

// flushUnrestorable is timer gen firing: within the pages' lifetime, it
// reads the owed directory again if due (paging what it long could not
// read), writes the debts due a write, sends the hosts due a page, and
// sets the timer for the next.
func (b *ExecBackend) flushUnrestorable(gen uint64) {
	s := &b.unrestorable
	life, _ := s.lifetime()
	s.mu.Lock()
	if s.timerGen == gen {
		s.timerStop, s.timerAt = nil, time.Time{}
	}
	reload := !s.reloadDue.IsZero() && !s.reloadDue.After(s.clock())
	s.mu.Unlock()
	if s.stopped.Load() {
		return
	}
	select {
	case s.slot <- struct{}{}:
	case <-life.Done():
		return
	}
	if life.Err() == nil {
		if reload {
			b.loadOwed()
			b.sendUnreadable(life)
		}
		s.persistOwed(b.DataDir, false)
		b.sendPages(life, s.owedHosts(owedDue))
	}
	<-s.slot
	b.armUnrestorable()
}

// sendPages sends hosts in pages of up to unrestorablePageMaxHosts, each
// checked against what is still owed just before it goes and settled on
// its answer. Nothing is sent once ctx has ended, which is checked before
// each page, under the state's lock, and just before the send (round 11,
// Astra P2-2). The caller holds the slot.
func (b *ExecBackend) sendPages(ctx context.Context, hosts []owedHost) {
	send := b.unrestorablePager()
	if send == nil {
		return
	}
	s := &b.unrestorable
	for len(hosts) > 0 {
		if ctx.Err() != nil {
			return
		}
		n := min(len(hosts), unrestorablePageMaxHosts)
		page := s.current(ctx, hosts[:n])
		hosts = hosts[n:]
		if len(page) == 0 {
			continue
		}
		subject, body := b.unrestorablePage(page)
		pctx, cancel := context.WithTimeout(ctx, unrestorablePageTimeout)
		if pctx.Err() != nil {
			cancel()
			return
		}
		perr := send(pctx, alerting.LevelIncident, subject, body)
		cancel()
		switch {
		case perr == nil, errors.Is(perr, alerting.ErrNoSink):
		case errors.Is(perr, alerting.ErrPartlyDelivered):
			log.Printf("activator: the page for the unrestorable backups of %s reached some sinks, not all: %v", owedHostList(page), perr)
		default:
			log.Printf("activator: the page for the unrestorable backups of %s failed, sending again in %v: %v", owedHostList(page), unrestorableRetryEvery, perr)
		}
		s.settlePage(b.DataDir, page, perr)
	}
}

// The page for owed files that cannot be read (round 11, Fable P3: a
// record that stays unreadable is said once, not retried in silence).
// Approved copy (Paul, 2026-12-22).
const (
	unrestorableUnreadableSubject = "Records of owed unrestorable-backup pages cannot be read"
	// followed by a blank line and one unrestorableUnreadableLine each.
	unrestorableUnreadableBody = "The agent cannot read these records of instances owed an unrestorable-backup page, so it cannot tell which instances they name. Each is kept and read again every five minutes, and paged as soon as it can be read."
	// the record's path, and the error reading it.
	unrestorableUnreadableLine = "%s: %s"
)

// unrestorableUnreadableAfter is how many readings in a row must fail
// before an owed file, or the owed directory, is paged as unreadable:
// about ten minutes, past a passing fault.
const unrestorableUnreadableAfter = 3

// sendUnreadable pages, once each in this process, the owed files (or the
// directory) unrestorableUnreadableAfter readings in a row could not read;
// one nobody got is tried at the next reading. The caller holds the slot.
func (b *ExecBackend) sendUnreadable(ctx context.Context) {
	send := b.unrestorablePager()
	if send == nil {
		return
	}
	s := &b.unrestorable
	s.mu.Lock()
	var paths, lines []string
	for path, u := range s.unreadable {
		if u.reads >= unrestorableUnreadableAfter && !u.paged {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	paths = paths[:min(len(paths), unrestorablePageMaxHosts)]
	for _, path := range paths {
		lines = append(lines, fmt.Sprintf(unrestorableUnreadableLine, path, s.unreadable[path].err))
	}
	s.mu.Unlock()
	if len(paths) == 0 || ctx.Err() != nil {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, unrestorablePageTimeout)
	perr := send(pctx, alerting.LevelIncident, unrestorableUnreadableSubject, unrestorableUnreadableBody+"\n\n"+strings.Join(lines, "\n"))
	cancel()
	if perr != nil && !errors.Is(perr, alerting.ErrPartlyDelivered) {
		log.Printf("activator: the page for the unreadable owed unrestorable pages %s failed, sending again at the next reading: %v", strings.Join(paths, ", "), perr)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, path := range paths {
		if u := s.unreadable[path]; u != nil {
			u.paged = true
		}
	}
}

// startUnrestorablePaging begins the pages' lifetime with the Service's
// (Service.Start, through SplitBackend in production): every host an
// earlier agent left owed a page is owed again here (loadOwed), so it is
// paged with no wake. With no pager there is nobody to page, and the owed
// files are left for an agent that has one.
func (b *ExecBackend) startUnrestorablePaging() {
	if b.DataDir == "" || b.unrestorablePager() == nil {
		return
	}
	dir := filepath.Join(b.DataDir, UnrestorablePagedDir, unrestorableOwedDir)
	if err := safefile.ReapStages(dir, unrestorableStageAge); err != nil {
		log.Printf("activator: reap the writer's leftovers in %s: %v", dir, err)
	}
	b.loadOwed()
	b.armUnrestorable()
}

// loadOwed reads the owed directory and owes again every host it records
// that is not owed already. What it does with a file:
//   - the writer's own staging entry (safefile.IsStageName): left to the
//     reaper, unmentioned;
//   - not a regular file: said in the log and left;
//   - gone since the listing: nothing;
//   - unreadable (as is a directory that cannot be listed): kept, read
//     again after unrestorableRetryEvery, and paged after
//     unrestorableUnreadableAfter failed readings (sendUnreadable);
//   - malformed (errOwedMalformed): removed, loudly;
//   - a host whose stamp records this debt's id: removed, and said;
//   - a host this process paged inside the hour: left (round 12);
//   - otherwise owed. A Since from the future is owed from now and a bad
//     id is replaced, each written again and said: never dropped.
//
// Every host one reading owes is paged together (round 12, Astra P1-1), at
// the earliest of their Since plus a window, or at once if that has passed
// (round 13, Astra P1), and never later than a window from now. So a
// restart never makes a debt due later than its own Since plus one window,
// and a debt that arrives later cannot extend it. A mended host's Since is
// now, so it counts as due now: a record whose rewrite keeps failing still
// pages under restarts quicker than a window. A path that could not be
// read keeps its failure count and paged mark until it is read or found
// gone (round 12, Astra P2-5).
func (b *ExecBackend) loadOwed() {
	dir := filepath.Join(b.DataDir, UnrestorablePagedDir, unrestorableOwedDir)
	s := &b.unrestorable
	failed, seen, complete := map[string]error{}, map[string]bool{}, false
	var loaded []*owedHost
	now := s.clock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.ready()
		var due time.Time
		for _, h := range loaded {
			if due.IsZero() || h.due.Before(due) {
				due = h.due
			}
		}
		if due.Before(now) {
			due = now
		}
		if latest := now.Add(unrestorablePageWindow); due.After(latest) {
			due = latest // a Since inside the clock skew, ahead of now
		}
		for _, h := range loaded {
			h.due = due
			log.Printf("activator: %s: owed an unrestorable-backup page since %s; it is sent at %s", h.host, h.since.Format(time.RFC3339), due.Format(time.RFC3339))
		}
		if due.After(s.windowEnd) {
			s.windowEnd = due
		}
		s.reloadDue = time.Time{}
		if len(failed) > 0 {
			s.reloadDue = s.clock().Add(unrestorableRetryEvery)
		}
		for path := range s.unreadable {
			if failed[path] == nil && (complete || seen[path]) {
				delete(s.unreadable, path)
			}
		}
		for path, err := range failed {
			u := s.unreadable[path]
			if u == nil {
				u = &unreadableOwed{}
				s.unreadable[path] = u
			}
			u.reads++
			u.err = err.Error()
		}
	}()
	d, err := safefile.OpenDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		complete = true
		return
	}
	if err != nil {
		log.Printf("activator: read the owed unrestorable pages in %s: %v; reading again in %v", dir, err, unrestorableRetryEvery)
		failed[dir] = err
		return
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	complete = err == nil
	if err != nil {
		log.Printf("activator: read the owed unrestorable pages in %s: %v; reading again in %v", dir, err, unrestorableRetryEvery)
		failed[dir] = err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		h, err := b.loadOwedEntry(dir, e, now)
		if err != nil {
			failed[path] = err
			continue
		}
		seen[path] = true
		if h != nil {
			loaded = append(loaded, h)
		}
	}
}

// loadOwedEntry is loadOwed's work on one entry: its file work holds only
// the stripe of its name (fileLock), and mu only to owe the host (round 11,
// Astra P2-3). It returns the host it owed, whose due is its Since plus a
// window, and the error of a file kept because it could not be read.
func (b *ExecBackend) loadOwedEntry(dir string, e fs.DirEntry, now time.Time) (*owedHost, error) {
	path := filepath.Join(dir, e.Name())
	if safefile.IsStageName(e.Name()) {
		return nil, nil
	}
	if !e.Type().IsRegular() {
		log.Printf("activator: %s is not an owed unrestorable page (not a regular file); left in place", path)
		return nil, nil
	}
	s := &b.unrestorable
	fl := s.fileLock(e.Name())
	fl.Lock()
	defer fl.Unlock()
	if s.fileOp != nil {
		s.fileOp(path)
	}
	rec, err := readOwedFile(path, e.Name())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if errors.Is(err, errOwedMalformed) {
		log.Printf("activator: ALERT: the owed unrestorable page %s is %v; removed, and nobody is paged from it", path, err)
		if err := safefile.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("activator: remove %s: %v", path, err)
		}
		return nil, nil
	}
	if err != nil {
		log.Printf("activator: read the owed unrestorable page %s: %v; kept, and read again in %v", path, err, unrestorableRetryEvery)
		return nil, err
	}
	if st, ok := readUnrestorableStamp(rec.Host, unrestorableStampPath(b.DataDir, rec.Host)); ok && validDebtID(rec.ID) && st.debt == rec.ID {
		log.Printf("activator: %s: its unrestorable page was delivered at %s; its owed file is removed", rec.Host, st.at.Format(time.RFC3339))
		removeOwedFile(rec.Host, path)
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready()
	if _, owed := s.owed[rec.Host]; owed {
		return nil, nil
	}
	if last, seen := s.delivered[rec.Host]; seen && now.Sub(last) < unrestorablePageEvery {
		return nil, nil
	}
	h := &owedHost{host: rec.Host, staged: rec.Staged, reason: rec.Reason, since: rec.Since, id: rec.ID,
		due: rec.Since.Add(unrestorablePageWindow)}
	if !stampCounts(h.since, now) {
		log.Printf("activator: %s: its owed unrestorable page gives a time ahead of this clock (%s); it is owed from now", rec.Host, rec.Since.Format(time.RFC3339))
		h.since, h.persistDue, h.due = now, now, now
	}
	if !validDebtID(h.id) {
		log.Printf("activator: %s: its owed unrestorable page has no debt id; it is given one and written again", rec.Host)
		h.id, h.persistDue = newDebtID(), now
	}
	s.owed[rec.Host] = h
	return h, nil
}

// unrestorableStop is Service.Shutdown's stop of the pages: wakesJoined
// says its cancelled wakes have resolved, and end waits for the stop
// within the Shutdown's budget. Nil (a backend that does not page) does
// nothing.
type unrestorableStop struct {
	ctx       context.Context
	wakes     chan struct{}
	wakesOnce sync.Once
	reported  chan struct{} // the log names every owed host
	done      chan struct{}
	joined    bool // the worker joined any send in flight; read after done
}

func (st *unrestorableStop) wakesJoined() {
	if st != nil {
		st.wakesOnce.Do(func() { close(st.wakes) })
	}
}

func (st *unrestorableStop) end() {
	if st == nil {
		return
	}
	st.wakesJoined()
	// At most one fallback line, when the pages' state is held past ctx;
	// the worker's named lines may follow it.
	if !closedWithin(st.ctx, st.reported) {
		log.Printf("activator: ALERT: stopping: the shutdown's time ran out before the hosts owed an unrestorable-backup page were named; a page no file records may not be sent")
	} else if !closedWithin(st.ctx, st.done) || !st.joined {
		log.Printf("activator: stopping: the shutdown's time ran out while an unrestorable page was in flight; if its file stands it is paged again at the next start")
	}
}

// closedWithin reports whether ch closed before ctx ended, preferring ch.
func closedWithin(ctx context.Context, ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-ctx.Done():
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// stopUnrestorablePaging ends the pages' lifetime with the Service's
// (Service.Shutdown, through SplitBackend in production), without waiting
// for anything: no timer fires again, no timer's send starts from here,
// and a send in flight is ended (the lifetime ends at once). Its worker,
// finishUnrestorablePaging, does the rest within ctx, the Shutdown's own
// budget, beside the children's stops rather than ahead of them.
func (b *ExecBackend) stopUnrestorablePaging(ctx context.Context) *unrestorableStop {
	s := &b.unrestorable
	s.stopped.Store(true)
	_, endLife := s.lifetime()
	endLife()
	st := &unrestorableStop{ctx: ctx, wakes: make(chan struct{}), reported: make(chan struct{}), done: make(chan struct{})}
	go b.finishUnrestorablePaging(st)
	return st
}

// finishUnrestorablePaging is a stop's worker. A stop sends nothing
// (round 12): it stops the timer, writes every debt kept only in memory,
// and once the wakes have joined, or ctx ends, writes again, for what
// they owed. It then names each owed host in the log, one line each,
// before end returns (round 13, Astra P2): a debt no file could record
// gets an ALERT line, as its page may never be sent. If the state is held
// past ctx, end first logs one fallback ALERT that names no host, and the
// named lines follow if the process lives on. Last it joins a send
// or settlement already in flight, within ctx (Astra P1-3: a page a sink
// accepted is normally stamped before the agent exits). A debt a file
// records is paged at the next start, so delivery is at least once: a
// page whose settlement the exit cut short is sent again then.
func (b *ExecBackend) finishUnrestorablePaging(st *unrestorableStop) {
	defer close(st.done)
	s := &b.unrestorable
	s.mu.Lock()
	s.ready()
	if s.timerStop != nil {
		s.timerStop()
		s.timerStop, s.timerAt = nil, time.Time{}
	}
	s.mu.Unlock()
	s.persistOwed(b.DataDir, true)
	select {
	case <-st.wakes:
	case <-st.ctx.Done():
	}
	s.persistOwed(b.DataDir, true)
	for _, h := range s.owedHosts(func(*owedHost, time.Time) bool { return true }) {
		if h.persistDue.IsZero() {
			log.Printf("activator: stopping: %s is owed an unrestorable-backup page; it is recorded on disk and paged at the next start", h.host)
		} else {
			log.Printf("activator: ALERT: stopping: %s is owed an unrestorable-backup page that no file could record; its page may not be sent", h.host)
		}
	}
	close(st.reported)
	select {
	case s.slot <- struct{}{}:
		<-s.slot
		st.joined = true
	case <-st.ctx.Done():
	}
}

// unrestorablePaging is a backend whose unusable-backup pages live as long
// as the Service: Service.Start begins them and Service.Shutdown ends them.
type unrestorablePaging interface {
	startUnrestorablePaging()
	stopUnrestorablePaging(ctx context.Context) *unrestorableStop
}

// startUnrestorablePaging is Service.Start's: the backend's pages begin.
func (a *Service) startUnrestorablePaging() {
	if p, ok := a.backend.(unrestorablePaging); ok {
		p.startUnrestorablePaging()
	}
}

// stopUnrestorablePaging is Service.Shutdown's: the backend's pages end,
// within ctx; nil when the backend does not page.
func (a *Service) stopUnrestorablePaging(ctx context.Context) *unrestorableStop {
	if p, ok := a.backend.(unrestorablePaging); ok {
		return p.stopUnrestorablePaging(ctx)
	}
	return nil
}

// owedHostList is the hosts of a page, for the log.
func owedHostList(hosts []owedHost) string {
	names := make([]string, len(hosts))
	for i, h := range hosts {
		names[i] = h.host
	}
	return strings.Join(names, ", ")
}

// Production gives the Service a SplitBackend (internal/host's runAgent),
// so the pages' lifetime must reach the exec backend through it (round 9,
// P1). These fail the build if either stops carrying it. UnitBackend never
// pages about an unusable backup and needs neither.
var (
	_ unrestorablePaging = (*ExecBackend)(nil)
	_ unrestorablePaging = (*SplitBackend)(nil)
)

// startUnrestorablePaging passes the pages' start to the exec backend,
// which owns them.
func (b *SplitBackend) startUnrestorablePaging() {
	if p, ok := b.Exec.(unrestorablePaging); ok {
		p.startUnrestorablePaging()
	}
}

// stopUnrestorablePaging passes the pages' stop to the exec backend.
func (b *SplitBackend) stopUnrestorablePaging(ctx context.Context) *unrestorableStop {
	if p, ok := b.Exec.(unrestorablePaging); ok {
		return p.stopUnrestorablePaging(ctx)
	}
	return nil
}
