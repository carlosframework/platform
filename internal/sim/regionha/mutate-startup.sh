#!/bin/bash
set -eu
scratch=${1:?owned scratch directory required}
root=$(git rev-parse --show-toplevel)
work=$(mktemp -d -p "$scratch" startup.XXXXXX)
trap 'rm -rf -- "$work"' EXIT
python3 - "$root" "$work" <<'PY'
import json,pathlib,sys
root,work=map(pathlib.Path,sys.argv[1:])
source=root/'internal/hadeparture/consumer.go'
s=source.read_text()
assert s.count('close(c.started)')==1
s=s.replace('close(c.started)','// startup mutation moved the acknowledgment')
assert s.count('c.invoked = true')==1
s=s.replace('c.invoked = true','c.invoked = true\n close(c.started)')
changed=work/'consumer.go';changed.write_text(s)
(work/'overlay.json').write_text(json.dumps({'Replace':{str(source):str(changed)}}))
PY
# This compiles and executes the actual arm helper and consumer with the bad
# acknowledgment ordering. A compile error or unrelated failure is not a catch.
set +e
TMPDIR=/home/paulca/t RHASIM_MUTATE= go test -overlay "$work/overlay.json" ./internal/host -run '^TestHADepartureProductionWiring/startup$' -count=1 -v > "$work/result" 2>&1
rc=$?
set -e
cat "$work/result"
if [ "$rc" -ne 1 ] || ! grep -q 'Started before client initialization or successful receive' "$work/result"; then
 exit 2
fi
