#!/bin/sh
# The test half of `make test`, and so of CI: `.amadan/ci.d/10-gate` runs
# `make test`, which runs this. Still one definition.
#
# What it checks is what `make test` always checked: launchctx's vet and
# tests, `go vet ./...`, a repo-wide `gofmt -l .`, and every test in every
# package with -count=1, plus a second vet with the rootrunner and
# carlos_cutover_witness tags (see vet-tags below). What changed is the
# shape of the run.
#
# The gate's wall clock was the slowest single package, because Go runs
# packages side by side but a package's own tests one after another.
# internal/console took about 440 s on CI's 32 cores while most of them
# sat idle, and the root package was not far behind. So:
#
#   - vet, gofmt, launchctx and the tests all start at once instead of
#     vet finishing before the first test starts;
#   - the packages named in TEST_SPLIT have their top-level tests dealt
#     across several `go test -run` processes running concurrently.
#
# The deal is by measured weight (.amadan/test-weights.tsv, longest first
# onto the least-loaded shard), so one slow test gets a shard to itself
# rather than dragging its neighbours along. A test missing from the
# weights file still runs; it is only dealt as if it were short. Stale
# weights cost balance, never coverage.
#
# THE FENCE. Each split package's test list comes from `go test -list`,
# every name on it goes to exactly one shard, and a shard whose -run
# pattern matches nothing fails the gate. A test can therefore be added,
# renamed or removed without touching this file, and no edit to the
# deal can drop one silently.
#
# Shards are separate processes, so tests that leaned on running in the
# same process as some other test (package state one test leaves for the
# next) can surface here. That is a bug in the test, not in the split.
#
# THE TIMEOUT. Every go test here runs with -timeout 15m, half CI's
# 30-minute job limit. A hung test then fails its own job with Go's
# goroutine dump (go test kills the binary a minute after that if it
# still will not stop) and the gate prints it. At -timeout 30m the job
# limit fired first and the log was empty (main 6c2c167a, 2026-11-10).
#
# WEIGHTS. GATE_WEIGHTS=1 runs the split packages' shards with -json
# and, instead of their logs, prints a fresh test-weights.tsv measured on
# whatever machine ran it (gzipped and base64-encoded, so that it fits in
# the tail of the log CI keeps; the line before it says how to decode
# it). Set it in .amadan/ci.d/10-gate for one push to measure on CI
# itself, copy the printed file in, and unset it again. It
# still gates (exit status and the fence are unchanged), but a passing
# shard's log is not printed and a failing one shows, decoded, the output
# of the tests that failed and of the package (a panic or a timeout). A red run prints no weights: a shard that died
# part-way would drop the rows of the tests it never finished.
#
# The last thing the gate prints is how much CPU its jobs used against
# how long it took, so a slow run says whether it was short of cores.
#
# RACE. GATE_RACE=1 is `make race` (.amadan/checks/race), not `make
# test`: the race detector over RACE_SPLIT's packages and nothing else (no
# vet, gofmt, launchctx, unsplit packages or cutover witnesses; `make
# test` has those). Every test in those packages is dealt onto shards and
# fenced exactly as above, with -race on the list and on every shard.
# RACE_SPLIT overrides the packages and their shard counts the way
# TEST_SPLIT does; TEST_SPLIT itself is ignored in this mode. RACE_ONLY
# narrows a package to the listed tests whose names match a regex and
# RACE_SKIP drops the ones that match ("dir=regex", no spaces); the fence
# then holds for what is left. -race needs
# cgo, so CGO_ENABLED=1 is set here and the machine needs a C compiler.
set -eu

race=""
if [ "${GATE_RACE:-}" = 1 ]; then
	# The packages with real concurrency (.amadan/checks/race says why
	# these and not the rest), heaviest first like TEST_SPLIT.
	: "${RACE_SPLIT=./internal/edge=16 ./internal/activator=8 ./internal/host=2 ./internal/rootaws=1 ./internal/systemd=1 ./internal/inference=1}"
	# internal/host's whole suite under -race is far past the step's
	# budget (every shard ran past fifteen minutes on a 16-core box), so
	# only its loops and its lease handling: the tests named for them.
	: "${RACE_ONLY=./internal/host=Loop|Lease}"
	# Ten bcrypt logins must land inside one rate-limit window, and under
	# -race they take long enough for the bucket to refill.
	: "${RACE_SKIP=./internal/edge=^TestLinkPinForwardedFallback\$}"
	TEST_SPLIT=$RACE_SPLIT
	race=-race
	# The seeded simulations search for invariant breaks, which `make
	# test` does at full breadth. Here they only need to drive the
	# concurrent paths, and at full breadth under -race one link sim
	# alone ran past twelve minutes. A value already set is kept.
	: "${LINKSIM_SEEDS=50}"
	export LINKSIM_SEEDS
	CGO_ENABLED=1
	export CGO_ENABLED
