package appconfig

// dropKEM rebuilds Keys outside LoadKeys, keeping only the P-256 key: a
// populated Keys literal and a write of Keys.p256. The guard must name both.
func dropKEM(k Keys, b Binding, env string) ([]byte, error) {
	return OpenKeys(Keys{p256: k.P256()}, b, env, "")
}
