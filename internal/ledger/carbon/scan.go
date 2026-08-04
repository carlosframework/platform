package carbon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// record is the ENTIRE shape a transcript line is decoded into, and it is
// the privacy boundary (Global Constraints: "transcripts are read for usage
// sums only, never content"). There is no field for message content, cwd,
// gitBranch, model, tool results or attachments — not because they are
// filtered out later, but because encoding/json has nowhere to put them.
// A field added here is a field that can reach a payload, so adding one is
// a deliberate act that contract_test.go will refuse until it is argued.
type record struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	SessionID string `json:"sessionId"`
	Message   struct {
		ID    string `json:"id"`
		Usage struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// maxLineBytes and maxTranscriptFiles are the constants above, as variables,
// so the two refusal paths can be exercised against a fixture small enough
// to check into a repo. Nothing outside this package's tests changes them,
// and the tests that do are not parallel.
var (
	maxLineBytes       = MaxLineBytes
	maxTranscriptFiles = MaxTranscriptFiles
)

// transcriptExt is the only kind of file this package opens. Everything else
// under ~/.claude/projects — settings, locks, editor droppings — is walked
// past without being read.
const transcriptExt = ".jsonl"

// Day is one UTC day's bucket. sessionIDs are counted and NEVER published —
// only their cardinality reaches a payload (ruling 10), which is why the set
// is unexported and no accessor returns it.
type Day struct {
	Date             string
	OutputTokens     int64
	FreshInputTokens int64
	CacheReadTokens  int64
	Messages         int
	sessionIDs       map[string]struct{}
}

type Scan struct {
	Days          map[string]*Day
	FilesScanned  int
	FilesSkipped  int    // mtime older than the window — cannot hold a message inside it
	SkippedLines  int    // exceeded maxLineBytes
	DuplicateMsgs int    // message ids seen again, from streaming or from a fork
	OldestFileDay string // from mtimes only, no read: what the prune horizon is eating
}

// ScanTranscripts walks root recursively (subagent transcripts live two
// levels down, at <project>/<session>/subagents/*.jsonl, and are most of the
// spend), reads only files whose mtime is at or after from — an append-only
// transcript last written before the window cannot hold a message inside it
// — and buckets every assistant message's usage by the UTC date of its
// timestamp, DEDUPED BY message.id across the whole scan.
//
// The global id set is load-bearing three times over, all measured: streaming
// writes a message's line repeatedly with identical usage (1131 assistant
// lines, 515 distinct ids in one file — a 2.5x over-count if summed naively),
// resuming a session copies its history into a new file under a new session
// id (23 of 2248 ids appeared twice in one project dir), and both of those
// happen inside subagent files too.
//
// Refusals rather than truncation: more than maxTranscriptFiles files is a
// hard error and no Scan, because "every published number is an aggregate
// over a whole window, or it is not published". A malformed line is skipped
// silently (a transcript being appended to while it is read can end
// mid-line); an overlong one is skipped and COUNTED, because that is a line
// whose numbers are genuinely missing from the total.
func ScanTranscripts(ctx context.Context, root string, from, to time.Time) (*Scan, error) {
	s := &Scan{Days: map[string]*Day{}}
	// The dedup set spans the whole scan, not one file: see above.
	seen := map[string]struct{}{}

	var files []string
	var oldest time.Time
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), transcriptExt) {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		// Stat only. OldestFileDay must cover the files the window skips —
		// they are precisely the ones the prune horizon is about to eat, and
		// reading them to find that out would defeat the skip.
		if oldest.IsZero() || fi.ModTime().Before(oldest) {
			oldest = fi.ModTime()
		}
		if fi.ModTime().Before(from) {
			s.FilesSkipped++
			return nil
		}
		// The cap bounds the files actually READ, so a machine with a long
		// archive of old transcripts is not refused for files the window
		// already skipped.
		if len(files) >= maxTranscriptFiles {
			return fmt.Errorf("carbon: more than %d transcript files to read under %s — refusing to publish a number from a scan that would have to stop early", maxTranscriptFiles, root)
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !oldest.IsZero() {
		s.OldestFileDay = oldest.UTC().Format(dateLayout)
	}

	// Sorted so a scan of the same tree twice buckets the same first
	// occurrence of a duplicated id, and so the session attributed to a
	// deduped message does not depend on directory iteration order.
	sort.Strings(files)
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := s.scanFile(p, seen, from, to); err != nil {
			return nil, err
		}
		s.FilesScanned++
	}
	return s, nil
}

