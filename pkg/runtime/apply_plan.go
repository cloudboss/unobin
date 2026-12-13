package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// ApplyPlan executes a previously computed PlanFile against the
// Executor's libraries, store, and parsed source. The DAG passed on the
// Executor is used for output expressions, while resource and action
// bodies come from the plan. The plan's stack identity must match the
// Executor's, and the prior state's rev must match what the plan was
// computed against. The stack's lock is held for the duration.
func (e *Executor) ApplyPlan(ctx context.Context, pf *PlanFile) (result *ExecResult, err error) {
	if e.Store == nil {
		return nil, NewApplyFailure(
			ApplyFailureSetup, errors.New("executor: Store is required"),
		)
	}
	if pf.Factory.Name != e.Factory.Name ||
		pf.Factory.Version != e.Factory.Version ||
		pf.Factory.ContentRevision != e.Factory.ContentRevision {
		return nil, NewApplyFailure(ApplyFailureSetup, fmt.Errorf(
			"plan was computed for %s %s (content-revision %s), this binary is %s %s (content-revision %s)",
			pf.Factory.Name, pf.Factory.Version, pf.Factory.ContentRevision,
			e.Factory.Name, e.Factory.Version, e.Factory.ContentRevision))
	}
	if stack := e.Store.Stack(); pf.Stack != stack {
		return nil, NewApplyFailure(ApplyFailureSetup, fmt.Errorf(
			"plan was computed for stack %q, this backend is stack %q", pf.Stack, stack,
		))
	}

	release, err := AcquireStateLock(ctx, e.Store)
	if err != nil {
		return nil, NewApplyFailure(ApplyFailureSetup, err)
	}
	defer func() {
		unlockErr := release(nil)
		if unlockErr == nil {
			return
		}
		failure, ok := AsApplyFailure(err)
		if !ok {
			err = NewApplyFailure(ApplyFailureFinalize, errors.Join(err, unlockErr))
			return
		}
		err = NewApplyFailure(failure.Stage, errors.Join(failure.Cause, unlockErr))
	}()

	currentRev, err := checkedCurrentRevision(e.Store)
	if err != nil {
		return nil, NewApplyFailure(ApplyFailureSetup, err)
	}
	if currentRev != pf.StateRev {
		return nil, NewApplyFailure(ApplyFailureSetup, fmt.Errorf(
			"state-rev drift: plan was computed against %q, "+
				"current is %q; must rerun the plan", pf.StateRev, currentRev,
		))
	}

	if len(e.Inputs) != 0 && !sameInputs(e.Inputs, pf.Inputs) {
		return nil, NewApplyFailure(ApplyFailureSetup,
			errors.New("root inputs changed since the plan was computed"))
	}
	rs, err := e.initRun(ctx, currentRev, pf.Inputs)
	if err != nil {
		return nil, NewApplyFailure(ApplyFailureSetup, err)
	}
	defer rs.operation.finish()
	ctx = rs.operation.ctx
	e.prepareApplySnapshot(rs)
	rs.applying = true
	rs.importedLegacyPlan = pf.ImportedFormatVersion == LegacyPlanFormatVersion
	rs.mutatedUpstreams = map[string]bool{}
	for i := range pf.Steps {
		if stepMutates(&pf.Steps[i]) {
			rs.mutatedUpstreams[pf.Steps[i].Address] = true
			rs.mutatedUpstreams[declarationAddress(pf.Steps[i].Address)] = true
		}
	}
	if err := e.applyPlannedEntryMoves(rs, pf.StateMoves); err != nil {
		return nil, NewApplyFailure(ApplyFailureSetup, err)
	}
	if err := pf.validateResourceSteps(rs.prior); err != nil {
		return nil, NewApplyFailure(ApplyFailureSetup, err)
	}
	if len(pf.StateMoves) > 0 {
		if _, err := e.persist(rs); err != nil {
			return nil, NewApplyFailure(ApplyFailureSetup, err)
		}
	}
	if err := e.verifyPriorPlanStepBindings(rs, pf.Steps); err != nil {
		return nil, NewApplyFailure(ApplyFailureSetup, err)
	}
	requiredPrior := collectRequiredPriorResources(rs.prior, pf.Steps)
	if _, err := e.preparePriorConfigurations(
		ctx, rs, rs.prior, rs.eval.Inputs, len(requiredPrior) > 0, requiredPrior,
	); err != nil {
		return nil, NewApplyFailure(ApplyFailureSetup, err)
	}

	// Composite scopes with settled arguments seed from the plan. A scope
	// with unresolved arguments is built when its first internal step runs,
	// after the scheduler completes its dependencies. A `@for-each`
	// composite emits one step per instance, each at a
	// `<boundary>['<key>']` address; the cache key is the instance address.
	for i := range pf.Steps {
		step := &pf.Steps[i]
		if !step.Composite || step.Decision == DecisionDestroy {
			continue
		}
		if len(step.UnresolvedInputs) > 0 {
			continue
		}
		boundary, ok := e.DAG.Nodes[declarationAddress(step.Address)]
		if !ok {
			return nil, NewApplyFailure(
				ApplyFailureSetup,
				fmt.Errorf("composite %q: not in DAG", step.Address),
			)
		}
		if e.compositeHasNodeDeps(boundary) || boundary.Composite != "" || step.Nonpersistent {
			continue
		}
		scope, err := e.newEvalScope(boundary, step.Inputs)
		if err != nil {
			return nil, NewApplyFailure(
				ApplyFailureSetup,
				diagnostic.Context(fmt.Sprintf("composite %s", step.Address), err),
			)
		}
		scope.scopeAddress = step.Address
		scope.operation = rs.operation
		scope.view = "desired"
		rs.composites[step.Address] = scope
	}

	if err := e.runApplySchedule(ctx, rs, pf); err != nil {
		return nil, NewApplyFailure(ApplyFailureExecute, err)
	}
	rs.pruneNext(pf.Steps)
	// A destroy leaves nothing to read outputs from, so reconciliation
	// and output evaluation are skipped and the snapshot ends with no
	// outputs.
	if !pf.Destroy {
		e.reconcileChangedOutputs(ctx, rs, pf)
		if err := e.evalPlanOutputs(rs); err != nil {
			return nil, NewApplyFailure(ApplyFailureFinalize, err)
		}
		rs.next.SensitiveOutputs = e.rootSensitiveOutputNames(rs.outputs)
	} else {
		rs.next.SensitiveOutputs = nil
	}
	rs.next.Outputs = rs.outputs

	rev, err := e.persist(rs)
	if err != nil {
		return nil, NewApplyFailure(ApplyFailureFinalize, err)
	}
	return &ExecResult{
		Outputs:    rs.outputs,
		Actions:    rs.eval.Actions,
		Data:       rs.eval.Data,
		WrittenRev: rev,
	}, nil
}

