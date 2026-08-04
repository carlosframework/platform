package prompts

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/carlosframework/platform/internal/ledger/prompts/control"
	"github.com/carlosframework/platform/internal/ledger/prompts/leakscan"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
	"github.com/carlosframework/platform/internal/ledger/prompts/store"
	"github.com/carlosframework/platform/internal/ledger/prompts/transcript"
)

// BuildCorpus is the whole §5.2 pipeline:
//
//	discover → read content → redact → merge into the retained corpus →
//	re-pass the WHOLE retained corpus through today's rules → summarise
//	(cache-first) → shard → write staging → leakscan → promote
//
// It returns an error and promotes NOTHING on any leakscan hit, on any
// undisposed crown-jewel flag, and on any corpus file over the blob cap.
// Staging survives a failure on purpose: a refused corpus is the thing an
// operator most needs to read.
func BuildCorpus(ctx context.Context, st *store.Store, o BuildOpts) (*BuildResult, error) {
	if st == nil {
		return nil, fmt.Errorf("prompts: no store — a build writes local state before it writes a corpus")
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	generatedAt := now().UTC().Format(time.RFC3339)

	// The redactor is built FIRST, because it is the one input that can be
	// invalid: redact.New refuses a personal entry that collides with a label
	// keyword the rest of the chain reads, and a sentinel too short to be
	// anything but a corpus-wide delete. Both are silent catastrophes at build
	// time and loud ones here — and here is before a transcript is opened.
	red, err := redact.New(o.Personal, o.Sentinels)
	if err != nil {
		return nil, err
	}

	paths, err := transcript.Discover(o.Root, 0)
	if err != nil {
		return nil, err
	}
	discovered := make(map[string]string, len(paths))
	sessionPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		id := sessionIDFromPath(p)
		if !sessionIDRe.MatchString(id) {
			// A .jsonl under the transcript root whose basename is not a
			// session id is not a session — an editor dropping, a hand-saved
			// export, something another tool left. It is walked past rather
			// than refused: store would reject the id on the path-traversal
			// check and take the whole build down with it, and refusing to
			// build at all because of a stray file is not fail-closed, it is
			// just failed. Nothing about it is published either way.
			continue
		}
		discovered[id] = p
		sessionPaths = append(sessionPaths, p)
	}
	retained, err := st.SessionIDs()
	if err != nil {
		return nil, err
	}
	retainedSet := make(map[string]bool, len(retained))
	for _, id := range retained {
		retainedSet[id] = true
	}

	if err := checkControls(o.Controls, discovered, retainedSet); err != nil {
		return nil, err
	}

	// §6.3's mandatory centralised-service sweep, scored over the RAW
	// transcripts and BEFORE any content is read into a corpus. A flagged
	// session is unpublishable until the contributor has said what to do
	// about it; there is no fourth option and no --force.
	//
	// An EMPTY term list is refused rather than treated as "nothing to check".
	// Design decision 8 makes this check mandatory IN CODE, and a build that
	// skipped it on an empty slice would make it mandatory only in a caller —
	// with the second consequence that the terms would also be missing from
	// leakscan's literal set, so a corpus naming three crown jewels in a
	// published prompt would promote cleanly. Zero terms is the state a
	// forgotten flag produces, and it is the one state that must not read as
	// "no crown jewels to worry about".
	if len(o.CrownJewels) == 0 {
		return nil, fmt.Errorf("prompts: no crown-jewel term list — §6.3's centralised-service sweep is mandatory and an empty list would silently disable both it and the scanner's literal check. Pass the reviewed list (docs/ledgers/prompts-crownjewels.txt)")
	}
	// Scored over SESSION paths only: a stray .jsonl is not a session, and
	// flagging one produces a "session id" no sessions-file verb can dispose
	// of — control's parser rejects every id that is not a UUID or an
	// agent-<hex>, so the build would be permanently stuck behind a refusal
	// whose own remedy the parser refuses to accept.
	flags, err := control.Sweep(o.CrownJewels, sessionPaths, o.Threshold)
	if err != nil {
		return nil, err
	}
	if undisposed := control.Undisposed(flags, o.Controls); len(undisposed) > 0 {
		return nil, undisposedErr(undisposed)
	}

	b := &builder{
		st:          st,
		red:         red,
		opts:        o,
		generatedAt: generatedAt,
		discovered:  discovered,
		retained:    retainedSet,
		summaries:   map[string]string{},
	}
	return b.run(ctx)
}

