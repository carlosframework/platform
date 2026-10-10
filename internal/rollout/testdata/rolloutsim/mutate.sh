#!/bin/bash
# Mutation checks for the scheduler's invariants (zero-downtime plan 5, task
# 16). Each mutant rewrites one marked line (// rolloutsim:Mn) in a scratch
# copy of the committed tree (git archive HEAD), never in the checkout, and
# runs TestSimInvariants against it. A clean baseline run of the unmutated
# copy comes first: a kill means nothing if the simulation fails anyway.
#
#   internal/rollout/testdata/rolloutsim/mutate.sh          # 200 seeds
#   internal/rollout/testdata/rolloutsim/mutate.sh 300      # 300 seeds
#   internal/rollout/testdata/rolloutsim/mutate.sh 200 M3   # only M3
#
# The script runs at nice 19 (it re-executes itself under nice if it has to,
# and warns if it cannot) and one run at a time with GOMAXPROCS=2 (the CPU
# budget on shared boxes).
#
# Execution integrity is recorded apart from detection. A run must build,
# start, and end in its own --- PASS or --- FAIL line for TestSimInvariants,
# with no panic, no timeout and no "rolloutsim: crash at seed" line (a panic
# of the simulation or of the code under test, which the test recovers and
# reports apart from violations). A run that breaks integrity fails the
# mutant's gate even when it also reported the expected violation; that kill
# is still printed, as a diagnostic.
#
# Verdicts:
#   CAUGHT    the run executed intact and reported a violation of the
#             mutant's own invariant ("rolloutsim: I2 violated at seed")
#   BROKEN    the run panicked, timed out, crashed or never ran
#   MISSED    the run passed, or reported only other invariants' violations
#   ERROR     the marker is not on exactly one line, the substitution did not
#             apply, or the copy did not build
# The baseline is PASSED or, like a mutant, BROKEN or FAILED. Exit 1 on
# anything but a PASSED baseline and CAUGHT for every mutant.
#
# A mutant named on the command line that is not in the list below is an
# ERROR, reported before anything runs, and the script exits 1: a typo must
# never pass as a selection that checked nothing.
#
# Scratch: one fresh directory per run, made with mktemp -d under $TMPDIR
# (named zdd5-mut.XXXXXX) and printed first. When the run ends with a PASSED
# baseline and every selected mutant CAUGHT, the whole directory is removed
# on exit. On any other outcome (a failure, an interrupted run) only its tree
# copy is removed, and its path is printed again: the logs stay there to be
# read, and removed by hand after. The script never touches any other path.
set -u
if [ "$(nice)" -lt 19 ] && [ -z "${ROLLOUTSIM_RENICED:-}" ]; then
	ROLLOUTSIM_RENICED=1 exec nice -n 19 "$0" "$@"
fi
if [ "$(nice)" -lt 19 ]; then
	echo "warning: running at niceness $(nice), not 19" >&2