func (e *Executor) applyStep(
	ctx context.Context, rs *runState, step *PlanStep, start func(),
) error {
	if step.Kind != NodeResource || step.Composite || step.Decision == DecisionDestroy {
		start()
	}
	// A node's @timeout bounds how long its step may run. The deadline is
	// read from the DAG node, so an orphan destroy (whose source node is
	// gone) is never bounded. On expiry the operation sees a cancelled
	// context and returns an error, which the scheduler handles like any
	// other step failure.
	if node, ok := e.DAG.Nodes[declarationAddress(step.Address)]; ok && node.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, node.Timeout)
		defer cancel()
	}
	if step.Decision == DecisionDestroy {
		// Resources need their Delete called unless already absent; action
		// and composite entries have no external lifecycle.
		if step.Kind == NodeResource && !step.Composite {
			return e.applyDestroy(ctx, rs, step)
		}
		return e.removeRecord(rs, step)
	}
	if step.Composite {
		node, ok := e.DAG.Nodes[declarationAddress(step.Address)]
		if !ok || !node.IsComposite() {
			return fmt.Errorf("composite: node %q not in DAG", step.Address)
		}
		return e.finalizeComposite(rs, node, step.Address,
			step.SensitiveInputs, step.SensitiveOutputs)
	}
	switch step.Kind {
	case NodeAction:
		return e.applyAction(ctx, rs, step)
	case NodeResource:
		return e.applyResource(ctx, rs, step, start)
	case NodeDataSource:
		return e.applyData(ctx, rs, step)
	case NodeOutput:
		return nil
	case NodeLibraryConfig:
		return e.applyLibraryConfig(rs, step)
	default:
		return fmt.Errorf("unknown step kind %q", step.Kind)
	}
}

func (e *Executor) applyLibraryConfig(rs *runState, step *PlanStep) error {
	node, ok := e.DAG.Nodes[declarationAddress(step.Address)]
	if !ok {
		return fmt.Errorf("%s: not in the graph", step.Address)
	}
	return e.applyConfigNode(rs, step, node)
}

func (e *Executor) applyConfigNode(rs *runState, step *PlanStep, node *Node) error {
	rs.mu.Lock()
	scope, err := e.enclosingScope(rs, step.Address)
	if err != nil {
		rs.mu.Unlock()
		return diagnostic.Context(step.Address, err)
	}
	lib, ok := e.librariesFor(node)[node.Alias]
	value, err := evaluateConfiguration(node.Body, scope, lib)
	rs.mu.Unlock()
	if err != nil {
		return diagnostic.Context(step.Address, err)
	}
	if !ok || lib.Configuration == nil {
		return fmt.Errorf("%s: library %q declares no configuration",
			step.Address, node.Alias)
	}
	if err := validateConfigurationNonpersistence(step.Address, lib, value); err != nil {
		return err
	}
	raw, err := value.ordinaryMap()
	if err != nil {
		return diagnostic.Context(step.Address, err)
	}
	decoded, err := e.decodeLibraryConfig(lib, raw)
	if err != nil {
		return diagnostic.Context(step.Address, err)
	}
	rs.operation.storeInternalConfiguration(step.Address, decoded)
	rs.operation.storeInternalConfigurationInput(step.Address, value)
	return nil
}