// builder is one build's working state. It exists so the pipeline's stages can
// be read in order rather than as one function with nine locals.
type builder struct {
	st          *store.Store
	red         *redact.Redactor
	opts        BuildOpts
	generatedAt string

	discovered map[string]string // id → raw transcript path
	retained   map[string]bool   // id → retained before this build

	rows       []SessionRow
	turns      map[string][]corpusTurn // published turns, per session
	prompts    []promptEntry
	cached     map[string]string // the summary cache as it was found
	summaries  map[string]string // the live summary cache, rebuilt from scratch
	totals     Totals
	staged     Manifest // the manifest as staged — never re-derived afterwards
	redacted   map[string]int
	shardCount int
	newIDs     []string
}

func (b *builder) run(ctx context.Context) (*BuildResult, error) {
	b.turns = map[string][]corpusTurn{}
	b.redacted = allCategories()

	prior, err := b.priorRows()
	if err != nil {
		return nil, err
	}
	if b.cached, err = b.st.Summaries(); err != nil {
		return nil, err
	}

	ids := b.sessionIDs()
	for _, id := range ids {
		if err := b.session(ctx, id, prior[id]); err != nil {
			return nil, err
		}
	}
	// Written back with the LIVE keys only. store prunes nothing itself, so a
	// grown session's stale "<id>:<turns>" entry is dropped by being left out
	// of the map that replaces the file.
	//
	// This write happens under DryRun TOO, and that is the one deliberate
	// exception to "a dry run writes nothing outside staging". The budget is
	// spent the moment the request goes out; throwing the ANSWER away is
	// strictly more expensive than keeping it, and it would make the runbook's
	// own dry-run-first sequence pay for every summary twice — which is exactly
	// what -max-calls exists to stop. The rule the exception follows: skip the
	// writes that change WHAT is built (the retained session, the promotion);
	// keep the write that only changes what it COSTS. Nothing about a cached
	// summary publishes it — a session later withheld publishes a tombstone
	// whatever the cache holds.
	if err := b.st.SaveSummaries(b.summaries); err != nil {
		return nil, err
	}

	sortRows(b.rows)
	if len(b.rows) > maxSessions {
		return nil, fmt.Errorf("prompts: %d sessions exceeds the index cap of %d — index.json is a document the page reads whole, so this refuses rather than truncating it. Omit older sessions (`omit <id>` in the sessions file) or archive them; §6.1's \"omitted, never zeroed or guessed\" applies to a truncated index as much as to a truncated count", len(b.rows), maxSessions)
	}

	stage, err := b.stage()
	if err != nil {
		return nil, err
	}
	if err := b.verify(stage); err != nil {
		return nil, err
	}
	// The scan has passed either way; only the promotion is conditional. Under
	// -dry-run the caller is handed the STAGING directory, because that is the
	// corpus these numbers describe and the one the runbook says to read.
	dir := stage.dir
	if !b.opts.DryRun {
		if err := b.st.Promote(); err != nil {
			return nil, err
		}
		var err error
		if dir, err = b.st.Build(); err != nil {
			return nil, err
		}
	}

	// The manifest and its sha are read back from STAGING rather than
	// re-derived. Re-marshalling would be the same bytes today and a silent
	// divergence the first time the manifest gained a field that depends on
	// the staging directory — publishing a hash of a blob that was never
	// uploaded, which is the one error the chain cannot survive.
	return &BuildResult{
		Index:    b.index(),
		Manifest: b.staged,
		Payload:  buildPayload(b.staged, stage.shas[ManifestFile], stage.bytes(), b.redacted, b.generatedAt),
		Dir:      dir,
		New:      b.newIDs,
	}, nil
}

// sessionIDs is every session this build accounts for: the ones on disk and
// the ones only the retained corpus still has. The union is design decision 3
// — a session pruned from ~/.claude/projects stays in the corpus rather than
// silently disappearing from the next manifest.
func (b *builder) sessionIDs() []string {
	seen := map[string]bool{}
	var out []string
	for id := range b.discovered {
		seen[id] = true
		out = append(out, id)
		if !b.retained[id] {
			b.newIDs = append(b.newIDs, id)
		}
	}
	for id := range b.retained {
		if !seen[id] {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	sort.Strings(b.newIDs)
	return out
}

// priorRows reads the LAST build's index. It is the only place a pruned
// session's models, dates and skip counts still exist — the retained corpus
// holds turns, not metadata — and it is where a re-passed session's
// already-published redaction counts are carried forward from.
//
// A prior index that exists and does not parse is a hard error. It is this
// package's own output; the only ways it stops parsing are tampering and a
// bug, and both are reasons to stop rather than to quietly republish a corpus
// with every pruned session's history reset to zero.
func (b *builder) priorRows() (map[string]SessionRow, error) {
	dir, err := b.st.Build()
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]SessionRow{}, nil // nothing promoted yet
		}
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, IndexFile))
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]SessionRow{}, nil
		}
		return nil, fmt.Errorf("prompts: reading the previous index: %w", err)
	}
	var idx Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, fmt.Errorf("prompts: the previous corpus's %s does not parse (%w) — refusing to rebuild from it, because every session it holds that has since pruned would silently lose its dates, models and published redaction counts. Move %s aside deliberately if it is genuinely corrupt", IndexFile, err, dir)
	}
	out := make(map[string]SessionRow, len(idx.Sessions))
	for _, r := range idx.Sessions {
		out[r.ID] = r
	}
	return out, nil
}