fi

# Heaviest first: shards start in this order once their package's tests
# have compiled, and the packages that dominate the wall clock should not
# queue behind the others.
: "${TEST_SPLIT=./internal/console=24 ./internal/edge=4 ./internal/activator=4 ./internal/host=6 .=5 ./internal/grouproll=2}"
weights=$(pwd)/.amadan/test-weights.tsv
gate_t0=$(date +%s)
# Busy and total jiffies for the whole machine, from /proc/stat's cpu
# line (user nice system idle iowait irq softirq steal), or nothing where
# there is no /proc/stat (a maintainer's Mac).
machine_cpu() {
	awk '$1 == "cpu" { print $2 + $3 + $4 + $7 + $8 + $9, $2 + $3 + $4 + $5 + $6 + $7 + $8 + $9; exit }' /proc/stat 2>/dev/null || true
}
machine_t0=$(machine_cpu)

# A shard count that is not a whole number of at least 1 would take a
# package out of the ordinary run and then launch none of its shards: a
# green gate that ran none of that package's tests. Refuse it up front.
for spec in $TEST_SPLIT; do
	count=${spec#*=}
	case $spec:$count in
	*=*:[0-9]*) ;;
	*)
		echo "TEST_SPLIT entry '$spec' is not dir=count" >&2
		exit 2
		;;
	esac
	case $count in
	*[!0-9]*)
		echo "TEST_SPLIT entry '$spec' needs a whole number of shards" >&2
		exit 2
		;;
	esac
	if [ "$count" -lt 1 ]; then
		echo "TEST_SPLIT entry '$spec' needs at least one shard" >&2
		exit 2
	fi
done

# Stopping the gate stops its jobs: the go test processes and the test
# binaries under them, not just the shells that started them. That covers
# an interrupt, a TERM from the runner, and an early exit while jobs are
# already running. Process groups (set -m) would be simpler, but dash
# turns job control off without a terminal, which is how CI runs it, so
# each job's tree is walked with pgrep -P instead, and the gate refuses
# to start without it rather than leave orphans when it is stopped.
if ! command -v pgrep >/dev/null 2>&1; then
	echo "pgrep is required: without it a stopped gate cannot stop its jobs" >&2
	exit 2
fi
out=$(mktemp -d "${TMPDIR:-/tmp}/carlos-gate-XXXXXX")
# started holds name:pid for every job started; discovery is the one
# foreground command in flight, if any. A job is only signalled while its
# .secs file (the last thing it writes) is absent, so a finished job's
# pid, which the system may since have handed to someone else's process
# on this shared machine, is never touched.
started=""
discovery=""
kill_tree() {
	for child in $(pgrep -P "$1" 2>/dev/null); do
		kill_tree "$child"
	done
	kill -TERM "$1" 2>/dev/null || true
}
stop_jobs() {
	if [ -n "$discovery" ]; then
		kill_tree "$discovery"
	fi
	for job in $started; do
		if [ ! -e "$out/${job%:*}.secs" ]; then
			kill_tree "${job##*:}"
		fi
	done
	wait 2>/dev/null || true
	rm -rf "$out"
}
trap stop_jobs EXIT
trap 'trap - EXIT; stop_jobs; exit 130' INT TERM

names=""
# A failure found before any test runs (a package that will not list, a
# deal that lost a test) is reported as a job of its own, so the jobs
# already running still finish and print rather than being cut off.
fail_job() {
	names="$names $1"
	printf '%s\n' "$2" >>"$out/$1.log"
	echo 1 >"$out/$1.rc"
	echo 0 >"$out/$1.secs"
}
start() {
	start_name=$1
	shift
	names="$names $start_name"
	(
		set +e
		t0=$(date +%s)
		echo $((t0 - gate_t0)) >"$out/$start_name.at"
		"$@" >"$out/$start_name.log" 2>&1
		echo $? >"$out/$start_name.rc"
		echo $(($(date +%s) - t0)) >"$out/$start_name.secs"
	) &
	started="$started $start_name:$!"
}

# Runs one discovery command in the background and waits for it, so an
# interrupt reaches the trap at once instead of after a compile.
discover() {
	"$@" &
	discovery=$!
	discover_rc=0
	wait "$discovery" || discover_rc=$?
	discovery=""
	return "$discover_rc"
}