func (e *Executor) applyAction(ctx context.Context, rs *runState, step *PlanStep) error {
	prep, err := e.prepareStep(rs, step)
	if err != nil {
		return err
	}
	if err := rejectTemporaryValue(step.Address, prep.inputValue); err != nil {
		return err
	}
	if !sameInputs(knownFields(step, step.Inputs), knownFields(step, prep.inputs)) {
		return errors.New("action inputs changed since the plan was computed")
	}
	if step.DeferredConfig == "" && !rs.importedLegacyPlan {
		configuration, err := e.configurationProjectionFor(rs, prep.node, step.Address)
		if err != nil {
			return err
		}
		if err := compareConfigurationProjections(step.Configuration, configuration); err != nil {
			return fmt.Errorf(
				"action %s configuration changed since the plan was computed; plan again\n%s",
				step.Address, err,
			)
		}
	}
	at, err := e.actionRegistration(prep.node)
	if err != nil {
		return err
	}
	var outputs map[string]any
	switch step.Decision {
	case DecisionSkip:
		outputs = step.PriorOutputs
	case DecisionRerun:
		receiver, err := newReceiverGuarded(at)
		if err != nil {
			return err
		}
		if err := e.decodeInputs(receiver, prep.inputs); err != nil {
			return err
		}
		result, err := at.Run(ctx, receiver, e.configFor(rs, prep.node, step.Address))
		if err != nil {
			return err
		}
		outputs, err = mapify(result)
		if err != nil {
			return fmt.Errorf("convert outputs: %w", err)
		}
	default:
		return fmt.Errorf("action: unexpected decision %q", step.Decision)
	}

	rs.mu.Lock()
	attrs := mergeAttrs(prep.inputs, outputs)
	if err := seedScopeValue(
		prep.parent, prep.node.Category(), prep.node.Address, prep.instKey, attrs,
	); err != nil {
		rs.mu.Unlock()
		return err
	}

	// Recompute the trigger hash with the fresh upstream state so the
	// next plan compares against an accurate hash.
	hash := step.TriggerHash
	if t, err := ComputeTrigger(prep.node, prep.inputs, prep.scope); err == nil && !t.AlwaysRerun {
		hash = t.Hash
	}

	if err := e.ensureNextScopes(rs, step.Address); err != nil {
		rs.mu.Unlock()
		return err
	}
	rs.upsertNext(&state.Entry{
		Address:          step.Address,
		Composite:        false,
		Category:         string(prep.node.Category()),
		Binding:          bindingForNode(prep.node),
		TriggerHash:      hash,
		Inputs:           prep.inputs,
		Outputs:          outputs,
		SensitiveInputs:  step.SensitiveInputs,
		SensitiveOutputs: step.SensitiveOutputs,
		DependsOn:        rs.dependsOn[step.Address],
	})
	if step.Decision == DecisionRerun {
		ver := rs.markNextDirty()
		rs.mu.Unlock()
		_, err := e.persistVersion(rs, ver)
		return diagnostic.Context("action completed but state write failed", err)
	}
	rs.mu.Unlock()
	return nil
}