// session runs one session all the way from raw bytes (or retained ones) to a
// row, a corpus file and a slice of prompt entries.
func (b *builder) session(ctx context.Context, id string, prior SessionRow) error {
	ctl, hasCtl := b.opts.Controls[id]

	// An omitted session is not read, not retained and not counted anywhere
	// except the omitted total. It is the strongest disposition and it is
	// implemented as an absence, which is what makes it one.
	if hasCtl && ctl.Mode == control.ModeOmit {
		b.totals.Omitted++
		return nil
	}

	row := SessionRow{ID: id, Source: b.opts.Source, Contributor: b.opts.Contributor}
	var turns []transcript.Turn
	// One tally for the WHOLE session, closed only after summarisation: a
	// summary or a gist that comes back carrying an email is redacted like any
	// other published string, and a redaction the row does not count is a
	// marker the reader is shown beside a number that denies it.
	tally := redact.Tally{}
	// carried is what a PRUNED session already published, per category. A
	// discovered session is redacted from raw with today's rules, so its tally
	// is the whole count and there is nothing to carry.
	var carried map[string]int

	if path, ok := b.discovered[id]; ok {
		// On disk: redact from RAW, with today's rules, from scratch. The
		// tally is therefore the whole session's count rather than a delta,
		// and the retained copy is replaced with what raw says — transcripts
		// are append-only, so a file still on disk is the more current truth.
		s, err := transcript.ReadSession(path)
		if err != nil {
			return err
		}
		turns = b.redactTurns(s.Turns, tally)
		row.Models = b.redactStrings(s.Models, tally)
		row.StartedAt, row.EndedAt = s.StartedAt, s.EndedAt
		row.Prompts = s.Prompts
		row.Skipped = skipMap(s.Skipped)
	} else {
		// Pruned: the retained corpus is all there is. It is ALREADY redacted,
		// so this pass is §5.2's re-pass — it finds only what a rule added
		// since the last build finds, and those counts ADD to the ones already
		// published rather than replacing them.
		//
		// Counting the markers in the retained text INSTEAD would be exact for
		// this build and inconsistent with every discovered session, which
		// counts redactions PERFORMED: a structural rule that swallows an
		// earlier rule's marker performs two redactions and leaves one marker,
		// and the published prompt cap can truncate a marker away entirely. A
		// count that changed the first time a session pruned would be the
		// worse dishonesty. So the carry is the number, and markerFloor below
		// is what stops the carry from ever contradicting the material.
		loaded, err := b.st.LoadSession(id)
		if err != nil {
			return fmt.Errorf("prompts: loading retained session %s: %w", id, err)
		}
		turns = b.redactTurns(loaded, tally)
		row.Models = b.redactStrings(prior.Models, tally)
		row.StartedAt, row.EndedAt = prior.StartedAt, prior.EndedAt
		row.Skipped = prior.Skipped
		row.Prompts = countPrompts(turns)
		if prior.StartedAt == "" && len(turns) > 0 {
			// No prior row (a store restored without its corpus): the turns
			// still carry their own timestamps, which is better than nothing
			// and honest about being all there is.
			row.StartedAt, row.EndedAt = turns[0].TS, turns[len(turns)-1].TS
		}
		carried = copyCounts(prior.Redacted)
	}

	// Retained BEFORE the withheld check: a withheld session's redacted turns
	// stay in local state (which holds redacted material only) so that a later
	// `reviewed` disposition can publish it even after the raw transcript has
	// pruned. Withholding is a publishing decision, not a deletion.
	if !b.opts.DryRun {
		if err := b.st.SaveSession(id, turns); err != nil {
			return err
		}
	}

	if hasCtl && ctl.Mode == control.ModeWithhold {
		b.rows = append(b.rows, SessionRow{
			ID:          id,
			Source:      b.opts.Source,
			Contributor: b.opts.Contributor,
			Models:      []string{},
			StartedAt:   row.StartedAt,
			EndedAt:     row.EndedAt,
			Prompts:     row.Prompts,
			Withheld:    string(ctl.Reason),
		})
		b.totals.Withheld++
		b.totals.Sessions++
		b.totals.Prompts += row.Prompts
		b.redacted[string(redact.SessionWithheld)]++
		return nil
	}

	row.Reviewed = hasCtl && ctl.Mode == control.ModeReviewed
	row.Turns = len(turns)

	published, entries := b.publish(id, turns)
	b.turns[id] = published
	b.prompts = append(b.prompts, entries...)

	if err := b.summarise(ctx, id, &row, turns, published); err != nil {
		return err
	}
	if p := firstPrompt(turns); p != "" {
		row.FirstPrompt = snippet(p)
	}
	if p := lastPrompt(turns); p != "" {
		row.LastPrompt = snippet(p)
	}

	// The tally is closed here, after summarisation, and floored by what the
	// published material visibly shows.
	row.Redacted = addCounts(carried, tallyMap(tally))
	row.Redacted = markerFloor(row.Redacted, published, row.Summary, row.FirstPrompt, row.LastPrompt)
	row.Redactions = sumCounts(row.Redacted)

	b.rows = append(b.rows, row)
	b.totals.Sessions++
	b.totals.Prompts += row.Prompts
	b.totals.Redactions += row.Redactions
	if row.Reviewed {
		b.totals.SecurityReviewed++
	}
	if row.Summary != "" {
		b.totals.Summarised++
	}
	b.redacted = addCounts(b.redacted, row.Redacted)
	return nil
}