# The rest of `make test`; `make race` is only the race shards.
if [ -z "$race" ]; then
	start launchctx sh -c 'cd launchctx && go vet ./... && go test ./... -count=1'
	start vet go vet ./...
	# The tagged tests: about 130 test files behind `linux && rootrunner` (the
	# root runner's fixtures, nearly all in internal/host) and the cutover
	# witnesses. Only the root runner and the cutover-witness job below ever
	# compiled them, so a refactor could break a root-runner test and stay
	# green. Its own job rather than tags on the line above, because one file,
	# internal/host/departure_queue_default.go, is `!rootrunner` and would
	# drop out of the plain vet. Nothing here runs those tests: they need
	# root.
	start vet-tags go vet -tags rootrunner,carlos_cutover_witness ./...
	start gofmt sh -c 'fmt_out=$(gofmt -l .); if [ -n "$fmt_out" ]; then echo "gofmt needed:"; echo "$fmt_out"; exit 1; fi; echo "gofmt -l .: clean"'
fi

# The split packages' test lists, all at once. `go test -list` compiles the
# test binary, which the shards then reuse from the build cache. One after
# another the compiles held the last packages' shards back by a minute and
# a half (host's started at +86 s on 2026-11-11); side by side, each
# package waits only for its own. The deal below reads each list in turn,
# as before. Each is its own go command, so a package's list is exactly
# that package's: the fence counts on it.
# A package's tag names its files, its shards and a shell variable, so
# anything but letters, digits and _ becomes _.
split_tag() { echo "$1" | sed 's|^\./||; s|^\.$|root|; s|[^A-Za-z0-9_]|_|g'; }
for spec in $TEST_SPLIT; do
	tag=$(split_tag "${spec%=*}")
	(
		set +e
		t0=$(date +%s)
		go test $race -count=1 -list '.*' "${spec%=*}" >"$out/list-$tag.raw" 2>&1
		echo $? >"$out/list-$tag.rc"
		echo $(($(date +%s) - t0)) >"$out/list-$tag.secs"
	) &
	started="$started list-$tag:$!"
	eval "list_pid_$tag=\$!"
done

if [ -z "$race" ]; then
	# Everything not split runs as one ordinary `go test`. Packages are named
	# by import path, so match TEST_SPLIT's directories through `go list`.
	split_paths=""
	for spec in $TEST_SPLIT; do
		discover go list "${spec%=*}" >"$out/go-list"
		split_paths="$split_paths $(cat "$out/go-list")"
	done
	# go list runs on its own, not in a pipeline: a pipeline's status is its
	# last command's, and a go list that failed halfway would hand on a short
	# package list with a zero status. Each go list goes through discover, and
	# set -e stops the gate on its status.
	discover go list ./... >"$out/go-list"
	all=$(cat "$out/go-list")
	if [ -z "$all" ]; then
		echo "go list ./... found no packages" >&2
		exit 1
	fi
	rest=""
	for p in $all; do
		case " $split_paths " in
		*" $p "*) ;;
		*) rest="$rest $p" ;;
		esac
	done
	# With no packages left, go test would test the current directory instead.
	if [ -n "$rest" ]; then
		# shellcheck disable=SC2086 # one word per package, on purpose
		start rest go test -count=1 -timeout 15m $rest
	fi
	# The fleet-run cutover witnesses (rootfs apps Plan 6 Task 16): the real CLI
	# against a fleet run queued across a lifetimes cutover. They and the console
	# controls they need are built only with this tag, which no other job and no
	# production build sets.
	start cutover-witness go test -count=1 -timeout 15m -tags carlos_cutover_witness -run '^TestQueuedFleetRunAtACutoverExpires' .
fi

# The split shards' -json, in weights mode only (see WEIGHTS above).
shard_json=""
if [ "${GATE_WEIGHTS:-}" = 1 ]; then
	shard_json=-json
fi

