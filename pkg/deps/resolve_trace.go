package deps

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

// RequirementStep records the source of a floor. An empty Dependency identifies the root.
type RequirementStep struct {
	Dependency     Dependency
	Version        string
	Requires       Dependency
	MinimumVersion string
}

type Resolution struct {
	Selection    map[Dependency]string
	Requirements []RequirementStep
	Chains       map[Dependency][]RequirementStep
	origins      map[requirementNode]requirementOrigin
}

type requirementOrigin struct {
	parent requirementNode
	depth  int
}

func (r *Resolution) Chain(dependency Dependency) []RequirementStep {
	if r.Chains != nil {
		return slices.Clone(r.Chains[dependency])
	}
	node := requirementNode{dependency, r.Selection[dependency]}
	depth := r.origins[node].depth
	if depth == 0 {
		return nil
	}
	chain := make([]RequirementStep, depth)
	for i := depth - 1; i >= 0; i-- {
		parent := r.origins[node].parent
		chain[i] = RequirementStep{
			Dependency: parent.dependency, Version: parent.version,
			Requires: node.dependency, MinimumVersion: node.version,
		}
		node = parent
	}
	return chain
}

// ResolveGraph visits every required version. It retains one predecessor
// per version so a diagnostic can request a single chain.
func ResolveGraph(root *Project, fetch Fetcher) (*Resolution, error) {
	selection := NewSelection()
	result := &Resolution{
		Requirements: []RequirementStep{},
		origins:      map[requirementNode]requirementOrigin{},
	}
	var queue []requirementNode
	enqueue := func(parent requirementNode, project *Project) {
		deps := slices.SortedFunc(maps.Keys(project.Requires), func(a, b Dependency) int {
			return cmp.Compare(a.String(), b.String())
		})
		depth := result.origins[parent].depth + 1
		for _, dependency := range deps {
			floor := project.Requires[dependency].Version
			selection.Add(dependency, floor)
			result.Requirements = append(result.Requirements, RequirementStep{
				Dependency: parent.dependency, Version: parent.version,
				Requires: dependency, MinimumVersion: floor,
			})
			node := requirementNode{dependency, floor}
			// Breadth-first traversal finds a shortest path first. For a tie
			// choose the lexically first declaring project and version.
			old, seen := result.origins[node]
			if !seen {
				queue = append(queue, node)
			} else if old.depth < depth || cmp.Or(
				cmp.Compare(old.parent.dependency.String(), parent.dependency.String()),
				cmp.Compare(old.parent.version, parent.version),
			) <= 0 {
				continue
			}
			result.origins[node] = requirementOrigin{parent, depth}
		}
	}
	enqueue(requirementNode{}, root)
	var failure error
	for i := 0; i < len(queue); i++ {
		node := queue[i]
		project, err := fetch.Fetch(node.dependency, node.version)
		if err != nil {
			failure = fmt.Errorf("resolve %s@%s: %w", node.dependency, node.version, err)
			break
		}
		if project != nil {
			enqueue(node, project)
		}
	}
	result.Selection = selection.Chosen()
	return result, failure
}

func ResolveWithTrace(root *Project, fetch Fetcher) (*Resolution, error) {
	result, err := ResolveGraph(root, fetch)
	chains := make(map[Dependency][]RequirementStep, len(result.Selection))
	for dependency := range result.Selection {
		chains[dependency] = result.Chain(dependency)
	}
	result.Chains = chains
	result.origins = nil
	return result, err
}

type requirementNode struct {
	dependency Dependency
	version    string
}