// redactTurns passes every published value through the chain — the prompt
// text, the assistant's gist SOURCE text, and the tool NAMES, which are
// published and are therefore content like any other.
func (b *builder) redactTurns(in []transcript.Turn, tally redact.Tally) []transcript.Turn {
	out := make([]transcript.Turn, len(in))
	for i, t := range in {
		out[i] = transcript.Turn{
			N:    t.N,
			Role: t.Role,
			TS:   t.TS,
			Text: b.red.String(t.Text, tally),
		}
		if len(t.Tools) > 0 {
			out[i].Tools = b.red.Walk(t.Tools, tally).([]string)
		}
	}
	return out
}

// redactStrings passes a published []string through the chain. Models go
// through it for the same reason tool names do: a model id is a string the
// corpus publishes, and the one published field that skipped the chain would
// be the one field an odd value could ride out on — today an unredactable
// model string would fail the leakscan instead of being redacted.
func (b *builder) redactStrings(v []string, tally redact.Tally) []string {
	if len(v) == 0 {
		return []string{}
	}
	return b.red.Walk(v, tally).([]string)
}

// markerFloor raises a row's per-category counts to at least the number of
// markers the PUBLISHED material actually shows.
//
// It is a no-op for every ordinary session — a tally of redactions performed
// is always >= the markers that survive, since a structural rule can swallow
// an earlier marker and the prompt cap can truncate one away. It exists for
// the one sequence where the carry has nothing to carry: a session withheld
// (its tombstone publishes no counts by design), then pruned, then
// re-dispositioned `reviewed`. Without this floor that row publishes
// `redactions: 0` in the same file as a `first_prompt` reading
// "mail me at ⟦redacted: email⟧" — not an undercount but a visible
// self-contradiction, which is worse than either number alone.
func markerFloor(counts map[string]int, turns []corpusTurn, extra ...string) map[string]int {
	seen := map[string]int{}
	count := func(s string) {
		for i := 0; i < len(s); {
			if cat, n := markerCatAt(s, i); n > 0 {
				seen[cat]++
				i += n
				continue
			}
			i++
		}
	}
	for _, t := range turns {
		count(t.Text)
		count(t.Gist)
		for _, name := range t.Tools {
			count(name)
		}
	}
	for _, s := range extra {
		count(s)
	}
	if counts == nil {
		counts = map[string]int{}
	}
	for cat, n := range seen {
		if counts[cat] < n {
			counts[cat] = n
		}
	}
	return counts
}

// publish turns redacted turns into the lines the corpus actually carries: a
// user turn's text, an assistant turn's tool names, and (once summarise has
// run) its gist. The assistant's own words are dropped here, and corpusTurn
// has nowhere to put them back.
func (b *builder) publish(id string, turns []transcript.Turn) ([]corpusTurn, []promptEntry) {
	out := make([]corpusTurn, 0, len(turns))
	var entries []promptEntry
	for _, t := range turns {
		ct := corpusTurn{N: t.N, Role: t.Role, TS: t.TS}
		if t.Role == "user" {
			ct.Text = truncate(t.Text, promptTextCap)
			entries = append(entries, promptEntry{Session: id, N: t.N, TS: t.TS, Text: ct.Text})
		} else {
			ct.Tools = t.Tools
		}
		out = append(out, ct)
	}
	return out, entries
}

