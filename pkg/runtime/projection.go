package runtime

import (
	"errors"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func durableProjection(value *evaluatedValue) (state.Projection, error) {
	remaining := state.MaxProjectionNodes
	projection, err := projectDurableValue(value, 0, &remaining)
	if err != nil {
		return state.Projection{}, err
	}
	return projection, projection.Validate()
}

func projectDurableValue(
	value *evaluatedValue, depth int, remaining *int,
) (state.Projection, error) {
	*remaining--
	if depth > state.MaxProjectionDepth || *remaining < 0 {
		return state.Projection{}, errors.New("evaluated value exceeds projection limits")
	}
	if value == nil {
		return state.Projection{}, errors.New("missing evaluated value")
	}
	if value.kind == valuePending || value.pendingDomain || len(value.evalPrereqs) > 0 {
		return projectPendingValue(value, remaining)
	}
	if len(value.origins) > 0 || len(value.domainOrigins) > 0 {
		return state.Projection{Kind: state.ProjectionTemporary}, nil
	}
	switch value.kind {
	case valueAbsent:
		return state.Projection{Kind: state.ProjectionAbsent}, nil
	case valueNull, valueScalar:
		return state.ProjectPublic(value.scalar)
	case valueObject:
		members := make(map[string]state.Projection, len(value.members))
		for _, name := range sortedKeys(value.members) {
			child, err := projectDurableValue(value.members[name], depth+1, remaining)
			if err != nil {
				return state.Projection{}, err
			}
			members[name] = child
		}
		return state.Projection{Kind: state.ProjectionObject, Members: members}, nil
	case valueList:
		items := make([]state.Projection, len(value.elements))
		for i, item := range value.elements {
			child, err := projectDurableValue(item, depth+1, remaining)
			if err != nil {
				return state.Projection{}, err
			}
			items[i] = child
		}
		return state.Projection{Kind: state.ProjectionList, Items: items}, nil
	default:
		return state.Projection{}, errors.New("unsupported evaluated projection type")
	}
}

func projectPendingValue(value *evaluatedValue, remaining *int) (state.Projection, error) {
	lifetimes := value.lifetimes
	if lifetimes == 0 {
		if value.hasTemporaryOrigin() {
			lifetimes = lifetimeTemporary
		} else {
			return state.Projection{}, errors.New("pending value has no persistence classification")
		}
	}
	projection := state.Projection{Kind: state.ProjectionPending}
	if lifetimes&lifetimePublic != 0 {
		projection.Allowed = append(projection.Allowed, state.ClassificationPublic)
	}
	if lifetimes&lifetimeTemporary != 0 {
		projection.Allowed = append(projection.Allowed, state.ClassificationTemporary)
	}
	prereqs := valueEvalPrereqs(value)
	*remaining -= len(prereqs)
	if *remaining < 0 {
		return state.Projection{}, errors.New("evaluated value exceeds projection limits")
	}
	seen := make(map[state.Prerequisite]bool, len(prereqs))
	for _, p := range prereqs {
		ref := state.Prerequisite{Address: p.address, View: p.view, Generation: p.generation}
		if !seen[ref] {
			projection.Prerequisites = append(projection.Prerequisites, ref)
			seen[ref] = true
		}
	}
	return projection, nil
}
