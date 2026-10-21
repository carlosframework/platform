#!/bin/sh
# Rewrites .amadan/test-weights.tsv, the measured weights .amadan/test-gate.sh
# deals the split packages' tests by.
#
#   go test -count=1 -json ./internal/console/ >console.json
#   go test -count=1 -json . >root.json
#   .amadan/test-weights.sh console.json root.json
#
# Measure on a quiet machine with the temp root on tmpfs, as CI has it, or
# the fsync-heavy tests weigh several times what they do there. Only
# top-level tests of a second or more are kept; everything else is dealt
# as short, which is what it is.
set -eu

[ $# -gt 0 ] || {
	echo "usage: .amadan/test-weights.sh go-test-json-file..." >&2
	exit 2
}

out=.amadan/test-weights.tsv
{
	printf '# package\ttest\tseconds (.amadan/test-weights.sh, %s)\n' "$(date -u +%Y-%m-%d)"
	cat "$@" | awk '
		/"Action":"(pass|fail)"/ && /"Test":"/ {
			if (!match($0, /"Test":"[^"]*"/)) next
			test = substr($0, RSTART + 8, RLENGTH - 9)
			if (index(test, "/")) next
			if (!match($0, /"Package":"[^"]*"/)) next
			pkg = substr($0, RSTART + 11, RLENGTH - 12)
			if (!match($0, /"Elapsed":[0-9.]+/)) next
			secs = substr($0, RSTART + 10, RLENGTH - 10) + 0
			if (secs >= 1) printf "%s\t%s\t%.1f\n", pkg, test, secs
		}
	' | sort -t "$(printf '\t')" -k1,1 -k3,3gr
} >"$out.tmp"
mv "$out.tmp" "$out"
echo "wrote $out: $(($(wc -l <"$out") - 1)) weighted tests"
