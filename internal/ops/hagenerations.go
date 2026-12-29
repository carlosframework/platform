package ops

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// `carlos ops ha-generations` (Task 14, region HA storage generations):
// the by-hand restore of a host whose wake was refused
// (ha_generation_refused). list and verify only read; point repoints the
// host at a complete generation, a dry run unless --yes, and is the one
// operator path that accepts data loss. Every write it makes goes through
// lease.PointGeneration. It runs once per operator invocation: nothing
// here polls.

// haGenUsage is the verb's usage. Every human-facing sentence in this file
// goes through a copy pass (Task 14 report).
const haGenUsage = `usage: carlos ops ha-generations list <host>
       carlos ops ha-generations verify <host> --gen <g-N>
       carlos ops ha-generations point <host> --gen <g-N> --accept-loss-after <txid> [--yes]

For a region HA host whose wake was refused (ha_generation_refused): list
and verify only read data. point is a dry run unless --yes: it copies a
complete generation into a new one, points the host at the copy and
permanently gives up every transaction after <txid>, which must be the
last usable transaction of the generation it copies (see list).
`

// haGenRun is one run of the verb with what it reads from the box named,
// so a test can run it whole.
type haGenRun struct {
	// Root is a run as effective uid 0, which run refuses first of all, as
	// hibernate-verify does: the verb runs as the carlos user.
	Root bool
	// Cfg is the box's hibernation config (activator.ConfigFromEnv): the
	// bucket, region and prefix the host's replica lives under.
	Cfg *activator.Config
	// TmpDir holds verify's throwaway restore, removed before return.
	TmpDir   string
	Out, Err io.Writer
}

// haGenSubs are the verb's subcommands, each a command-tree leaf.
var haGenSubs = []string{"list", "verify", "point"}

// haGenerationsCommand is `carlos ops ha-generations`: a branch whose
// leaves are its subcommands, handed their arguments unparsed. No word, a
// help word or a word that names none is haGenFallback.
func haGenerationsCommand() *clireg.Node {
	n := &clireg.Node{Name: "ha-generations", Audience: clireg.BoxLocal,
		Fallback: func(args, _ []string) { os.Exit(haGenFallback(os.Stdout, os.Stderr, args)) }}
	for _, sub := range haGenSubs {
		n.Children = append(n.Children, &clireg.Node{Name: sub, Audience: clireg.BoxLocal,
			Run: clireg.RawArgs(func(args []string) { runHAGenerations(sub, args) })})
	}
	return n
}

// haGenFallback is the branch with no subcommand: usage, exit 2, or exit
// 0 for a help word.
func haGenFallback(out, errw io.Writer, args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "help":
			fmt.Fprint(out, haGenUsage)
			return 0
		}
		fmt.Fprintf(errw, "ha-generations: unknown subcommand %q\n", args[0])
	}
	fmt.Fprint(errw, haGenUsage)
	return 2
}