func (e *Executor) applyResource(
	ctx context.Context, rs *runState, step *PlanStep, start func(),
) error {
	prep, err := e.prepareStep(rs, step)
	if err != nil {
		return err
	}
	if step.DeferredConfig != "" && !sameBinding(step.Binding, bindingForNode(prep.node)) {
		return fmt.Errorf("resource binding differs from the plan; plan again")
	}
	if err := rejectTemporaryValue(step.Address, prep.inputValue); err != nil {
		return err
	}
	rt, err := e.resourceRegistration(prep.node)
	if err != nil {
		return err
	}
	receiver, err := newReceiverGuarded(rt)
	if err != nil {
		return err
	}
	if err := e.decodeInputs(receiver, prep.inputs); err != nil {
		return err
	}
	// The plan diffed these inputs and showed the result; apply holds
	// the live evaluation to them. A concrete field that re-evaluates
	// differently means the decision was computed from a premise that
	// no longer holds, and the answer is a fresh plan.
	planned := knownFields(step, step.Inputs)
	applied := knownFields(step, prep.inputs)
	if !sameInputs(planned, applied) {
		return fmt.Errorf(
			"resource %s inputs changed since the plan was computed; plan again\n%s",
			step.Address, diffFields(planned, applied, step.SensitiveInputs))
	}
	cfg := e.configFor(rs, prep.node, step.Address)
	configuration, err := e.configurationProjectionFor(rs, prep.node, step.Address)
	if err != nil {
		return err
	}
	if step.DeferredConfig == "" {
		if err := compareConfigurationProjections(step.Configuration, configuration); err != nil {
			return fmt.Errorf(
				"resource %s configuration changed since the plan was computed; plan again\n%s",
				step.Address, err,
			)
		}
	}
	priorConfig, err := step.PriorConfiguration.PublicMap()
	if err != nil {
		return err
	}
	if step.Decision != DecisionCreate {
		missing := false
		if step.DeferredConfig != "" {
			missing, err = e.readDeferredResource(ctx, rs, step, rt, prep.node.Alias, cfg,
				resourcePrior{
					Inputs:        step.PriorInputs,
					Outputs:       step.PriorOutputs,
					Configuration: priorConfig,
				})
			if err != nil {
				return diagnostic.Context("deferred read", err)
			}
		}
		decision := DecisionCreate
		var reasons []string
		if !missing {
			decision, reasons, err = e.reclassifyResourceApply(rt, receiver, step, cfg)
			if err != nil {
				return err
			}
		}
		if !resourceDecisionAllowed(step, decision, reasons) {
			return fmt.Errorf(
				"resource %s decision changed since the plan was computed; plan again",
				step.Address,
			)
		}
		step.Decision = decision
		step.ReplacementReasons = reasons
	}
	start()
	switch step.Decision {
	case DecisionCreate, DecisionUpdate, DecisionReplace:
		if err := rt.ValidateInputs(ctx, receiver, cfg); err != nil {
			return err
		}
	}
	var outputs map[string]any
	switch step.Decision {
	case DecisionCreate:
		result, err := rt.Create(ctx, receiver, cfg)
		if err != nil {
			return err
		}
		outputs, err = mapify(result)
		if err != nil {
			return fmt.Errorf("convert outputs: %w", err)
		}
		if err := e.verifyStableID(rt, prep.inputs, outputs, nil); err != nil {
			return diagnostic.Context("create", err)
		}
	case DecisionNoOp:
		outputs = step.ObservedOutputs
		if outputs == nil {
			outputs = step.PriorOutputs
		}
	case DecisionUpdate:
		prior, err := e.resolveResourcePrior(resourcePrior{
			Inputs:        step.PriorInputs,
			Outputs:       step.PriorOutputs,
			Observed:      step.ObservedOutputs,
			Configuration: priorConfig,
		})
		if err != nil {
			return diagnostic.Context("update", err)
		}
		result, err := rt.Update(ctx, receiver, cfg, prior)
		if err != nil {
			return err
		}
		outputs, err = mapify(result)
		if err != nil {
			return fmt.Errorf("convert outputs: %w", err)
		}
		expected, err := rt.StableID(prior.Inputs, prior.Outputs)
		if err != nil {
			return diagnostic.Context("update: stable ID", err)
		}
		if err := e.verifyStableID(rt, prep.inputs, outputs, expected); err != nil {
			return diagnostic.Context("update", err)
		}
	case DecisionReplace:
		deleteRT := rt
		deleteCfg := cfg
		deleteAlias := prep.node.Alias
		if step.PriorBinding != nil && !sameBinding(step.PriorBinding, bindingForNode(prep.node)) {
			priorRT, priorAlias, err := e.resourceRegistrationForBinding(rs,
				step.Address, step.PriorBinding,
			)
			if err != nil {
				return err
			}
			priorCfg, err := e.priorBindingConfiguration(rs, step, priorAlias)
			if err != nil {
				return err
			}
			deleteRT = priorRT
			deleteCfg = priorCfg
			deleteAlias = priorAlias
		}
		deleteReceiver, err := newReceiverGuarded(deleteRT)
		if err != nil {
			return diagnostic.Context("replace: construct prior", err)
		}
		if err := e.decodeInputs(deleteReceiver, step.PriorInputs); err != nil {
			return diagnostic.Context("replace: decode prior", err)
		}
		prior := resourcePrior{
			Inputs:        step.PriorInputs,
			Outputs:       step.PriorOutputs,
			Configuration: priorConfig,
		}
		observed, readErr := e.readObserved(
			ctx,
			deleteRT,
			deleteAlias,
			deleteCfg,
			prior,
		)
		if readErr != nil && !errors.Is(readErr, ErrNotFound) {
			return diagnostic.Context("replace: read prior", readErr)
		}
		if readErr == nil {
			expected, err := e.stableIDForObservation(
				deleteRT,
				step.PriorInputs,
				step.PriorOutputs,
				observed,
			)
			if err != nil {
				return diagnostic.Context("replace", err)
			}
			if step.ExpectedStableID != nil && expected != nil &&
				*step.ExpectedStableID != *expected {
				return fmt.Errorf(
					"replace: stable ID changed from %q to %q",
					*step.ExpectedStableID,
					*expected,
				)
			}
			prior.Observed = observed
			resolvedPrior, err := e.resolveResourcePrior(prior)
			if err != nil {
				return diagnostic.Context("replace", err)
			}
			if err := deleteRT.Delete(
				ctx,
				deleteReceiver,
				deleteCfg,
				resolvedPrior,
			); err != nil {
				return diagnostic.Context("replace: delete prior", err)
			}
		}
		rs.mu.Lock()
		rs.removeNext(step.Address)
		pruneUnusedScopes(rs.next)
		ver := rs.markNextDirty()
		rs.mu.Unlock()
		if _, persistErr := e.persistVersion(rs, ver); persistErr != nil {
			return diagnostic.Context(
				"replace: prior removal completed but state write failed", persistErr,
			)
		}
		result, err := rt.Create(ctx, receiver, cfg)
		if err != nil {
			return diagnostic.Context("replace: create", err)
		}
		outputs, err = mapify(result)
		if err != nil {
			return fmt.Errorf("convert outputs: %w", err)
		}
		if err := e.verifyStableID(rt, prep.inputs, outputs, nil); err != nil {
			return diagnostic.Context("replace: create", err)
		}
	default:
		return fmt.Errorf("resource: unexpected decision %q", step.Decision)
	}
	rs.mu.Lock()
	attrs := mergeAttrs(prep.inputs, outputs)
	if err := seedScopeValue(
		prep.parent, prep.node.Category(), prep.node.Address, prep.instKey, attrs,
	); err != nil {
		rs.mu.Unlock()
		return err
	}
	if err := e.ensureNextScopes(rs, step.Address); err != nil {
		rs.mu.Unlock()
		return err
	}
	rs.upsertNext(&state.Entry{
		Address:          step.Address,
		Composite:        false,
		Category:         string(prep.node.Category()),
		Binding:          bindingForNode(prep.node),
		SchemaVersion:    rt.SchemaVersion(),
		Inputs:           prep.inputs,
		Outputs:          outputs,
		Configuration:    configuration,
		SensitiveInputs:  step.SensitiveInputs,
		SensitiveOutputs: step.SensitiveOutputs,
		DependsOn:        rs.dependsOn[step.Address],
	})
	switch step.Decision {
	case DecisionCreate, DecisionUpdate, DecisionReplace:
		ver := rs.markNextDirty()
		rs.mu.Unlock()
		_, err := e.persistVersion(rs, ver)
		if err != nil {
			return diagnostic.Context(string(step.Decision)+" completed but state write failed", err)
		}
		return nil
	}
	rs.mu.Unlock()
	return nil
}

