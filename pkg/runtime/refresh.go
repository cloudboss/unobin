package runtime

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// RefreshResult reports what Refresh did. Refreshed counts leaf
// entries whose outputs were updated to match what was observed;
// Dropped counts leaves whose Read returned ErrNotFound and were
// removed from state.
type RefreshResult struct {
	WrittenRev string
	Refreshed  int
	Dropped    int
}

// Refresh reads every resource recorded in prior state and writes a
// fresh snapshot whose resource outputs reflect the observation. Missing
// resources are removed. Other entries and stack outputs stay unchanged.
// The stack lock covers the operation; refresh does not write resources.
func (e *Executor) Refresh(ctx context.Context) (result *RefreshResult, err error) {
	if e.Store == nil {
		return nil, errors.New("executor: Store is required")
	}
	release, err := acquireStateLock(ctx, e.Store, e.effectiveUnlockTimeout())
	if err != nil {
		return nil, err
	}
	defer func() { err = release(err) }()
	rs, err := e.initObservedRun(ctx)
	if err != nil {
		return nil, err
	}
	startingRevision := rs.priorRevision
	res := &RefreshResult{}
	defer rs.operation.finish()
	ctx = rs.operation.ctx
	if rs.prior == nil {
		return &RefreshResult{}, nil
	}

	type leafResult struct {
		idx     int
		updated *state.Entry
		dropped bool
		err     error
	}
	leaves := []*state.Entry{}
	preserved := []*state.Entry{}
	for _, ent := range rs.prior.Entries {
		if ent.Composite || ent.Category != string(NodeResource) {
			preserved = append(preserved, cloneEntry(ent))
			continue
		}
		leaves = append(leaves, ent)
	}
	if err := e.verifyPriorResourceBindings(rs, leaves, ""); err != nil {
		return nil, err
	}
	priorRS, err := e.preparePriorConfigurations(ctx, rs, rs.prior, e.Inputs, true, leaves)
	if err != nil {
		return nil, err
	}
	results := make([]leafResult, len(leaves))
	jobs := make([]boundedReadJob[*state.Entry], len(leaves))
	for i, ent := range leaves {
		lock, timeout := e.nodeLimits(ent.Address)
		jobs[i] = boundedReadJob[*state.Entry]{item: ent, lock: lock, timeout: timeout}
	}
	runBoundedReads(
		ctx,
		e.effectiveParallelism(),
		jobs,
		func(callCtx context.Context, i int, ent *state.Entry) {
			start := time.Now()
			e.emitPlanEvent(PlanEvent{
				Address: ent.Address,
				Kind:    NodeResource,
				Op:      PlanOpRefresh,
				Stage:   StageStart,
				Time:    start,
			})
			var dropped bool
			updated, err := guard(
				"refreshing this resource",
				true,
				func() (*state.Entry, error) {
					u, d, rerr := e.refreshLeaf(callCtx, rs, ent)
					dropped = d
					return u, rerr
				},
			)
			stage := StageDone
			if err != nil {
				stage = StageFail
			}
			e.emitPlanEvent(PlanEvent{
				Address: ent.Address,
				Kind:    NodeResource,
				Op:      PlanOpRefresh,
				Stage:   stage,
				Elapsed: time.Since(start),
				Err:     err,
			})
			results[i] = leafResult{idx: i, updated: updated, dropped: dropped, err: err}
		},
		func(i int, _ *state.Entry, err error) {
			results[i] = leafResult{idx: i, err: err}
		},
	)
	rs.next.Entries = append(rs.next.Entries, preserved...)
	for _, r := range results {
		if r.err != nil {
			return nil, diagnostic.Context(leaves[r.idx].Address, r.err)
		}
		if r.dropped {
			res.Dropped++
			continue
		}
		rs.next.Entries = append(rs.next.Entries, r.updated)
		res.Refreshed++
	}
	rs.nextEntries = nil
	if err := e.applyRefreshPersistenceTransitions(rs, priorRS); err != nil {
		return nil, err
	}
	rs.next.Outputs = maps.Clone(rs.prior.Outputs)
	rs.next.SensitiveOutputs = slices.Clone(rs.prior.SensitiveOutputs)

	rev, err := e.persist(ctx, rs)
	if err != nil {
		// SetCurrent can publish a revision before it reports a sync error.
		checkCtx, cancel := detachedTimeoutContext(ctx, e.effectivePersistTimeout())
		current, readErr := checkedCurrentRevision(checkCtx, e.Store)
		cancel()
		if readErr != nil {
			return nil, errors.Join(err, readErr)
		}
		if current != "" && current != startingRevision {
			res.WrittenRev = current
			return res, err
		}
		return nil, err
	}
	res.WrittenRev = rev
	return res, nil
}

func (e *Executor) refreshLeaf(
	ctx context.Context,
	rs *runState,
	ent *state.Entry,
) (*state.Entry, bool, error) {
	rt, alias, err := e.resourceRegistrationForBinding(rs, ent.Address, bindingFromEntry(ent))
	if err != nil {
		return nil, false, err
	}
	migrated, err := migrateEntry(rt, alias, ent.SchemaVersion,
		MigrationState{Inputs: ent.Inputs, Outputs: ent.Outputs})
	if err != nil {
		return nil, false, err
	}
	cfg, err := e.configForStateAddress(rs, ent.Address, alias)
	if err != nil {
		return nil, false, err
	}
	priorConfig, err := ent.Configuration.PublicMap()
	if err != nil {
		return nil, false, err
	}
	observed, err := e.readObserved(ctx, rt, alias, cfg, resourcePrior{
		Inputs:        migrated.Inputs,
		Outputs:       migrated.Outputs,
		Configuration: priorConfig,
	})
	if errors.Is(err, ErrNotFound) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	if _, err := e.stableIDForObservation(
		rt, migrated.Inputs, migrated.Outputs, observed,
	); err != nil {
		return nil, false, err
	}
	return &state.Entry{
		Address:          ent.Address,
		Composite:        false,
		Category:         string(NodeResource),
		Binding:          bindingFromEntry(ent),
		SchemaVersion:    rt.SchemaVersion(),
		SensitiveInputs:  ent.SensitiveInputs,
		SensitiveOutputs: ent.SensitiveOutputs,
		TriggerHash:      ent.TriggerHash,
		Inputs:           migrated.Inputs,
		Outputs:          observed,
		Configuration:    ent.Configuration.Clone(),
		DependsOn:        ent.DependsOn,
	}, false, nil
}
