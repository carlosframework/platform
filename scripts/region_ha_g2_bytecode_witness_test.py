import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


class WitnessBytecodeTest(unittest.TestCase):
    def test_entry_points_do_not_write_bytecode(self):
        scripts = Path(__file__).resolve().parent
        files = ("region-ha-g2-pool-witness.py", "region-ha-g2-loss-witness.py",
                 "region_ha_g2_witness.py")
        for entry in files:
            with self.subTest(entry=entry), tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as directory:
                root = Path(directory)
                for name in files:
                    shutil.copyfile(scripts / name, root / name)
                # -E ignores inherited Python bytecode settings; the script must protect itself.
                result = subprocess.run(
                    [sys.executable, "-E", str(root / entry), "--dry-run",
                     "--worktree", str(root), "--expected-tip", "a" * 40,
                     "--evidence-dir", str(root / "evidence")],
                    cwd=root, capture_output=True, text=True, timeout=30, check=True)
                self.assertIn("DRY RUN ONLY: zero AWS calls, no acceptance claimed", result.stdout)
                self.assertEqual(sorted(path.name for path in root.iterdir()), sorted(files))


if __name__ == "__main__":
    unittest.main()