func (e *Executor) readDeferredResource(
	ctx context.Context, rs *runState, step *PlanStep, rt ResourceRegistration, alias string,
	cfg any, prior resourcePrior,
) (bool, error) {
	pr := pendingRead{step: step, readRT: rt, alias: alias, readConfig: cfg, prior: prior}
	binding := step.PriorBinding
	if binding != nil && !sameBinding(binding, step.Binding) {
		if sameResourceImplementationKind(binding, step.Binding) {
			pr.fallbackBinding = binding
			step.PriorBinding = nil
		} else {
			var err error
			pr.readRT, pr.alias, err = e.resourceRegistrationForBinding(rs, step.Address, binding)
			if err != nil {
				return false, err
			}
			pr.readConfig, err = e.priorBindingConfiguration(rs, step, pr.alias)
			if err != nil {
				return false, err
			}
		}
	}
	observed, err := e.readResourceTarget(ctx, rs, &pr)
	if errors.Is(err, ErrNotFound) {
		return true, nil
	}
	if err != nil {
		if pr.fallbackBinding != nil && step.PriorBinding != nil {
			return false, diagnostic.Context("prior binding", err)
		}
		return false, err
	}
	expected, err := e.stableIDForObservation(pr.readRT, prior.Inputs, prior.Outputs, observed)
	if err != nil {
		return false, err
	}
	step.ExpectedStableID = expected
	step.ObservedOutputs = observed
	return false, nil
}

func resourceDecisionAllowed(step *PlanStep, decision Decision, reasons []string) bool {
	if len(step.AllowedDecisions) == 0 {
		return decision == step.Decision && slices.Equal(reasons, step.ReplacementReasons)
	}
	if !slices.Contains(step.AllowedDecisions, decision) {
		return false
	}
	if decision == DecisionCreate && step.DeferredConfig != "" {
		return true
	}
	for _, reason := range step.ReplacementReasons {
		if !slices.Contains(reasons, reason) {
			return false
		}
	}
	for _, reason := range reasons {
		if !slices.Contains(step.ReplacementReasons, reason) &&
			!slices.Contains(step.PendingReplacementReasons, reason) {
			return false
		}
	}
	return true
}

