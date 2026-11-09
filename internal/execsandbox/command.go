package execsandbox

func RunscRunArgs(pin RunscPin, id string) ([]string, error) {
	runsc := RunscPath(pin)
	if runsc == "" || !ValidID(id) {
		return nil, ErrRunsc
	}
	return []string{runsc, "--root=/run/carlos-runsc", "--ignore-cgroups", "--network=none", "--host-uds=create", "--overlay2=none", "run", "--bundle", BundleDir(id), id}, nil
}