fi
SEEDS=${1:-200}
shift $(($# > 0 ? 1 : 0))
ONLY=" $* "

# name|file|invariant|perl substitution applied to the marked line only. The
# marker match is anchored (\b), so rolloutsim:M1 never matches
# rolloutsim:M10. The substitution is the last field, so it may contain "|".
MUTANTS='M1|queue.go|I2|s/if q\.running >= q\.concurrency \{/if false \&\& q.running >= q.concurrency {/
M2|queue.go|I3|s/class := classRecover/class := classAdopt/
M3|queue.go|I1|s/added, err = book\.Record\(rec\)/added, err = true, nil/
M4|queue.go|I4|s/h\.buildRev = q\.nextRev\(\)/_ = q.nextRev()/
M5|wakeplan.go|I1|s/if hasGood \&\& in\.Book\.Blocks\(/if false \&\& in.Book.Blocks(/
M6|wakeplan.go|I1|s/plan\.Fallback = \&good/plan.Fallback = nil/'

# Every name selected must be a mutant in the list, checked before any work.
KNOWN=" $(printf '%s\n' "$MUTANTS" | cut -d'|' -f1 | tr '\n' ' ')"
unknown=0
for name in "$@"; do
	if [[ "$KNOWN" != *" $name "* ]]; then
		echo "ERROR     $name: no such mutant (known:${KNOWN% })"
		unknown=1
	fi
done
[ $unknown -eq 0 ] || exit 1

export GOMAXPROCS=2
ROOT=$(git -C "$(dirname "$0")" rev-parse --show-toplevel) || exit 2
SCRATCH=$(mktemp -d "${TMPDIR:?}/zdd5-mut.XXXXXX") || exit 2
echo "scratch: $SCRATCH"
# fail is the run's verdict so far; complete is set only once every
# selected mutant has a verdict. The exit trap removes the scratch
# directory whole only when both say the run passed.
fail=0
complete=0
cleanup() {
	if [ $complete -eq 1 ] && [ $fail -eq 0 ]; then
		rm -rf "$SCRATCH"
	else
		rm -rf "$SCRATCH/tree" "$SCRATCH/orig" "$SCRATCH/gowork"
		echo "scratch kept: $SCRATCH (logs in $SCRATCH/logs; remove it after reading)"
	fi
}
trap cleanup EXIT
P=internal/rollout
# The default build cache is read-only inside a sandbox.
if [ -z "${GOCACHE:-}" ] && [ ! -w "$(go env GOCACHE)" ]; then
	export GOCACHE=$TMPDIR/gocache
fi
# An archive has no .git, so VCS stamping must be off.
export GOFLAGS="${GOFLAGS:-} -buildvcs=false"
mkdir -p "$SCRATCH/tree" "$SCRATCH/orig" "$SCRATCH/logs" "$SCRATCH/gowork" || exit 2
export GOTMPDIR=$SCRATCH/gowork
git -C "$ROOT" archive HEAD | tar -x -C "$SCRATCH/tree" || exit 2
echo "tree: $(git -C "$ROOT" rev-parse --short HEAD)"
cp -a "$SCRATCH/tree/$P/." "$SCRATCH/orig/" || exit 2

# run LOG: one go test call against the scratch tree, verbose so that the
# test prints its --- PASS or --- FAIL line.
run() {
	(cd "$SCRATCH/tree" && ROLLOUT_SIM_SEEDS="$SEEDS" go test -v -p 1 -count=1 -timeout 20m \
		-run '^TestSimInvariants$' ./$P/) >"$1" 2>&1
}

# integrity LOG: empty when the run executed intact, else what broke it.
integrity() {
	if grep -q '\[build failed\]\|\[setup failed\]' "$1"; then
		echo BUILD
	elif grep -q '^panic: test timed out' "$1"; then
		echo TIMEOUT
	elif grep -qE '^(panic: |fatal error: )' "$1"; then
		echo PANIC
	elif grep -q 'rolloutsim: crash at seed' "$1"; then
		echo CRASH
	elif ! grep -qE -- '--- (PASS|FAIL): TestSimInvariants' "$1"; then
		echo NOT-RUN
	fi
}

# found LOG: the invariants the run reported violated, e.g. "I1 I3".
found() {
	grep -oE 'rolloutsim: I[1-4] violated at seed' "$1" | awk '{print $2}' | sort -u | tr '\n' ' ' | sed 's/ $//'
}

blog="$SCRATCH/logs/baseline.log"
run "$blog"
broke=$(integrity "$blog")
if [ -n "$broke" ]; then
	echo "BROKEN    baseline: $broke; see $blog"
	fail=1
elif grep -q -- '--- FAIL: TestSimInvariants' "$blog"; then
	echo "FAILED    baseline: violations of $(found "$blog") on the unmutated tree; see $blog"
	fail=1
else
	echo "PASSED    baseline: $SEEDS seeds"
fi

while IFS='|' read -r name file inv sub; do
	if [ "$ONLY" != "  " ] && [[ "$ONLY" != *" $name "* ]]; then
		continue
	fi
	marker="rolloutsim:$name"
	src="$SCRATCH/tree/$P/$file"
	# Each marker sits on exactly one line of the package's Go sources.
	lines=$(cat "$SCRATCH/orig"/*.go | grep -cE "$marker\\b")
	if [ "$lines" -ne 1 ]; then
		echo "ERROR     $name: $marker is on $lines lines of $P/*.go, not one"
		fail=1
		continue
	fi
	cp "$SCRATCH/orig/$file" "$src"
	perl -pi -e "if (/\\Q$marker\\E\\b/) { $sub }" "$src"
	if cmp -s "$SCRATCH/orig/$file" "$src"; then
		echo "ERROR     $name: the substitution did not apply to $file"
		fail=1
		continue
	fi
	mutated=$(grep -E "$marker\\b" "$src" | sed 's/^[[:space:]]*//')
	log="$SCRATCH/logs/$name.log"
	run "$log"
	cp "$SCRATCH/orig/$file" "$src"
	broke=$(integrity "$log")
	got=$(found "$log")
	caught=0
	[[ " $got " == *" $inv "* ]] && caught=1
	detail="expects $inv; reported: ${got:-none}; line: $mutated"
	if [ "$broke" = BUILD ]; then
		echo "ERROR     $name: the mutant did not build; $detail; see $log"
		fail=1
	elif [ -n "$broke" ]; then
		kill="not caught"
		[ $caught -eq 1 ] && kill="caught (diagnostic only)"
		echo "BROKEN    $name: execution integrity failed: $broke; $kill; $detail; see $log"
		fail=1
	elif [ $caught -eq 1 ]; then
		echo "CAUGHT    $name: $detail"
	else
		echo "MISSED    $name: $detail"
		fail=1
	fi
done <<<"$MUTANTS"
complete=1
exit $fail