func (e *Executor) reclassifyResourceApply(
	rt ResourceRegistration,
	receiver any,
	step *PlanStep,
	cfg any,
) (Decision, []string, error) {
	bindingChanged := step.PriorBinding != nil && !sameBinding(step.PriorBinding, step.Binding)
	if bindingChanged && (step.DeferredConfig == "" ||
		!sameResourceImplementationKind(step.PriorBinding, step.Binding)) {
		return DecisionReplace, []string{"binding"}, nil
	}
	priorConfig, err := step.PriorConfiguration.PublicMap()
	if err != nil {
		return "", nil, err
	}
	prior, err := e.resolveResourcePrior(resourcePrior{
		Inputs:        step.PriorInputs,
		Outputs:       step.PriorOutputs,
		Observed:      step.ObservedOutputs,
		Configuration: priorConfig,
	})
	if err != nil {
		return "", nil, err
	}
	inputsSame, err := rt.InputsEqual(receiver, prior.Inputs)
	if err != nil {
		return "", nil, err
	}
	reasons, err := rt.ReplacementReasons(receiver, cfg, prior)
	if err != nil {
		return "", nil, err
	}
	if bindingChanged {
		reasons = append(reasons, "binding")
	}
	slices.Sort(reasons)
	reasons = slices.Compact(reasons)

	switch {
	case len(reasons) > 0:
		return DecisionReplace, reasons, nil
	case !inputsSame || step.Drift():
		return DecisionUpdate, nil, nil
	default:
		return DecisionNoOp, nil, nil
	}
}

// instanceScope returns the scope a step body should be evaluated
// against. For a non-for-each step it returns parent unchanged. For a
// for-each instance it evaluates the iterable (shared across the
// node's instances via rs), looks up the bound value for instKey, and
// returns a child scope with `@each.key` and `@each.value` set.
func instanceScope(
	rs *runState, node *Node, parent *EvalContext, address, instKey string,
) (*EvalContext, error) {
	if node.ForEach == nil {
		return parent, nil
	}
	instances, err := forEachInstancesFor(rs, address, node.ForEach, parent)
	if err != nil {
		return nil, err
	}
	value, ok := instances[instKey]
	if !ok {
		return nil, fmt.Errorf("@for-each instance %q no longer in iterable", instKey)
	}
	return childScopeWithEach(parent, instKey, value), nil
}

func (e *Executor) verifyPriorPlanStepBindings(rs *runState, steps []PlanStep) error {
	for i := range steps {
		step := &steps[i]
		if step.Composite || step.Kind != NodeResource {
			continue
		}
		switch step.Decision {
		case DecisionDestroy:
			if _, _, err := e.resourceRegistrationForBinding(
				rs, step.Address, stepBinding(step),
			); err != nil {
				return diagnostic.Context(step.Address, err)
			}
		case DecisionReplace:
			if step.PriorBinding != nil && !sameBinding(step.PriorBinding, step.Binding) &&
				!sameResourceImplementationKind(step.PriorBinding, step.Binding) {
				if _, _, err := e.resourceRegistrationForBinding(
					rs, step.Address, step.PriorBinding,
				); err != nil {
					return diagnostic.Context(step.Address, err)
				}
			}
		}
	}
	return nil
}

// applyDestroy deletes a resource and removes it from state. The binding
// identifies the library, so this works whether the resource was
// orphaned (removed from source) or is part of a full teardown.
func (e *Executor) applyDestroy(ctx context.Context, rs *runState, step *PlanStep) error {
	binding := stepBinding(step)
	if binding == nil {
		return fmt.Errorf("destroy: missing binding for %q", step.Address)
	}
	rt, alias, err := e.resourceRegistrationForBinding(rs, step.Address, binding)
	if err != nil {
		return err
	}
	cfg, projection, err := e.priorTargetConfiguration(rs, step.Address, alias)
	if err != nil {
		return err
	}
	if err := compareConfigurationProjections(step.Configuration, projection); err != nil {
		return fmt.Errorf("destroy configuration changed since the plan was computed; plan again\n%w",
			err)
	}
	if step.AlreadyGone {
		return e.removeRecord(rs, step)
	}
	receiver, err := newReceiverGuarded(rt)
	if err != nil {
		return err
	}
	if err := e.decodeInputs(receiver, step.Inputs); err != nil {
		return err
	}
	priorConfig, err := step.PriorConfiguration.PublicMap()
	if err != nil {
		return err
	}
	prior := resourcePrior{
		Inputs:        step.PriorInputs,
		Outputs:       step.PriorOutputs,
		Configuration: priorConfig,
	}
	observed, readErr := e.readObserved(
		ctx,
		rt,
		alias,
		cfg,
		prior,
	)
	if readErr != nil && !errors.Is(readErr, ErrNotFound) {
		return diagnostic.Context("destroy: read prior", readErr)
	}
	if readErr == nil {
		expected, err := e.stableIDForObservation(
			rt,
			step.PriorInputs,
			step.PriorOutputs,
			observed,
		)
		if err != nil {
			return diagnostic.Context("destroy", err)
		}
		if step.ExpectedStableID != nil && expected != nil &&
			*step.ExpectedStableID != *expected {
			return fmt.Errorf(
				"destroy: stable ID changed from %q to %q",
				*step.ExpectedStableID,
				*expected,
			)
		}
		prior.Observed = observed
		resolvedPrior, err := e.resolveResourcePrior(prior)
		if err != nil {
			return diagnostic.Context("destroy", err)
		}
		if err := rt.Delete(ctx, receiver, cfg, resolvedPrior); err != nil {
			return err
		}
	}
	rs.mu.Lock()
	rs.removeNext(step.Address)
	pruneUnusedScopes(rs.next)
	ver := rs.markNextDirty()
	rs.mu.Unlock()
	_, err = e.persistVersion(rs, ver)
	return diagnostic.Context("destroy completed but state write failed", err)
}

