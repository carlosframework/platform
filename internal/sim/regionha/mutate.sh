#!/bin/bash
# Mutation checks for the region HA model (plan Task 14): build the test
# binary once, then run it once per rule with RHASIM_MUTATE set. The sweep
# never copies or edits the source.
#
# The first argument is the test binary (pre-flight ruling S14); its
# directory holds the scratch. Build it, run the sweep, remove the one
# directory:
#
#   D=$(mktemp -d -p "$TMPDIR" rhasim.XXXXXX)
#   go test -c -o "$D/regionha.test" ./internal/sim/regionha/
#   RHASIM_PAR=2 nice -n 19 internal/sim/regionha/mutate.sh "$D/regionha.test" 3000
#   rm -r "$D"
#
#   mutate.sh BIN 3000                    # every rule
#   mutate.sh BIN 3000 rule-a rule-b      # named rules
#   mutate.sh BIN 3000 rule-a,rule-b      # a combination, dropped together
#   RHASIM_LIST=1 mutate.sh BIN 0         # print the rules a run would check, and run nothing
#
# Each rule gets two runs under its mutation: the random sweep
# (TestRegionHA over the seeds) and the rule's deterministic witnesses
# (TestWitnesses, witness_test.go). The verdict line reports both:
#
#   CAUGHT  rule: sweep N of S (first seed n); witness violated|held|none
#
#   CAUGHT    the sweep reported at least one violating seed (replay it with
#             RHASIM_SEED), OR a witness of the rule violated its invariant;
#   MODEL-ONLY  self-reporting model check; unit= names separate production coverage;
#   MISSED    every seed passed and every witness held (or there is none);
#   ERROR     anything else: an unknown rule, a stale binary, a panic, a
#             timeout, output the harness cannot parse, or a witness run
#             that failed. An error is never a detection.
#
# expected-outcomes.txt beside this script may list a rule as `missed` (its
# catch needs a stated combination) or `rare N` (the sweep reaches it only
# at N seeds or more); see that file. The sweep exits nonzero on any ERROR,
# any unexpected MISSED, and any `missed` rule that is CAUGHT (STALE).
#
# The machine is shared: run the sweep once per revision, under nice -n 19.
# RHASIM_PAR (default 1) runs that many rules at once.
set -u
BIN=${1:?usage: mutate.sh TEST-BINARY SEEDS [RULE...]}
SEEDS=${2:?usage: mutate.sh TEST-BINARY SEEDS [RULE...]}
shift 2
PKG=$(cd "$(dirname "$0")" && pwd)
SCRATCH=${RHASIM_SCRATCH:-$(dirname "$BIN")/rhasim}
if [ ! -x "$BIN" ]; then
	echo "no test binary at $BIN; build it with: go test -c -o $BIN ./internal/sim/regionha/" >&2
	exit 2
fi
if [ -n "$(find "$PKG" -name '*.go' -newer "$BIN")" ]; then
	echo "the test binary $BIN is older than the source; rebuild it" >&2
	exit 2
fi
ALL=$(RHASIM_LIST=1 "$BIN") || { echo "$BIN cannot list its rules" >&2; exit 2; }
RULES="$*"
if [ -z "$RULES" ] || [ "$RULES" = "@all" ]; then
	RULES=$ALL
fi
if [ -n "${RHASIM_LIST:-}" ]; then
	printf '%s\n' $RULES
	exit 0
