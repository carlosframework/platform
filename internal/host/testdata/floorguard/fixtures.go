package host

// Negative fixtures for TestOneFloorBoundPerFloor, laid over the package
// at test time only (never built). Each one reads a floor a way the guard
// must refuse; the test checks it refuses every one by name.

func floorFixtureBoundMethod(f rootMovesFloors) error {
	_, err := f.bound()
	return err
}

func floorFixtureRecord(f rootMovesFloors) error {
	_, err := f.record(rootFloorAccepted)
	return err
}

func floorFixtureLegacyJSON(dd string) error {
	_, err := readRootLegacyProtocolJSON(dd, "x")
	return err
}

func floorFixtureNilBound(f rootMovesFloors) rootFloorJudge {
	return rootFloorJudge{floors: f, bound: nil}
}

func floorFixtureNoBound(f rootMovesFloors) rootFloorJudge {
	return rootFloorJudge{floors: f}
}

func floorFixtureSelectorWithoutBound(dd string) error {
	_, err := readLocalFloor(dd)
	return err
}