func runHAGenerations(sub string, args []string) {
	cfg, err := activator.ConfigFromEnv()
	if err != nil {
		log.Fatalf("ha-generations: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r := haGenRun{Root: os.Geteuid() == 0, Cfg: cfg, TmpDir: os.TempDir(), Out: os.Stdout, Err: os.Stderr}
	if code := r.run(ctx, sub, args); code != 0 {
		stop()
		os.Exit(code)
	}
}

// errUsage is a mistake in the arguments: usage, exit 2.
var errUsage = errors.New("usage")

// haGenArgs are a run's parsed arguments.
type haGenArgs struct {
	sub, host, gen string
	txid           uint64
	txidSet, yes   bool
}

// parseHAGenArgs reads subcommand sub's <host> and flags, in any order. A
// mistake is written to w and returned as errUsage; flag.ErrHelp is a
// request for help.
func parseHAGenArgs(w io.Writer, sub string, args []string) (haGenArgs, error) {
	a := haGenArgs{sub: sub}
	if !slices.Contains(haGenSubs, sub) {
		fmt.Fprintf(w, "ha-generations: unknown subcommand %q\n", sub)
		return a, errUsage
	}
	fs := flag.NewFlagSet("ops ha-generations "+a.sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&a.gen, "gen", "", "")
	txid := fs.String("accept-loss-after", "", "")
	fs.BoolVar(&a.yes, "yes", false, "")
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return a, err
			}
			fmt.Fprintf(w, "ha-generations %s: %v\n", a.sub, err)
			return a, errUsage
		}
		if fs.NArg() == 0 {
			break
		}
		if a.host != "" {
			fmt.Fprintf(w, "ha-generations %s: one host at a time, got %q and %q\n", a.sub, a.host, fs.Arg(0))
			return a, errUsage
		}
		a.host, args = fs.Arg(0), fs.Args()[1:]
	}
	if a.host == "" {
		fmt.Fprintf(w, "ha-generations %s: name the host\n", a.sub)
		return a, errUsage
	}
	if *txid != "" {
		n, err := strconv.ParseUint(*txid, 10, 64)
		if err != nil || n == 0 {
			fmt.Fprintf(w, "ha-generations %s: --accept-loss-after %q is not a transaction ID\n", a.sub, *txid)
			return a, errUsage
		}
		a.txid, a.txidSet = n, true
	}
	switch {
	case a.sub == "list" && (a.gen != "" || a.txidSet || a.yes):
		fmt.Fprintf(w, "ha-generations list takes only a host\n")
		return a, errUsage
	case a.sub == "verify" && (a.txidSet || a.yes):
		fmt.Fprintf(w, "ha-generations verify takes a host and --gen\n")
		return a, errUsage
	case a.sub != "list" && a.gen == "":
		fmt.Fprintf(w, "ha-generations %s: --gen is required\n", a.sub)
		return a, errUsage
	case a.sub == "point" && !a.txidSet:
		fmt.Fprintf(w, "ha-generations point: --accept-loss-after is required\n")
		return a, errUsage
	}
	if a.gen != "" && (a.gen == replicagen.Root || !replicagen.Valid(a.gen)) {
		fmt.Fprintf(w, "ha-generations %s: --gen %q is not a generation name like %s\n", a.sub, a.gen, replicagen.Name(42))
		return a, errUsage
	}
	return a, nil
}

// run is subcommand sub's body (the command tree chose it); it returns
// the exit code: 0 done, 1 refused or failed, 2 a usage mistake.
func (r haGenRun) run(ctx context.Context, sub string, args []string) int {
	a, err := parseHAGenArgs(r.Err, sub, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(r.Out, haGenUsage)
		return 0
	}
	if err != nil {
		fmt.Fprint(r.Err, haGenUsage)
		return 2
	}
	// Root is refused before anything is read, as hibernate-verify refuses
	// it (after its flags, as there): the verb runs as the carlos user,
	// with its credentials.
	if r.Root {
		fmt.Fprintln(r.Err, "ha-generations: not run: refusing to run as root. Run it as the carlos user, like carlos-hibernate-verify.service.")
		return 1
	}
	if r.Cfg == nil {
		fmt.Fprintln(r.Err, "ha-generations: CARLOS_HIBERNATE_BUCKET is not set, so this box has no data bucket configured and cannot read any host here.")
		return 1
	}
	loc := activator.HibernatePrefix(r.Cfg.Prefix, a.host)
	switch a.sub {
	case "list":
		return r.list(ctx, a.host, loc)
	case "verify":
		return r.verify(ctx, a.host, loc, a.gen)
	default:
		return r.point(ctx, a, loc)
	}
}

// stamp is a time as the verb prints it.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (r haGenRun) list(ctx context.Context, host, loc string) int {
	g, err := lease.ListGenerations(ctx, r.Cfg.Bucket, loc, r.Cfg.Region)
	if err != nil {
		fmt.Fprintf(r.Err, "ha-generations list: %v\n", err)
		return 1
	}
	w := r.Out
	fmt.Fprintf(w, "%s (s3://%s/%s)\n", host, r.Cfg.Bucket, loc)
	if g.HeadFound {
		h := g.Head
		fmt.Fprintf(w, "head.json: %s, start_txid %d, created by %s (iid %s, lifetime %s, lock generation %d) at %s\n",
			h.Generation, h.StartTXID, h.CreatedBy.Box, orNone(h.CreatedBy.IID), orNone(h.CreatedBy.Lifetime), h.CreatedBy.LockGeneration, stamp(h.CreatedBy.At))
		for _, e := range h.History {
			left := ""
			if e.LeftOut > 0 {
				left = fmt.Sprintf(", the next start left out what it held up to transaction %d", e.LeftOut)
			}
			fmt.Fprintf(w, "  history: %s, start_txid %d, created %s, ended %s%s\n", e.Generation, e.StartTXID, stamp(e.CreatedAt), stamp(e.EndedAt), left)
		}
	} else {
		fmt.Fprintln(w, "head.json: none")
	}
	if len(g.Generations) == 0 {
		fmt.Fprintln(w, "generations: none")
	} else {
		fmt.Fprintln(w, "generations:")
	}
	for _, gi := range g.Generations {
		fmt.Fprintf(w, "  %s: last usable transaction %d%s\n", gi.Name, gi.End, currency(g, gi.Name))
	}
	v := g.Lock
	switch {
	case v.Absent:
		fmt.Fprintln(w, "lock.json: none")
	case v.Lock.Release != nil:
		m := v.Lock.Release
		format, clean := "ordinary", "unclean"
		if m.Gen {
			format = "generations"
		}
		if m.Clean {
			clean = "clean"
		}
		fmt.Fprintf(w, "lock.json: released by %s at lock generation %d (%s marker): %s, txid %d, the transaction the next wake must reach (bound %d)\n",
			m.Box, v.Lock.Generation, format, clean, m.TXID, v.TakeBound())
	default:
		state := ""
		if !g.At.IsZero() {
			state = " (expired)"
			if !g.At.After(v.Lock.ExpiresAt.Add(lease.RenewMargin)) {
				state = " (live)"
			}
		}
		fmt.Fprintf(w, "lock.json: held by %s at lock generation %d, expires %s%s, the transaction the next wake must reach (bound %d)\n",
			v.Lock.Owner, v.Lock.Generation, stamp(v.Lock.ExpiresAt), state, v.TakeBound())
	}
	if len(v.Unknown) > 0 {
		fmt.Fprintf(w, "lock.json has fields this binary does not know: %s\n", strings.Join(v.Unknown, ", "))
	}
	return 0
}

