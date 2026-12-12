package deps

// Fetcher fetches a dependency's project at a required version, for the
// version walk. It returns nil when the dependency declares no project:
// a leaf with no further dependencies, such as a Go library or a UB
// library that imports nothing remote.
type Fetcher interface {
	Fetch(dep Dependency, version string) (*Project, error)
}

// Resolve selects the highest floor reached for each dependency. A lower
// release can have requirements absent from the selected release.
func Resolve(root *Project, fetch Fetcher) (map[Dependency]string, error) {
	result, err := ResolveGraph(root, fetch)
	if err != nil {
		return nil, err
	}
	return result.Selection, nil
}
