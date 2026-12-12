package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// Composite destroy steps retain an empty node kind in the plan encoding.
// Their composite marker indicates state removal without a provider lifecycle.
func destroyEntryClassification(entry *state.Entry) (kind Category, composite, ok bool) {
	switch Category(entry.Category) {
	case NodeResource, NodeAction, NodeDataSource:
		if entry.Composite {
			return "", true, true
		}
		return Category(entry.Category), false, true
	}
	return "", false, false
}

func (e *Executor) migrateDestroySteps(rs *runState, steps []*PlanStep) error {
	for _, step := range steps {
		if step.Decision != DecisionDestroy || step.Kind != NodeResource {
			continue
		}
		prior := rs.priorEntry(step.Address)
		if prior == nil {
			continue
		}
		alias, typeName, ok := stepBindingParts(step)
		if !ok {
			continue
		}
		lib, ok := e.librariesForAddress(rs, step.Address)[alias]
		if !ok {
			continue
		}
		rt, ok := lib.Resources[typeName]
		if !ok {
			continue
		}
		migrated, err := migrateEntry(rt, alias, prior.SchemaVersion, MigrationState{
			Inputs:  step.PriorInputs,
			Outputs: step.PriorOutputs,
		})
		if err != nil {
			return diagnostic.Context(step.Address+": migrate", err)
		}
		step.Inputs = migrated.Inputs
		step.PriorInputs = migrated.Inputs
		step.PriorOutputs = migrated.Outputs
	}
	return nil
}

// readDestroySteps reads each destroy step's resource so the plan can
// tell an already-absent resource from one that still needs deleting.
// A read that comes back not-found marks the step AlreadyGone, so apply
// drops the entry without calling Delete.
func (e *Executor) readDestroySteps(
	ctx context.Context, rs *runState, steps []*PlanStep,
) error {
	var jobs []*PlanStep
	for _, s := range steps {
		if s.Decision == DecisionDestroy && s.Kind == NodeResource {
			jobs = append(jobs, s)
		}
	}
	if len(jobs) == 0 {
		return nil
	}
	gone := make([]bool, len(jobs))
	errs := make([]error, len(jobs))
	sem := make(chan struct{}, e.effectiveParallelism())
	var wg sync.WaitGroup
	for i, s := range jobs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			errs[i] = ctx.Err()
			continue
		}
		wg.Go(func() {
			defer func() { <-sem }()
			gone[i], errs[i] = guard("reading this resource", true, func() (bool, error) {
				return e.readDestroyTarget(ctx, rs, s)
			})
		})
	}
	wg.Wait()
	for i, s := range jobs {
		if errs[i] != nil {
			return diagnostic.Context(s.Address+": read", errs[i])
		}
		s.AlreadyGone = gone[i]
	}
	return nil
}

// readDestroyTarget resolves a destroy step's library from its binding
// and reads the resource, reporting whether it is already gone.
func (e *Executor) readDestroyTarget(
	ctx context.Context, rs *runState, step *PlanStep,
) (bool, error) {
	alias, typeName, ok := stepBindingParts(step)
	if !ok {
		return false, fmt.Errorf("missing binding for %q", step.Address)
	}
	lib, ok := e.librariesForAddress(rs, step.Address)[alias]
	if !ok {
		return false, fmt.Errorf("library %q is not imported", alias)
	}
	rt, ok := lib.Resources[typeName]
	if !ok {
		return false, fmt.Errorf("library %s has no resource %q", alias, typeName)
	}
	cfg, configuration, err := e.priorTargetConfiguration(rs, step.Address, alias)
	if err != nil {
		return false, err
	}
	step.Configuration = configuration
	priorConfig, err := step.PriorConfiguration.PublicMap()
	if err != nil {
		return false, err
	}
	prior := resourcePrior{
		Inputs:        step.PriorInputs,
		Outputs:       step.PriorOutputs,
		Configuration: priorConfig,
	}
	observed, err := e.readObserved(ctx, rt, alias, cfg, prior)
	if errors.Is(err, ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	expected, err := e.stableIDForObservation(rt, prior.Inputs, prior.Outputs, observed)
	if err != nil {
		return false, err
	}
	step.ExpectedStableID = expected
	return false, nil
}