// summarise fills the row's session line and every eligible reply's gist,
// cache-first (design decision 4). Everything that comes back out of a cache
// re-passes through TODAY's rules before it is used, so a category added later
// reaches a summary cached before it existed.
//
// A summariser failure is never a build failure: a row with no line falls back
// to its first prompt, and the operator is told how many are missing.
func (b *builder) summarise(ctx context.Context, id string, row *SessionRow, turns []transcript.Turn, published []corpusTurn) error {
	key := id + ":" + strconv.Itoa(len(turns))
	if line, ok := b.cached[key]; ok {
		row.Summary = b.red.String(line, nil)
	} else if b.opts.Summariser != nil {
		line, err := b.opts.Summariser.Session(ctx, promptTexts(turns))
		if err == nil && strings.TrimSpace(line) != "" {
			row.Summary = b.red.String(line, nil)
		}
	}
	if row.Summary != "" {
		b.summaries[key] = row.Summary
	}
	return b.gists(ctx, id, turns, published)
}

// gists fills each substantial assistant reply's one-line gist. The cache key
// is the turn ORDINAL alone: a turn's bytes never change once written, so the
// ordinal is a permanent key and a growing session never re-pays for gists it
// already has.
func (b *builder) gists(ctx context.Context, id string, turns []transcript.Turn, published []corpusTurn) error {
	cached, err := b.st.Gists(id)
	if err != nil {
		return err
	}
	live := map[string]string{}

	// eligible is every assistant turn with enough reply text to be worth a
	// line (§8's "substantial"). A tool-only turn has empty Text BY DESIGN —
	// it is not a missing reply, it is a turn that said nothing — and it is
	// gated out here rather than treated as a gap.
	var want []int
	var ask []string
	for i, t := range turns {
		if t.Role != "assistant" || len(t.Text) < transcript.MinReplyChars {
			continue
		}
		k := strconv.Itoa(t.N)
		if g, ok := cached[k]; ok {
			live[k] = b.red.String(g, nil)
			published[i].Gist = live[k]
			continue
		}
		want = append(want, i)
		ask = append(ask, truncate(t.Text, transcript.MaxReplySource))
	}
	if len(want) > 0 && b.opts.Summariser != nil {
		got, err := b.opts.Summariser.Gists(ctx, ask)
		if err == nil && len(got) == len(ask) {
			for j, i := range want {
				g := b.red.String(strings.TrimSpace(got[j]), nil)
				if g == "" {
					continue
				}
				published[i].Gist = g
				live[strconv.Itoa(turns[i].N)] = g
			}
		}
	}
	// Written back with the live keys only, for the same reason the summary
	// cache is: a gist for a turn no longer in the session is dead weight. It
	// is written under DryRun as well — see SaveSummaries above for why a
	// preview keeps what it has already paid for.
	return b.st.SaveGists(id, live)
}

// stage writes every corpus file into a fresh staging directory: one
// <session>.jsonl per published session, the prompt shards, index.json, and
// the manifest that names all of them.
func (b *builder) stage() (*staging, error) {
	dir, err := b.st.Staging()
	if err != nil {
		return nil, err
	}
	s := newStaging(dir)

	// Sessions first: a row's byte count is a fact about its file, so the file
	// has to exist before the index that reports it.
	byteFor := map[string]int{}
	for _, row := range b.rows {
		turns, ok := b.turns[row.ID]
		if !ok || len(turns) == 0 {
			// A tombstone has no file, and neither does a session whose every
			// line the reader refused — its row still publishes, with the skip
			// counts that explain it.
			//
			// leakscan reads an empty staged file as "carries nothing to leak"
			// and returns no hits, so this is not a fail-closed requirement: it
			// is that a zero-byte blob is an object uploaded, hashed and
			// committed to by an append-only chain for the sake of holding
			// nothing. The row's skip counts say what happened; an empty file
			// would only say it again, permanently.
			continue
		}
		var body []byte
		for _, t := range turns {
			line, err := marshalLine(t)
			if err != nil {
				return nil, err
			}
			body = append(body, line...)
		}
		if err := s.add(row.ID+sessionExt, body); err != nil {
			return nil, err
		}
		byteFor[row.ID] = len(body)
	}
	for i := range b.rows {
		b.rows[i].Bytes = byteFor[b.rows[i].ID]
	}

	shards, err := b.shards()
	if err != nil {
		return nil, err
	}
	for i, body := range shards {
		if err := s.add(shardName(i), body); err != nil {
			return nil, err
		}
	}
	b.shardCount = len(shards)

	idxRaw, err := marshalDoc(b.index())
	if err != nil {
		return nil, err
	}
	if err := s.add(IndexFile, idxRaw); err != nil {
		return nil, err
	}

	b.staged = b.manifest(s)
	manRaw, err := marshalDoc(b.staged)
	if err != nil {
		return nil, err
	}
	// The manifest is staged so it can be scanned, uploaded and read like any
	// other file, but it is NOT in its own Files map: a manifest cannot name
	// its own hash, and the chain entry is what commits to it.
	if err := s.add(ManifestFile, manRaw); err != nil {
		return nil, err
	}
	if err := s.checkCaps(); err != nil {
		return nil, err
	}
	if err := s.write(); err != nil {
		return nil, err
	}
	return s, nil
}