// removeRecord drops a state entry that has no external lifecycle - an
// action entry, a composite library-call entry, or a resource the
// plan already found absent - during a destroy. There is nothing to
// delete; the entry is simply removed and the new snapshot written.
func (e *Executor) removeRecord(rs *runState, step *PlanStep) error {
	rs.mu.Lock()
	rs.removeNext(step.Address)
	pruneUnusedScopes(rs.next)
	ver := rs.markNextDirty()
	rs.mu.Unlock()
	_, err := e.persistVersion(rs, ver)
	return err
}

// stepPrep is the slice of per-step state that prepareStep evaluates
// under the run state's mutex. Each field is detached from any locked
// map: callers may pass inputs to a CRUD method without holding the
// lock, and may use parent / scope to write outputs back after retaking
// the lock.
type stepPrep struct {
	node       *Node
	parent     *EvalContext
	scope      *EvalContext
	instKey    string
	inputValue *evaluatedValue
	inputs     map[string]any
}

// prepareStep takes rs.mu, resolves the step's DAG node and its scope,
// evaluates the body against that scope, and releases the lock. The
// returned stepPrep gives the caller everything needed to run CRUD
// without holding the lock; the caller retakes rs.mu before writing
// outputs back into scope.
func (e *Executor) prepareStep(rs *runState, step *PlanStep) (*stepPrep, error) {
	rs.mu.Lock()
	tmpl, instKey := splitInstanceAddress(step.Address)
	node, parent, err := e.nodeAndScope(rs, tmpl)
	if err != nil {
		rs.mu.Unlock()
		return nil, err
	}
	scope, err := instanceScope(rs, node, parent, tmpl, instKey)
	if err != nil {
		rs.mu.Unlock()
		return nil, err
	}
	inputValue, err := evaluateBody(node.Body, scope)
	rs.mu.Unlock()
	if err != nil {
		return nil, err
	}
	inputs, err := inputValue.ordinaryMap()
	if err != nil {
		return nil, err
	}
	if err := e.prepareDesiredInputs(rs, node, inputs, nil); err != nil {
		return nil, err
	}
	if err := errors.Join(e.checkStepConstraints(rs, step, inputs)...); err != nil {
		return nil, err
	}
	return &stepPrep{
		node:       node,
		parent:     parent,
		scope:      scope,
		instKey:    instKey,
		inputValue: inputValue,
		inputs:     inputs,
	}, nil
}

// nodeAndScope resolves a per-instance step address to its DAG
// template node and the scope its body should be evaluated against.
// Any `['key']` segments in addr are stripped to find the node;
// segments before the last `/` survive into the parent address so
// composite-internal nodes pick the right per-instance scope.
func (e *Executor) nodeAndScope(rs *runState, addr string) (*Node, *EvalContext, error) {
	node, ok := e.DAG.Nodes[declarationAddress(addr)]
	if !ok {
		return nil, nil, fmt.Errorf("address %q not in DAG", addr)
	}
	scope, err := e.enclosingScope(rs, addr)
	if err != nil {
		return nil, nil, err
	}
	return node, scope, nil
}