func (s *Scan) scanFile(path string, seen map[string]struct{}, from, to time.Time) error {
	f, err := os.Open(path)
	if err != nil {
		// A transcript that vanished between the walk and the read is a
		// session that ended; anything else is a real failure and the scan
		// must not quietly return a smaller number for it.
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 64<<10)
	var (
		buf     []byte
		tooLong bool
	)
	for {
		frag, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Mid-line. Keep accumulating until the cap, then keep READING
			// (discarding) until the newline — bufio.Scanner would abandon
			// the rest of the file here, costing every message after the
			// long line.
			if !tooLong && len(buf)+len(frag) > maxLineBytes {
				tooLong = true
				buf = nil
			}
			if !tooLong {
				buf = append(buf, frag...)
			}
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("carbon: reading %s: %w", path, err)
		}
		line := frag
		if len(buf) > 0 {
			line = append(buf, frag...)
		}
		line = trimLine(line)
		// tooLong catches a line that outgrew the read buffer on its way
		// here; the length check catches one that fitted in the buffer but
		// is still over the cap. Both are counted, never truncated: a line
		// this scan could not read is a line whose numbers are genuinely
		// missing from the total, and the count is how the operator finds
		// out.
		switch {
		case tooLong || len(line) > maxLineBytes:
			s.SkippedLines++
		default:
			s.consume(line, seen, from, to)
		}
		buf, tooLong = nil, false
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// consume decodes one line and, if it is an assistant message inside the
// window that has not been seen before, adds its usage to its UTC day.
// A line that does not decode is skipped without comment: a transcript being
// appended to while it is read can end in a half-written line, and one bad
// line must never cost the file's other messages.
func (s *Scan) consume(line []byte, seen map[string]struct{}, from, to time.Time) {
	line = trimLine(line)
	if len(line) == 0 {
		return
	}
	var rec record
	if err := json.Unmarshal(line, &rec); err != nil {
		return
	}
	if rec.Type != "assistant" {
		return
	}
	ts, err := time.Parse(time.RFC3339, rec.Timestamp)
	if err != nil {
		return
	}
	ts = ts.UTC()
	if ts.Before(from) || ts.After(to) {
		return
	}
	if id := rec.Message.ID; id != "" {
		// Measured: every one of 4972 assistant lines sampled carried an id,
		// so an empty one is not the streaming-repeat case. It is counted
		// rather than dropped — under-counting a real message is as
		// dishonest as double-counting one, and only the id-bearing lines
		// have a demonstrated duplicate hazard.
		if _, dup := seen[id]; dup {
			s.DuplicateMsgs++
			return
		}
		seen[id] = struct{}{}
	}

	date := ts.Format(dateLayout)
	d, ok := s.Days[date]
	if !ok {
		d = &Day{Date: date, sessionIDs: map[string]struct{}{}}
		s.Days[date] = d
	}
	u := rec.Message.Usage
	d.OutputTokens += u.OutputTokens
	// Cache CREATION is fresh input the model actually read; cache READS are
	// not (ruling 8) — the name "fresh" is the field's own argument.
	d.FreshInputTokens += u.InputTokens + u.CacheCreationInputTokens
	d.CacheReadTokens += u.CacheReadInputTokens
	d.Messages++
	if rec.SessionID != "" {
		d.sessionIDs[rec.SessionID] = struct{}{}
	}
}

func trimLine(line []byte) []byte {
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	return line
}

// Sum totals an inclusive day range. Sessions is the size of the UNION of
// the range's session sets, not the sum of per-day counts: one session that
// ran across midnight is one session, and adding the days would publish two.
//
// WARNING: the range test below is a LEXICOGRAPHIC string comparison. That is
// exact for zero-padded YYYY-MM-DD — and meaningless for anything else, which
// is why p is validated here rather than trusted. An invalid period yields a
// ZERO Usage, including a zero SkippedLines: nothing was summed, so there is
// no total to qualify, and a caller that skipped Period.Valid() gets an
// obviously-empty answer instead of whatever happened to sort inside a
// garbage bound. Sum has no error to return by design — every publishing path
// calls Valid() first and reports its own message — so this is the shape the
// refusal has to take.
func (s *Scan) Sum(p Period) Usage {
	if err := p.Valid(); err != nil {
		return Usage{}
	}
	u := Usage{SkippedLines: s.SkippedLines}
	sessions := map[string]struct{}{}
	for date, d := range s.Days {
		if date < p.Start || date > p.End {
			continue
		}
		u.OutputTokens += d.OutputTokens
		u.FreshInputTokens += d.FreshInputTokens
		u.CacheReadTokens += d.CacheReadTokens
		u.Messages += d.Messages
		for id := range d.sessionIDs {
			sessions[id] = struct{}{}
		}
	}
	u.Sessions = len(sessions)
	return u
}

// DaysWithUsage is every UTC day the scan found at least one counted message
// on, sorted. It is what the genesis "earliest local transcript day" and
// `carlos ledger check`'s owed-days list are both built from.
func (s *Scan) DaysWithUsage() []string {
	out := make([]string, 0, len(s.Days))
	for date, d := range s.Days {
		if d.Messages > 0 {
			out = append(out, date)
		}
	}
	sort.Strings(out)
	return out
}

// DefaultRoot is where this machine's transcripts live: $CLAUDE_PROJECTS_DIR
// when set (which is also how the tests and -transcripts point at a fixture
// tree), else ~/.claude/projects.
func DefaultRoot() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_PROJECTS_DIR")); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("carbon: cannot locate the home directory holding ~/.claude/projects: %w", err)
	}
	return filepath.Join(home, ".claude", "projects"), nil
}