// shards splits the prompt list, newest first, at the shard cap (ruling 5).
func (b *builder) shards() ([][]byte, error) {
	entries := append([]promptEntry(nil), b.prompts...)
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].TS != entries[j].TS {
			return entries[i].TS > entries[j].TS
		}
		if entries[i].Session != entries[j].Session {
			return entries[i].Session < entries[j].Session
		}
		return entries[i].N < entries[j].N
	})

	// Each entry is measured ONCE, as the difference an empty shard and a
	// one-entry shard make. Indented JSON renders an array element the same
	// way whatever its siblings are, so the sum over-estimates a real shard by
	// exactly the closing indent it counts per entry rather than once — an
	// over-estimate is the safe direction, and it costs one small marshal per
	// prompt rather than one whole-shard marshal per prompt.
	empty, err := marshalDoc(promptShard{Schema: Schema, Prompts: []promptEntry{}})
	if err != nil {
		return nil, err
	}
	base := len(empty)

	var out [][]byte
	shard := promptShard{Schema: Schema, Shard: 0, Prompts: []promptEntry{}}
	size := base
	flush := func() error {
		shard.Shard = len(out)
		body, err := marshalDoc(shard)
		if err != nil {
			return err
		}
		if len(body) > maxPromptsShard {
			return fmt.Errorf("prompts: %s came out at %d bytes against a %d byte shard cap", shardName(len(out)), len(body), maxPromptsShard)
		}
		out = append(out, body)
		shard = promptShard{Schema: Schema, Prompts: []promptEntry{}}
		size = base
		return nil
	}
	for _, e := range entries {
		one, err := marshalDoc(promptShard{Schema: Schema, Prompts: []promptEntry{e}})
		if err != nil {
			return nil, err
		}
		cost := len(one) - base + 2 // +2 for the separator this measurement omits
		if len(shard.Prompts) > 0 && size+cost > maxPromptsShard {
			if err := flush(); err != nil {
				return nil, err
			}
		}
		shard.Prompts = append(shard.Prompts, e)
		size += cost
	}
	// Shard 0 always exists, even empty: the page fetches it for its first
	// screen, and a missing file is a harder thing for a reader to interpret
	// than an empty list.
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

func (b *builder) index() Index {
	why := make(map[string]string, len(redact.Categories()))
	for _, c := range redact.Categories() {
		why[string(c)] = redact.Why[c]
	}
	rows := b.rows
	if rows == nil {
		rows = []SessionRow{}
	}
	return Index{
		Schema:       Schema,
		Source:       b.opts.Source,
		Contributor:  b.opts.Contributor,
		Slug:         b.st.Slug,
		Note:         Note,
		Why:          why,
		Totals:       b.totals,
		Sessions:     rows,
		PromptShards: b.shardCount,
	}
}

func (b *builder) manifest(s *staging) Manifest {
	files := s.fileMap()
	delete(files, ManifestFile)
	return Manifest{
		Schema:      Schema,
		Contributor: b.opts.Contributor,
		Slug:        b.st.Slug,
		Source:      b.opts.Source,
		Totals:      b.totals,
		Files:       files,
	}
}

// verify is §6.5: the finished bytes, re-scanned by an independently written
// scanner that has never heard of the redactor. One hit is a refusal, staging
// is left where it is for inspection, and nothing is promoted.
func (b *builder) verify(s *staging) error {
	cfg := LeakConfig(b.opts.Personal, b.opts.CrownJewels, b.opts.Sentinels)
	hits, err := leakscan.ScanDir(cfg, s.dir)
	if err != nil {
		return fmt.Errorf("prompts: re-scanning the staged corpus: %w", err)
	}
	if len(hits) == 0 {
		return nil
	}
	return leakErr(hits, s, b.opts.CrownJewels, b.opts.NameCrownJewels)
}

