"""List the Python roll tests the Go parity ledger must cover (spec §10.4).

Writes one line per `def test_` method, and per row of the roll suite's
classify table (set on ClassifyTests as test_table_<row>), as
`<source>\t<Class>.<test>`, for
scripts/region_group_roll_test.py (roll), region_group_held_test.py (held),
region_group_probe_test.py (probe), and the floor branch's held tests that
are not on this branch (held-floor, read with `git show`). The list is
generated once and frozen at the port's merge:

    python3 scripts/grouproll-golden/python_tests.py \\
        > internal/grouproll/testdata/python-tests.txt
"""

import sys

sys.dont_write_bytecode = True

import ast  # noqa: E402
import subprocess  # noqa: E402
from pathlib import Path  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
FILES = [
    ("roll", "scripts/region_group_roll_test.py"),
    ("held", "scripts/region_group_held_test.py"),
    ("probe", "scripts/region_group_probe_test.py"),
]
FLOOR = "origin/held-floor-sha-map:scripts/region_group_held_test.py"


def tests(source):
    out = []
    for node in ast.parse(source).body:
        if isinstance(node, ast.ClassDef):
            for item in node.body:
                if isinstance(item, ast.FunctionDef) and item.name.startswith("test_"):
                    out.append(f"{node.name}.{item.name}")
        # The roll suite's classify table: each row is set on ClassifyTests
        # as test_table_<row>.
        if isinstance(node, ast.Assign) and any(
                isinstance(t, ast.Name) and t.id == "CLASSIFY_ROWS" for t in node.targets):
            for row in node.value.elts:
                out.append(f"ClassifyTests.test_table_{row.elts[0].value}")
    return out


def main():
    seen = set()
    lines = []
    for name, path in FILES:
        for test in tests((ROOT / path).read_text()):
            lines.append(f"{name}\t{test}")
            if name == "held":
                seen.add(test)
    floor = subprocess.run(["git", "show", FLOOR], cwd=ROOT, check=True, capture_output=True, text=True).stdout
    for test in tests(floor):
        if test not in seen:
            lines.append(f"held-floor\t{test}")
    sys.stdout.write("\n".join(lines) + "\n")


if __name__ == "__main__":
    main()