# deal_split deals one split package's listed tests onto its shards and
# starts them.
deal_split() {
	spec=$1
	dir=${spec%=*}
	shards=${spec#*=}
	discover go list "$dir" >"$out/go-list"
	pkg=$(cat "$out/go-list")
	tag=$(split_tag "$dir")

	# This package's list, started above, has finished. A list with no
	# status file was killed before it could write one. Benchmarks are
	# listed but never run by a plain `go test`, so they are left out of
	# the deal.
	if [ "$(cat "$out/list-$tag.rc" 2>/dev/null || echo 1)" -ne 0 ]; then
		cp "$out/list-$tag.raw" "$out/$tag.log" 2>/dev/null || true
		fail_job "$tag" "could not list the tests in $pkg"
		return
	fi
	grep -E '^(Test|Example|Fuzz)' "$out/list-$tag.raw" | sort -u >"$out/list-$tag" || true
	# RACE_ONLY's regex for this package, if it names one: only the tests
	# it matches are dealt. A regex that matches none is a failure below.
	set -f # a regex is not a glob
	for only in ${race:+${RACE_ONLY:-}}; do
		if [ "${only%%=*}" = "$dir" ]; then
			grep -E "${only#*=}" "$out/list-$tag" >"$out/list-$tag.only" || true
			mv "$out/list-$tag.only" "$out/list-$tag"
		fi
	done
	for skip in ${race:+${RACE_SKIP:-}}; do
		if [ "${skip%%=*}" = "$dir" ]; then
			grep -vE "${skip#*=}" "$out/list-$tag" >"$out/list-$tag.only" || true
			mv "$out/list-$tag.only" "$out/list-$tag"
		fi
	done
	set +f
	listed=$(wc -l <"$out/list-$tag")
	if [ "$listed" -eq 0 ]; then
		fail_job "$tag" "go test -list found no tests in $pkg, which is not believable"
		return
	fi

	# Longest-processing-time first: heaviest test onto the least-loaded
	# shard. Unweighted tests count as 0.05 s (see test-weights.sh).
	awk -v pkg="$pkg" -v n="$shards" -F '\t' '
		FILENAME == ARGV[1] { if ($1 == pkg) w[$2] = $3; next }
		{ print (($0 in w) ? w[$0] : 0.05) "\t" $0 }
	' "$weights" "$out/list-$tag" | sort -t "$(printf '\t')" -k1,1gr -k2,2 |
		awk -v n="$shards" -F '\t' '
			{
				best = 0
				for (i = 1; i < n; i++) if (load[i] < load[best]) best = i
				load[best] += $1
				print best "\t" $2
			}
		' >"$out/deal-$tag"

	dealt=$(wc -l <"$out/deal-$tag")
	if [ "$dealt" -ne "$listed" ]; then
		fail_job "$tag" "dealt $dealt of $listed tests in $pkg"
		return
	fi

	i=0
	launched=0
	while [ "$i" -lt "$shards" ]; do
		pattern=$(awk -v i="$i" -F '\t' '$1 == i { printf "%s%s", sep, $2; sep = "|" }' "$out/deal-$tag")
		if [ -n "$pattern" ]; then
			start "$tag@$i" go test $race $shard_json -count=1 -timeout 15m -run "^($pattern)\$" "$dir"
			launched=$((launched + $(awk -v i="$i" -F '\t' '$1 == i' "$out/deal-$tag" | wc -l)))
		fi
		i=$((i + 1))
	done
	if [ "$launched" -ne "$listed" ]; then
		fail_job "$tag-deal" "launched $launched of $listed tests in $pkg"
	fi
}

# Each package's shards start as soon as its own list is ready, whatever
# order the lists finish in. A list writes its .secs file last.
pending=$TEST_SPLIT
while [ -n "$pending" ]; do
	left=""
	for spec in $pending; do
		tag=$(split_tag "${spec%=*}")
		if [ -e "$out/list-$tag.secs" ]; then
			eval "wait \$list_pid_$tag" || true
			deal_split "$spec"
		else
			left="$left $spec"
		fi
	done
	pending=$left
	if [ -n "$pending" ]; then
		sleep 1
	fi
done

wait
started=""

failed=""
for name in $names; do
	# A job with no status file was killed before it could write one.
	rc=$(cat "$out/$name.rc" 2>/dev/null || echo 1)
	echo "=== $name ($(cat "$out/$name.secs" 2>/dev/null || echo '?') s, from +$(cat "$out/$name.at" 2>/dev/null || echo '?') s)"
	case $shard_json:$name in
	-json:*@*)
		if [ "$rc" -ne 0 ]; then
			# Two passes over the JSON: which tests failed, then their
			# output lines and the package's own, unescaped enough to read.
			awk '
				function field(name,   m) {
					if (!match($0, "\"" name "\":\"([^\"\\\\]|\\\\.)*\"")) return ""
					return substr($0, RSTART + length(name) + 4, RLENGTH - length(name) - 5)
				}
				NR == FNR { if ($0 ~ /"Action":"fail"/) failed[field("Test")] = 1; next }
				$0 ~ /"Action":"output"/ && (field("Test") in failed) {
					out = field("Output")
					gsub(/\\n/, "\n", out); gsub(/\\t/, "\t", out); gsub(/\\"/, "\"", out)
					printf "%s", out
				}
			' "$out/$name.log" "$out/$name.log" 2>/dev/null || true
		fi
		;;
	*) cat "$out/$name.log" 2>/dev/null || true ;;
	esac
	case $name in
	*@*)
		if grep -q 'no tests to run' "$out/$name.log"; then
			echo "--- $name matched no tests; its -run pattern has drifted from the list"
			rc=1
		fi
		;;
	esac
	[ "$rc" -eq 0 ] || failed="$failed $name"