// orNone is s, or "none" when it is empty.
func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// currency marks a listed generation: the one head.json names, one in its
// history, or a g-* prefix that was never current (abandoned: a point
// refuses it). The root layout is marked only when history keeps it.
func currency(g lease.HostGenerations, name string) string {
	switch {
	case g.HeadFound && name == g.Head.Generation:
		return " (head.json names it)"
	case g.HeadFound && slices.ContainsFunc(g.Head.History, func(e lease.HeadHistory) bool { return e.Generation == name }):
		return " (in history)"
	case name == replicagen.Root:
		return ""
	}
	return " (never current)"
}

// verifyGeneration is VerifyGeneration into a scratch directory of its
// own under TmpDir, removed before it returns.
func (r haGenRun) verifyGeneration(ctx context.Context, loc, gen string) (uint64, error) {
	dir, err := os.MkdirTemp(r.TmpDir, "carlos-ha-generations-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	return lease.VerifyGeneration(ctx, r.Cfg.Bucket, loc, r.Cfg.Region, gen, dir)
}

// verifyDamaged is whether a failed verify proves the folder itself
// damaged: the lease's verdict (no end, no plan to it, a failed
// check), a restored copy SQLite rejects, or a file that is not valid LTX
// when no storage error explains it, as the nightly drill decides (#1764).
func verifyDamaged(err error) bool {
	return lease.GenerationDamaged(err) || lease.CheckSaysDamaged(err) || (ltxDamage(err) && !storageError(err))
}

// verifyDamagedText and verifyRetryText follow a failed verify (#1764).
const (
	verifyDamagedText = "%s is damaged and cannot be restored. If `head.json` names this folder and the host's wake was refused with `ha_generation_refused`, run `carlos ops ha-generations list %s`. Start with the first non-`root` folder on a `history:` line. Verify that folder. If it passes, point the host to it. If verify says it is damaged too, try the next non-`root` `history:` line. If verify says its failure does not show damage, fix that and verify the same folder again. You will lose every change written after that folder stopped being current.\n"
	verifyRetryText   = "This failure does not show that %s is damaged. Fix the cause in the error above, then run verify again. Do not point the host to another folder yet.\n"
)

func (r haGenRun) verify(ctx context.Context, host, loc, gen string) int {
	txid, err := r.verifyGeneration(ctx, loc, gen)
	if err != nil {
		fmt.Fprintf(r.Out, "%s: verify failed: %v\n", gen, err)
		// #1764: restarting from a damaged folder is refused by design;
		// the recovery is a history folder. A failure that does not show
		// damage (storage, local, cancelled) asks for a retry first.
		// Copy approved by a Luna pass.
		if verifyDamaged(err) {
			fmt.Fprintf(r.Out, verifyDamagedText, gen, host)
		} else {
			fmt.Fprintf(r.Out, verifyRetryText, gen)
		}
		return 1
	}
	fmt.Fprintf(r.Out, "%s: restored to transaction %d; the integrity check passed.\n", gen, txid)
	return 0
}

func (r haGenRun) point(ctx context.Context, a haGenArgs, loc string) int {
	res, err := lease.PointGeneration(ctx, lease.PointRequest{Bucket: r.Cfg.Bucket, Loc: loc, Region: r.Cfg.Region,
		Generation: a.gen, TXID: a.txid, Write: a.yes,
		Verify: func(ctx context.Context, gen string) (uint64, error) { return r.verifyGeneration(ctx, loc, gen) }})
	var pr *lease.PointRefusal
	if errors.As(err, &pr) {
		fmt.Fprintf(r.Err, "ha-generations point: refused: %s\n", r.refusal(pr, a, loc))
		return 1
	}
	var we *lease.PointWriteError
	if err != nil && !errors.As(err, &we) {
		fmt.Fprintf(r.Err, "ha-generations point: %v\n", err)
		return 1
	}
	w := r.Out
	fmt.Fprintln(w, lossSentence(a.host, res))
	switch {
	case !a.yes:
		fmt.Fprintln(w, "Dry run: nothing written. Run it again with --yes to do this, in this order.")
		fmt.Fprintf(w, "1. Write lock.json, to reserve %s, If-Match %s:\n%s\n", res.NewGeneration, res.LockETag, res.FenceBody)
		fmt.Fprintf(w, "2. Copy %s from %s to %s.\n", copySize(res), res.Generation, res.NewGeneration)
		fmt.Fprintf(w, "3. Write head.json, with the time the copy is done, If-Match %s:\n%s\n", res.HeadETag, res.HeadBody)
		fmt.Fprintf(w, "4. Write lock.json, If-Match the lock.json from step 1:\n%s\n", res.LockBody)
	default:
		if res.FenceWritten {
			fmt.Fprintf(w, "Wrote lock.json, to reserve %s:\n%s\n", res.NewGeneration, res.FenceBody)
		}
		if res.Copied {
			fmt.Fprintf(w, "Copied %s from %s to %s.\n", copySize(res), res.Generation, res.NewGeneration)
		}
		if res.HeadWritten {
			fmt.Fprintf(w, "Wrote head.json:\n%s\n", res.HeadBody)
		}
		if res.LockWritten {
			fmt.Fprintf(w, "Wrote lock.json:\n%s\n", res.LockBody)
		}
	}
	if we != nil {
		fmt.Fprintf(r.Err, "ha-generations point: %s\n", writeFailure(we, a, res))
		return 1
	}
	return 0
}

// copySize is what a point copies.
func copySize(res lease.PointResult) string {
	files := "files"
	if res.CopyFiles == 1 {
		files = "file"
	}
	return fmt.Sprintf("%d %s (%d bytes)", res.CopyFiles, files, res.CopyBytes)
}

// lossSentence names what a point keeps and what it gives up. A point at
// head.json's own generation gives up what that generation holds past
// its end (a marker's higher TXID, files past it that a start can't use); a point at a
// history entry gives up everything written since that entry stopped
// being current, whatever its TXIDs (they are not comparable across
// generations).
func lossSentence(host string, res lease.PointResult) string {
	recorded := "the marker recorded"
	if res.Lock.Lock.Release == nil {
		recorded = "the lock recorded"
	}
	old := res.OldHead
	if res.Generation == old.Generation {
		return fmt.Sprintf("Pointing %s at %s, the generation head.json names, keeps its data up to transaction %d and permanently gives up every transaction after it (%s started at transaction %d and reached %d; %s %d).",
			host, res.Generation, res.End, old.Generation, old.StartTXID, res.OldReached, recorded, res.OldBound)
	}
	var ended time.Time
	for _, e := range old.History {
		if e.Generation == res.Generation {
			ended = e.EndedAt
			break
		}
	}
	return fmt.Sprintf("Pointing %s at %s keeps its data up to transaction %d and permanently gives up everything written since %s stopped being current at %s (the old head, %s, started at transaction %d and reached %d; %s %d).",
		host, res.Generation, res.End, res.Generation, stamp(ended), old.Generation, old.StartTXID, res.OldReached, recorded, res.OldBound)
}

// rerun is the recovery when nothing was written.
func rerun(host string) string {
	return fmt.Sprintf("Run \"carlos ops ha-generations list %s\", then point again.", host)
}

// resume is the recovery once a point has written something or may have, or
// the lock moved under it: a box may have started the host since, and a
// second point would give up what it wrote.
func resume(host, gen string) string {
	return fmt.Sprintf("Run \"carlos ops ha-generations list %s\". If a box has started the host since, do not point again: that would give up its new writes. Otherwise point at %s.", host, gen)
}

func writeFailure(we *lease.PointWriteError, a haGenArgs, res lease.PointResult) string {
	switch {
	case we.Doc == lease.PointCopy:
		return fmt.Sprintf("copying %s to %s failed: %v. head.json was not written, so what the host starts from has not changed. %s", a.gen, res.NewGeneration, we.Err, resume(a.host, a.gen))
	case we.Doc == "head.json" && we.Conflict:
		return "head.json changed after it was read, so it was not written. " + resume(a.host, a.gen)
	case we.Doc == "head.json":
		return fmt.Sprintf("writing head.json failed, and whether it landed is unknown: %v. The last write to lock.json was not made. %s", we.Err, resume(a.host, "the generation head.json names if it is "+res.NewGeneration+", or at "+a.gen+" if it is not"))
	case we.HeadWritten && we.Conflict:
		return fmt.Sprintf("head.json now names %s, the copy of %s, but lock.json changed after the first write, so the last one was not made; a box may have taken the lock. %s", res.NewGeneration, a.gen, resume(a.host, res.NewGeneration))
	case we.HeadWritten:
		return fmt.Sprintf("head.json now names %s, the copy of %s, but the last write to lock.json failed, and whether it landed is unknown: %v. %s", res.NewGeneration, a.gen, we.Err, resume(a.host, res.NewGeneration))
	case res.FenceWritten:
		return "lock.json changed during the copy, so head.json was not written; a box may have taken the lock. " + resume(a.host, a.gen)
	case we.Conflict:
		return "lock.json changed after it was read, so nothing was written; a box may have taken the lock. " + resume(a.host, a.gen)
	default:
		return fmt.Sprintf("writing lock.json failed, and whether it landed is unknown: %v. head.json was not written. %s", we.Err, resume(a.host, a.gen))
	}
}

func (r haGenRun) refusal(pr *lease.PointRefusal, a haGenArgs, loc string) string {
	switch pr.Reason {
	case lease.PointLockHeld:
		return fmt.Sprintf("the lock is held by %s until %s. Point only a host no box holds.", pr.Owner, stamp(pr.Until))
	case lease.PointNotReleased:
		return fmt.Sprintf("the lock expired at %s, but %s has not released it. Send the host a request, then run \"carlos ops ha-generations list %s\". If the host started, do not point it. If the lock now shows a release, point again. If the lock has not changed, the wake was refused before it took the lock: the box's journal says why, and that has to be fixed first.", stamp(pr.Until), pr.Owner, a.host)
	case lease.PointLockAbsent:
		return fmt.Sprintf("%s has no lock.json, so there is no lease for a take to start from.", a.host)
	case lease.PointLockUnknown:
		return fmt.Sprintf("lock.json has fields this binary does not know (%s); a newer release wrote it.", strings.Join(pr.Fields, ", "))
	case lease.PointNoStoreTime:
		return "the store sent no Date header, and head.json must record the store's time."
	case lease.PointNoGeneration:
		return fmt.Sprintf("%s does not exist under s3://%s/%s.", a.gen, r.Cfg.Bucket, loc)
	case lease.PointNotPlannable:
		return fmt.Sprintf("a take could not start from %s: %v", a.gen, pr.Err)
	case lease.PointTXIDAbove:
		return fmt.Sprintf("--accept-loss-after %d is above %s's last usable transaction, %d.", a.txid, a.gen, pr.End)
	case lease.PointTXIDMismatch:
		return fmt.Sprintf("--accept-loss-after %d is not %s's last usable transaction, %d. A point keeps everything up to it, so pass --accept-loss-after %d.", a.txid, a.gen, pr.End, pr.End)
	case lease.PointVerifyFailed:
		return fmt.Sprintf("%s failed verify: %v", a.gen, pr.Err)
	case lease.PointLockChanged:
		return "lock.json changed while the point was verifying, so nothing was written; a box may have taken the lock. " + resume(a.host, a.gen)
	case lease.PointHeadChanged:
		return "head.json changed while the point was verifying. Nothing was written; run point again."
	case lease.PointGenChanged:
		return fmt.Sprintf("the files in %s changed while the point was verifying. Nothing was written. %s", a.gen, rerun(a.host))
	case lease.PointNoHead:
		return fmt.Sprintf("%s has no head.json, so there is no generation a point can return it to.", a.host)
	case lease.PointNotRetained:
		return fmt.Sprintf("%s is neither the generation head.json names nor one in its history, so a point cannot use it: an earlier holder may still be deleting it.", a.gen)
	default:
		return pr.Error()
	}
}