// LeakConfig builds the scanner's literal set. Three things go in, and each
// one is a class the pattern rules cannot be trusted with:
//
//   - every personal entry, as its LITERAL text. A `/re/` line contributes
//     BOTH forms: `/re/` itself (§6.3: "a /regex/ line also matches itself
//     literally") and the bare pattern text with the delimiting slashes
//     STRIPPED — a literal of "/ada/" searches for a four-character string
//     including slashes and would never match the bare text a pattern rule
//     leaves behind.
//   - every crown-jewel term. This is the sharp edge: a prompt containing
//     "ship-app.sh" makes the corpus UNBUILDABLE until that session carries a
//     disposition. That is correct and fail-closed, and it is why the refusal
//     names the term.
//   - every CLAUDE.local.md sentinel, kept separate only so a hit can say
//     which list it came from; the operator's remedy differs.
//
// It is EXPORTED because there are two scans and they must be the same scan.
// `carlos ledger prompts publish` re-runs leakscan over the bytes it is about
// to upload, and it rebuilds this exact configuration from the control files
// the build recorded — so the literal classes below are live at the last gate
// as well as at the first, and neither pass is a re-implementation of the
// other (ruling 11).
func LeakConfig(p control.Personal, crownJewels, sentinels []string) leakscan.Config {
	var lits []string
	for _, e := range p.Entries {
		raw := strings.TrimSpace(e.Raw)
		if raw == "" {
			continue
		}
		lits = append(lits, raw)
		if e.IsPattern {
			if pat := strings.TrimSpace(e.Pattern()); pat != "" {
				lits = append(lits, pat)
			}
		}
	}
	lits = append(lits, crownJewels...)
	return leakscan.Config{Literals: lits, Sentinels: sentinels}
}

// undisposedErr is §6.3's disposition requirement as a message an operator can
// act on without reading the source.
func undisposedErr(flags []control.Flag) error {
	var b strings.Builder
	fmt.Fprintf(&b, "prompts: %d session(s) matched the crown-jewel sweep and carry no disposition, so this build refuses (§6.3's mandatory centralised-service case):\n", len(flags))
	for _, f := range flags {
		fmt.Fprintf(&b, "  %s — %s\n", f.SessionID, strings.Join(f.Terms, ", "))
	}
	b.WriteString(dispositions)
	return fmt.Errorf("%s", b.String())
}

// dispositions is what the SWEEP refusal ends with: the sweep scored the raw
// transcript, and all three verbs answer it because all three are decisions
// about whether that session publishes.
const dispositions = "Add one line per session to the sessions file, then build again:\n" +
	"  withhold <id> <personal-safety|security|third-party|beyond-intent>   publish a tombstone: date, prompt count and reason, no content\n" +
	"  omit <id>                                                            publish nothing at all; only the omitted count moves\n" +
	"  reviewed <id> <note>                                                 publish it; the count publishes too, as security_reviewed\n" +
	"To get the lines to review rather than typing the ids out by hand:\n" +
	"  carlos ledger prompts sweep -sessions <file> >> <file>\n" +
	"which prints only the flags that file does not already dispose of, so it appends nothing once every one is reviewed.\n" +
	"There is no --force: over-withholding is recoverable, publication is not (§6)."

// scanRemedies is what the SCAN refusal ends with, and it is deliberately NOT
// the paragraph above. The sweep asks "does this session's narrative touch the
// crown jewels?", which `reviewed` answers. The scanner asks "is a crown-jewel
// term in the bytes about to be published?", which `reviewed` does not answer
// at all — a session already marked reviewed still refuses here, because the
// term is still in the corpus. Only removing the term from the published
// material, or the session from the corpus, clears it.
const scanRemedies = "Only two things clear this, and `reviewed` is not one of them — it answers the sweep's question (does this session's narrative touch the crown jewels), not the scanner's (is the term in the bytes going up):\n" +
	"  withhold <id> <reason>   publish a tombstone; the session's content, term and all, does not publish\n" +
	"  omit <id>                publish nothing at all for that session\n" +
	"Or, if the term is too broad to be worth withholding a session over, take it out of the crown-jewel term list — that is a reviewed file and a PR, which is the right weight for widening what publishes.\n" +
	"There is no --force and no --skip-scan: over-withholding is recoverable, publication is not (§6)."

// leakErr renders a scanner refusal. It prints each hit's rule, file and
// MASKED path — never the matched bytes; a verifier that echoes the credential
// into a terminal is its own leak — and then, when the cause is a crown-jewel
// term, it names the term and the three dispositions. Without that an operator
// reads a correct fail-closed refusal as the tool being broken.
//
// nameThem is BuildOpts.NameCrownJewels: verbatim for the repo's reviewed list,
// masked for a caller-supplied one.
func leakErr(hits []leakscan.Hit, s *staging, crownJewels []string, nameThem bool) error {
	var b strings.Builder
	fmt.Fprintf(&b, "prompts: the post-build scan found %d finding(s) in the staged corpus, so NOTHING was promoted (§6.5). Staging is left at %s for inspection:\n", len(hits), s.dir)
	for _, h := range hits {
		fmt.Fprintf(&b, "  %s\n", h.String())
	}
	if found := crownJewelHits(hits, s, crownJewels); len(found) > 0 {
		b.WriteString("\nThis is the crown-jewel term list matching PUBLISHED material, not a bug:\n")
		for _, f := range found {
			term := f.term
			if !nameThem {
				// A custom term list is the contributor's own file. The mask
				// keeps the refusal actionable — a term's shape and length are
				// enough to recognise your own entry — without printing it.
				term = maskTerm(term)
			}
			fmt.Fprintf(&b, "  %q appears in %s\n", term, f.file)
		}
		b.WriteString(scanRemedies)
	}
	return fmt.Errorf("%s", b.String())
}

