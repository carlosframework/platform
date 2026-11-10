#!/bin/bash
# ha-roll-probe.sh OUT SECONDS INTERVAL HOST IP...
#
# The roll probe (#421 finding 1). Every INTERVAL seconds, GET https://HOST/
# through each IP (an NLB address, or a fixed box in the target group) and
# append one line per answer to OUT:
#
#   <UTC time> <ip> <code> ra=<Retry-After> answer=<X-Carlos-Answer> box=<X-Carlos-Box> app=<app's box=...> [body=<first 160 bytes>]
#
# answer and box are set on every 503 the platform writes (edge.Unavailable):
# answer names the path, box is the answering box's tag (the first 12 hex
# digits of the SHA-256 of its label; match it with
#   printf %s LABEL | sha256sum | cut -c1-12).
# app is the fixture app's own box=... from a 200 body. Every non-200 also
# records the start of its body, one line, so an answer from outside the
# helper (an app's own 503, a load balancer's) is still told apart.
#
# Scratch headers go in a fresh mktemp directory, removed at the end.
set -u
if [ $# -lt 5 ]; then
	echo "usage: $0 OUT SECONDS INTERVAL HOST IP..." >&2
	exit 2
fi
out=$1 secs=$2 every=$3 host=$4
shift 4
scratch=$(mktemp -d)
trap 'wait; rm -rf "$scratch"' EXIT
end=$(($(date +%s) + secs))
n=0
while [ "$(date +%s)" -lt "$end" ]; do
	for ip in "$@"; do
		n=$((n + 1))
		(
			t=$(date -u +%T.%3N)
			h="$scratch/h.$n" b="$scratch/b.$n"
			c=$(curl -s -m 8 -D "$h" -o "$b" --resolve "$host:443:$ip" "https://$host/" -w '%{http_code}' 2>/dev/null)
			hdr() { grep -i "^$1:" "$h" 2>/dev/null | head -1 | tr -d '\r' | cut -d' ' -f2- | tr -cd '[:alnum:]._:-'; }
			app=$(grep -o 'box=[A-Za-z0-9.-]*' "$b" 2>/dev/null | head -1 | cut -d= -f2)
			line="$t $ip ${c:-000} ra=$(hdr Retry-After) answer=$(hdr X-Carlos-Answer) box=$(hdr X-Carlos-Box) app=$app"
			if [ "${c:-000}" != 200 ]; then
				line="$line body=$(head -c 160 "$b" 2>/dev/null | tr '\n\r\t' '   ' | tr -cd '[:print:]')"
			fi
			echo "$line" >>"$out"
			rm -f "$h" "$b"
		) &
	done
	sleep "$every"
done
