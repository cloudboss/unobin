package runtime

import (
	"context"
	"errors"
	"time"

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
		rt, alias, err := e.resourceRegistrationForBinding(rs, step.Address, stepBinding(step))
		if err != nil {
			return diagnostic.Context(step.Address+": read", err)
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
	readJobs := make([]boundedReadJob[*PlanStep], len(jobs))
	for i, s := range jobs {
		lock, timeout := e.nodeLimits(s.Address)
		readJobs[i] = boundedReadJob[*PlanStep]{item: s, lock: lock, timeout: timeout}
	}
	runBoundedReads(
		ctx,
		e.effectiveParallelism(),
		readJobs,
		func(callCtx context.Context, i int, s *PlanStep) {
			start := time.Now()
			e.emitPlanEvent(PlanEvent{
				Address: s.Address,
				Kind:    NodeResource,
				Op:      PlanOpRefresh,
				Stage:   StageStart,
				Time:    start,
			})
			gone[i], errs[i] = guard("reading this resource", true, func() (bool, error) {
				return e.readDestroyTarget(callCtx, rs, s)
			})
			stage := StageDone
			if errs[i] != nil {
				stage = StageFail
			}
			e.emitPlanEvent(PlanEvent{
				Address: s.Address,
				Kind:    NodeResource,
				Op:      PlanOpRefresh,
				Stage:   stage,
				Elapsed: time.Since(start),
				Err:     errs[i],
			})
		},
		func(i int, _ *PlanStep, err error) {
			errs[i] = err
		},
	)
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
	rt, alias, err := e.resourceRegistrationForBinding(rs, step.Address, stepBinding(step))
	if err != nil {
		return false, err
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