done

# How long each split package's tests took to compile and list, side by
# side from the start: a shard cannot start before its package's list.
lists=""
for spec in $TEST_SPLIT; do
	tag=$(split_tag "${spec%=*}")
	lists="$lists $tag $(cat "$out/list-$tag.secs" 2>/dev/null || echo '?') s,"
done
echo "=== lists:${lists%,}"

# CPU used against wall clock. The shell's `times` covers every job it
# has waited for, and each job waited for its go test and the test
# binaries under it, so this is the whole gate's CPU. Busy cores well
# under the machine's count mean the run was waiting, not computing; the
# machine's own figure includes whatever else was running on it.
wall=$(($(date +%s) - gate_t0))
cores=$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo '?')
# `times` writes to a file, not a pipe: in a pipeline it would run in a
# subshell, which has waited for nothing.
times >"$out/times"
awk -v wall="$wall" -v cores="$cores" -v m0="$machine_t0" -v m1="$(machine_cpu)" '
	NR == 2 {
		gsub(/[ms]/, " ")
		cpu = $1 * 60 + $2 + $3 * 60 + $4
		line = sprintf("=== cpu: the gate used %d cpu-seconds in %d s, about %.1f of %s cores", cpu, wall, (wall > 0 ? cpu / wall : 0), cores)
		split(m0, a, " "); split(m1, b, " ")
		if (b[2] > a[2]) line = line sprintf("; the machine as a whole was %d%% busy", 100 * (b[1] - a[1]) / (b[2] - a[2]))
		print line
	}
' "$out/times"

shard_logs=$(for name in $names; do
	case $name in *@*) echo "$out/$name.log" ;; esac
done)
if [ -n "$shard_json" ] && [ -n "$failed" ]; then
	echo "=== no test-weights.tsv: a red run's timings are incomplete"
elif [ -n "$shard_json" ] && [ -n "$shard_logs" ]; then
	# shellcheck disable=SC2086 # one file per split shard, on purpose
	.amadan/test-weights.sh $shard_logs
	# CI keeps only the last 333 KB or so of a step's log, and the file
	# outgrew that: printed plain, its head scrolled away (2026-12-10).
	# So it goes out compressed, about a tenth of the size, where gzip and
	# base64 are there to do it.
	if command -v gzip >/dev/null 2>&1 && command -v base64 >/dev/null 2>&1; then
		echo "=== test-weights.tsv measured on this run, gzipped and base64:"
		echo "=== the lines up to '=== end' are: base64 -d | gunzip >.amadan/test-weights.tsv"
		gzip -9c .amadan/test-weights.tsv >"$out/weights.gz"
		base64 "$out/weights.gz"
	else
		echo "=== test-weights.tsv measured on this run"
		cat .amadan/test-weights.tsv
	fi
	echo "=== end test-weights.tsv"
fi

if [ -n "$failed" ]; then
	# The logs above can run to megabytes, and CI keeps only the tail, so
	# a failing test's name used to scroll out of sight (main bcae2a72,
	# 2026-10-25). Each failed job's verdict lines are repeated here, last:
	# the test names, their file:line messages, a panic, and the tests a
	# timeout reports as still running.
	echo
	echo "Failure summary:"
	for name in $failed; do
		echo "--- $name"
		grep -E '^[[:space:]]*--- FAIL|^panic:|^FAIL[[:space:]]|^[[:space:]]+[A-Za-z0-9_./-]+_test\.go:[0-9]+:|^[[:space:]]*running tests:|^[[:space:]]+Test[A-Za-z0-9_/-]* \([0-9.]+[a-z]+\)$' "$out/$name.log" 2>/dev/null | head -60 || true
		# A race fails its test with no message of its own, and CI keeps
		# only the log's tail, so the reports themselves come here too.
		if [ -n "$race" ]; then
			awk '/WARNING: DATA RACE/ { n++; p = n <= 3 } p && !/go-dist/ { print } /^==================$/ { p = 0 }' "$out/$name.log" 2>/dev/null | head -80 || true
		fi
	done
	echo
	echo "FAILED:$failed"
	exit 1
fi