type crownHit struct{ term, file string }

// maskTerm renders a term by character CLASS — the same Aa0. convention
// leakscan masks its own excerpts with, deliberately, so one masked string in a
// refusal reads the same as another. It is duplicated rather than exported from
// leakscan because leakscan's is about an excerpt of a corpus and this is about
// an entry in a caller's file: same rendering, different subject, and tying
// them together would make one package's display choice the other's contract.
func maskTerm(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsUpper(r):
			b.WriteByte('A')
		case unicode.IsLower(r):
			b.WriteByte('a')
		case unicode.IsDigit(r):
			b.WriteByte('0')
		default:
			b.WriteByte('.')
		}
	}
	return b.String()
}

// crownJewelHits recovers WHICH crown-jewel term tripped a literal hit. The
// scanner masks its excerpts by design, so the term has to be found again
// here — over the staged bytes this build produced, with the term list a
// PR-reviewed file in this repo already publishes. Naming it in the
// contributor's own terminal costs nothing and saves the build.
//
// Personal-budget literals are deliberately NOT named at all: they are the
// contributor's own strings, they are already known to whoever wrote them, and
// a terminal is a place output gets pasted. A caller-supplied crown-jewel list
// is the same kind of file, which is why it is masked rather than quoted.
func crownJewelHits(hits []leakscan.Hit, s *staging, crownJewels []string) []crownHit {
	if len(crownJewels) == 0 {
		return nil
	}
	files := map[string]bool{}
	for _, h := range hits {
		if h.Rule == "literal" {
			files[h.File] = true
		}
	}
	var out []crownHit
	names := append([]string(nil), s.names...)
	sort.Strings(names)
	for _, name := range names {
		if !files[name] {
			continue
		}
		body := strings.ToLower(string(s.files[name]))
		for _, term := range crownJewels {
			if term != "" && strings.Contains(body, strings.ToLower(term)) {
				out = append(out, crownHit{term: term, file: name})
			}
		}
	}
	return out
}

// checkControls refuses a sessions-file id that names no session this machine
// has, discovered OR retained. A well-shaped but typo'd id otherwise silently
// publishes the session it was meant to withhold — control validates an id's
// SHAPE at parse time and says so in its own doc; the existence check needs
// the discovered list, which only this package has.
func checkControls(ctl map[string]control.Control, discovered map[string]string, retained map[string]bool) error {
	var unknown []string
	for id := range ctl {
		if _, ok := discovered[id]; ok {
			continue
		}
		if retained[id] {
			continue
		}
		unknown = append(unknown, id)
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	return fmt.Errorf("prompts: the sessions file names %d session(s) this machine has neither on disk nor in its retained corpus: %s — refusing, because a mistyped id silently publishes the session it was meant to withhold. Check the id against `carlos ledger prompts sweep`, or remove the line if the session is genuinely gone", len(unknown), strings.Join(unknown, ", "))
}

// sessionIDRe is the shape store and control each pin for themselves: a
// lowercase UUID, or the agent-<hex> basename 92%+ of a real tree's files
// carry. It is duplicated here for the same reason they duplicate it from each
// other — this package's use is a third question ("is this file a session at
// all?"), asked before store's path-traversal check and before control's
// parse-time check, and a shared constant would tie three independent
// decisions to one definition.
var sessionIDRe = regexp.MustCompile(`^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|agent-[0-9a-f]{6,64})$`)

// sessionIDFromPath mirrors transcript.ReadSession's own rule for a session's
// ID (the file's basename, extension stripped).
func sessionIDFromPath(path string) string {
	base := filepath.Base(path)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// orEmpty is why no published array is ever `null`. A page that does
// `row.models.join(", ")` throws on null and renders nothing on []; the
// difference is a blank screen against a working one, and the corpus is the
// side of that boundary that can be honest cheaply. Every array-valued field
// this package publishes goes through it or is built non-nil.
func orEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func copyCounts(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func countPrompts(turns []transcript.Turn) int {
	n := 0
	for _, t := range turns {
		if t.Role == "user" {
			n++
		}
	}
	return n
}

func promptTexts(turns []transcript.Turn) []string {
	var out []string
	for _, t := range turns {
		if t.Role == "user" {
			out = append(out, t.Text)
		}
	}
	return out
}

func firstPrompt(turns []transcript.Turn) string {
	for _, t := range turns {
		if t.Role == "user" && t.Text != "" {
			return t.Text
		}
	}
	return ""
}

func lastPrompt(turns []transcript.Turn) string {
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Role == "user" && turns[i].Text != "" {
			return turns[i].Text
		}
	}
	return ""
}