fi
mkdir -p "$SCRATCH/logs" "$SCRATCH/verdicts" || { echo "cannot create $SCRATCH" >&2; exit 2; }
EXPECT="$PKG/expected-outcomes.txt"
# the rules that have witnesses (the witnesses table): a run of one of them
# with no witness output is an ERROR, never "none"
WRULES=$(sed -n '/^var witnesses/,/^}/p' "$PKG/witness_test.go" | grep -o '^\s*{"[a-z0-9-]*",' | tr -d ' \t{",' | sort -u)
# the verdicts of this run only: remove the files inside, by exact name
for f in "$SCRATCH"/verdicts/*; do
	[ -e "$f" ] && { rm -f -- "$f" || exit 2; }
done

# the unmutated sweep first, at the same seed count: if the model violates
# with every rule in place, no catch below means anything
blog="$SCRATCH/logs/unmutated.log"
RHASIM_MUTATE= RHASIM_SEEDS=$SEEDS "$BIN" -test.run '^TestRegionHA$' -test.count=1 -test.v -test.timeout 180m >"$blog" 2>&1
brc=$?
if [ $brc -ne 0 ] || [ "$(grep -c "^    sim_test.go:[0-9]*: $SEEDS seeds, 0 failed; mutated=\"\"" "$blog")" -ne 1 ]; then
	echo "BASELINE unmutated: FAILED (rc=$brc); see $blog" >&2
	exit 1
fi
echo "BASELINE unmutated: sweep 0 of $SEEDS"

# Self-reporting model checks are excluded from the production catch count.
model_witness() {
	case "$1" in
		delete-before-import) echo "internal/host:TestDepartureNoEarlyDelete" ;;
		ack-before-import) echo "internal/host:TestDepartureCompletionRescan" ;;
		ack-with-dead-releaser) echo "internal/host:TestDepartureCompletionRescan" ;;
		proof-wrong-lifetime) echo "internal/termfence:TestTerminationProofBinding;internal/lease:TestTerminationProofAcquireOnly" ;;
		finalizer-counts-as-visitor) echo "internal/activator:TestDepartureFinalizeTelemetry" ;;
		delete-denied-is-complete) echo "internal/host:TestDepartureDeleteDenied" ;;
		reuse-staged-rows-without-manifest-digest) echo "internal/activator:TestHAAdoptManifestBoundary" ;;
		null-is-home) echo "internal/host:TestDepartureIdentityWithoutEdges;internal/host:TestDepartureCoverageIsolation" ;;
		started-waits-for-inventory) echo "internal/hadeparture:TestTerminationConsumerStartupBound" ;;
		esac
}
export -f model_witness

one() {
	r=$1
	tag=$(echo "$r" | tr ',' '+')
	log="$SCRATCH/logs/$tag.log"
	verdict="$SCRATCH/verdicts/$tag"
	for x in $(echo "$r" | tr ',' ' '); do
		if ! echo "$ALL" | grep -qx "$x"; then
			echo "ERROR   $r: no rule named $x" | tee "$verdict"
			return
		fi
	done
	RHASIM_MUTATE=$r RHASIM_SEEDS=$SEEDS "$BIN" -test.run '^TestRegionHA$' -test.count=1 -test.v -test.timeout 180m >"$log" 2>&1
	rc=$?
	if [ "$r" = "start-before-client" ]; then
        "$PKG/mutate-startup.sh" "$SCRATCH" > "$SCRATCH/logs/startup-executable.log" 2>&1
        startup_rc=$?
        if [ "$startup_rc" -eq 0 ]; then
            echo "CAUGHT  $r: executable TestHADepartureProductionWiring/startup; witness violated" | tee "$verdict"
        else
            echo "ERROR   $r: executable mutation rc=$startup_rc" | tee "$verdict"
        fi
        return
    fi
	expect=$(awk -v r="$r" '$1==r {print $2}' "$EXPECT" 2>/dev/null)
	depth=$(awk -v r="$r" '$1==r {print $3}' "$EXPECT" 2>/dev/null)
	nviol=$(grep -o "[0-9]* of $SEEDS seeds violated an invariant" "$log" | head -1 | awk '{print $1}')
	seed=$(grep -o "first seed [0-9]*" "$log" | head -1 | awk '{print $3}')
	clean=$(grep -c "^    sim_test.go:[0-9]*: $SEEDS seeds, 0 failed; mutated=\"$r\"" "$log")
	sweep=""
	if [ $rc -ne 0 ] && [ -n "$nviol" ] && [ -n "$seed" ] && ! grep -q "^panic:\|test timed out" "$log"; then
		sweep="sweep $nviol of $SEEDS (first seed $seed)"
	elif [ $rc -eq 0 ] && [ "$clean" -eq 1 ]; then
		sweep="sweep 0 of $SEEDS"
	fi
	wlog="$SCRATCH/logs/$tag.witness.log"
	RHASIM_MUTATE=$r "$BIN" -test.run '^TestWitnesses$' -test.count=1 -test.v -test.timeout 10m >"$wlog" 2>&1
	wrc=$?
	wit=none
	if grep -q "^    witness_test.go:[0-9]*: witness .*: violated" "$wlog"; then
		wit=violated
	elif grep -q "^    witness_test.go:[0-9]*: witness .*: held" "$wlog"; then
		wit=held
	fi
	if [ $wrc -ne 0 ] || grep -q "^panic:\|test timed out" "$wlog"; then
		echo "ERROR   $r: witness run rc=$wrc; see $wlog" | tee "$verdict"
		return
	fi
	if [ "$wit" = none ]; then
		for x in $(echo "$r" | tr ',' ' '); do
			if echo "$WRULES" | grep -qx "$x"; then
				echo "ERROR   $r: $x has witnesses but the run produced no witness output; see $wlog" | tee "$verdict"
				return
			fi
		done
	fi
	if [ -z "$sweep" ]; then
		echo "ERROR   $r: rc=$rc, no parsable sweep verdict; see $log" | tee "$verdict"
		return
	fi
	caught=0
	if [ "$sweep" != "sweep 0 of $SEEDS" ] || [ "$wit" = violated ]; then
		caught=1
	fi
	if [ $caught -eq 1 ]; then
		model=$(model_witness "$r")
		if [ -n "$model" ]; then
			echo "MODEL-ONLY  $r: $sweep; witness $wit; unit=$model" | tee "$verdict"
		elif [ "$expect" = "missed" ]; then
			echo "STALE   $r: $sweep; witness $wit; but expected-outcomes.txt says missed" | tee "$verdict"
		else
			echo "CAUGHT  $r: $sweep; witness $wit" | tee "$verdict"
		fi
	elif [ "$expect" = "missed" ]; then
		echo "EXPECTED-MISS  $r: $sweep; witness $wit" | tee "$verdict"
	elif [ "$expect" = "rare" ] && [ -n "$depth" ] && [ "$SEEDS" -lt "$depth" ]; then
		echo "EXPECTED-MISS  $r: $sweep; witness $wit (rare: caught at $depth seeds)" | tee "$verdict"
	else
		echo "MISSED  $r: $sweep; witness $wit" | tee "$verdict"
	fi
}
export -f one
export SEEDS BIN SCRATCH WRULES EXPECT ALL PKG
printf '%s\n' $RULES | xargs -P "${RHASIM_PAR:-1}" -I{} bash -c 'one "$@"' _ {}
xrc=$?
if [ $xrc -ne 0 ]; then
	echo "sweep: orchestration failed (xargs rc=$xrc)" >&2
	exit 2
fi
# exactly one well-formed verdict per requested mutation
want=$(printf '%s\n' $RULES | wc -l)
have=$(find "$SCRATCH/verdicts" -type f | wc -l)
if [ "$have" -ne "$want" ]; then
	echo "sweep: $want mutation(s) requested, $have verdict(s) written" >&2
	exit 2
fi
for r in $RULES; do
	v="$SCRATCH/verdicts/$(echo "$r" | tr ',' '+')"
	if ! grep -qE '^(CAUGHT|MODEL-ONLY|MISSED|EXPECTED-MISS|STALE|ERROR) ' "$v" 2>/dev/null; then
		echo "sweep: no well-formed verdict for $r" >&2
		exit 2
	fi
done
bad=$(cat "$SCRATCH"/verdicts/* | grep -c "^ERROR\|^MISSED\|^STALE")
if [ "$bad" -gt 0 ]; then
	echo "sweep: $bad rule(s) ERROR, MISSED or STALE" >&2
	exit 1
fi
caught=$(cat "$SCRATCH"/verdicts/* | grep -c "^CAUGHT ")
model=$(cat "$SCRATCH"/verdicts/* | grep -c "^MODEL-ONLY ")
expected=$(cat "$SCRATCH"/verdicts/* | grep -c "^EXPECTED-MISS ")
echo "sweep: $caught CAUGHT, $model MODEL-ONLY, $expected expected"
