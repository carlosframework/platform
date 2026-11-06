#!/usr/bin/env python3
"""Task 10 controller; --dry-run makes zero AWS calls."""
import sys

sys.dont_write_bytecode = True

from region_ha_g2_witness import *

if __name__ == "__main__":
    sys.exit(main())
