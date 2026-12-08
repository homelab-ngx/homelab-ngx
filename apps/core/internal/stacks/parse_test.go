package stacks

// ParseManifest is manifest validation with a domain alone, for the tests.
func ParseManifest(data []byte, domain string) (Manifest, error) {
	return parseManifest(data, domain, "")
}

func parseManifest(data []byte, domain, stateDir string) (Manifest, error) {
	vm, err := ValidateManifest(data, ManifestHost{Domain: domain, StateDir: stateDir})
	return vm.Manifest, err
}
