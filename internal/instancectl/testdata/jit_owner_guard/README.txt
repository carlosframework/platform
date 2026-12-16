Fixtures for TestBinaryUnitStartsPassTheJITOwnerGate (jit_owner_guard_test.go):
each file is parsed alone, never built, and must produce the problem the
test lists for it. The function names mirror the real starters so the
gated and exempt lists apply.