func (e *Executor) applyData(ctx context.Context, rs *runState, step *PlanStep) error {
	prep, err := e.prepareStep(rs, step)
	if err != nil {
		return err
	}
	nonpersistent := isNonpersistentDataNode(e.DAG, prep.node)
	if !nonpersistent {
		if err := rejectTemporaryValue(step.Address, prep.inputValue); err != nil {
			return err
		}
	}
	if step.DeferredConfig == "" && !rs.importedLegacyPlan {
		configuration, err := e.configurationProjectionFor(rs, prep.node, step.Address)
		if err != nil {
			return err
		}
		if err := compareConfigurationProjections(step.Configuration, configuration); err != nil {
			return fmt.Errorf(
				"data source %s configuration changed since the plan was computed; plan again\n%s",
				step.Address, err,
			)
		}
	}
	dt, err := e.dataRegistration(prep.node)
	if err != nil {
		return err
	}
	receiver, err := newReceiverGuarded(dt)
	if err != nil {
		return err
	}
	if err := e.decodeInputs(receiver, prep.inputs); err != nil {
		return err
	}
	cfgVal := e.configFor(rs, prep.node, step.Address)
	gen := lookupGeneration(rs.mutatedUpstreams, e.DAG.Edges[prep.node.Address])
	outVal, err := rs.operation.readData(
		ctx, prep.node, step.Address, gen, dt, receiver, cfgVal,
	)
	if err != nil {
		return err
	}
	if nonpersistent {
		origin := lookupOrigin{
			address: step.Address, binding: bindingLabel(prep.node), generation: gen,
		}
		attrs := mergeEvaluatedAttrs(prep.inputValue, outVal).withOrigins(origin)
		rs.mu.Lock()
		defer rs.mu.Unlock()
		return seedScopeValue(prep.parent, prep.node.Category(), prep.node.Address, prep.instKey, attrs)
	}
	outputs, err := outVal.ordinaryMap()
	if err != nil {
		return err
	}
	// The plan read this data source and showed those values; apply
	// holds the world to them. A value that moved in between means the
	// plan's premises no longer hold, so the answer is a fresh plan,
	// not a quiet apply of something never shown.
	if step.ObservedOutputs != nil && !sameInputs(step.ObservedOutputs, outputs) {
		return fmt.Errorf("data source %s changed since the plan was computed; plan again\n%s",
			step.Address,
			diffFields(step.ObservedOutputs, outputs, step.SensitiveOutputs))
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	attrs := mergeAttrs(prep.inputs, outputs)
	if err := seedScopeValue(
		prep.parent, prep.node.Category(), prep.node.Address, prep.instKey, attrs,
	); err != nil {
		return err
	}
	if err := e.ensureNextScopes(rs, step.Address); err != nil {
		return err
	}
	rs.upsertNext(&state.Entry{
		Address:          step.Address,
		Composite:        false,
		Category:         string(prep.node.Category()),
		Binding:          bindingForNode(prep.node),
		Inputs:           prep.inputs,
		Outputs:          outputs,
		SensitiveInputs:  step.SensitiveInputs,
		SensitiveOutputs: step.SensitiveOutputs,
		DependsOn:        rs.dependsOn[step.Address],
	})
	return nil
}

// diffFields renders the fields whose value differs between two maps,
// one per line as `name: planned -> applied`, with sensitive fields
// masked and long values shortened. Field names are sorted so the
// report reads stably.
func diffFields(planned, applied map[string]any, sensitive []string) string {
	names := map[string]bool{}
	for k := range planned {
		names[k] = true
	}
	for k := range applied {
		names[k] = true
	}
	masked := map[string]bool{}
	for _, k := range sensitive {
		masked[k] = true
	}
	var lines []string
	for _, k := range slices.Sorted(maps.Keys(names)) {
		if sameValue(planned[k], applied[k]) {
			continue
		}
		if masked[k] {
			lines = append(lines, fmt.Sprintf("  %s: (sensitive)", k))
			continue
		}
		lines = append(lines, fmt.Sprintf("  %s: %s -> %s",
			k, shortValue(planned[k]), shortValue(applied[k])))
	}
	return strings.Join(lines, "\n")
}

func shortValue(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	const max = 120
	if len(b) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(b[cut]) {
			cut--
		}
		return string(b[:cut]) + "..."
	}
	return string(b)
}

// evalPlanOutputs evaluates each output node from the source against the
// runtime context built up while applying the plan.
func (e *Executor) evalPlanOutputs(rs *runState) error {
	for _, addr := range slices.Sorted(maps.Keys(e.DAG.Nodes)) {
		n := e.DAG.Nodes[addr]
		if n.Category() != NodeOutput {
			continue
		}
		evalVal, err := evaluate(n.Body, rs.eval)
		if err != nil {
			return diagnostic.Context(n.Address, err)
		}
		if err := rejectTemporaryValue(n.Address, evalVal); err != nil {
			return err
		}
		val, err := evalVal.ordinary()
		if err != nil {
			return diagnostic.Context(n.Address, err)
		}
		rs.outputs[n.Name] = val
	}
	return nil
}

func (e *Executor) rootSensitiveOutputNames(outputs map[string]any) []string {
	if len(outputs) == 0 || e.SyntaxSource == nil {
		return nil
	}
	sensitive := RootSensitiveOutputs(*e.SyntaxSource, e.Libraries, e.DAG)
	var names []string
	for name := range outputs {
		if sensitive[name] {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
