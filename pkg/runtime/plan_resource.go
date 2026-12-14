package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// pendingRead holds a resource Read deferred during Plan's serial walk.
// runPendingReads fans them out across workers; finalizePendingReads then
// sets each step's Decision and ObservedOutputs from the result.
type pendingRead struct {
	step            *PlanStep
	readRT          ResourceRegistration
	classifyRT      ResourceRegistration
	receiver        any
	alias           string
	readConfig      any
	desiredCfg      any
	prior           resourcePrior
	inputsSame      bool
	observed        map[string]any
	err             error
	fallbackBinding *state.Binding
}

// planOneResource plans a single resource instance against the given
// scope and state address. When the resource has prior state, the Read
// is deferred onto rs.pendingReads for parallel execution.
func (e *Executor) planOneResource(
	rs *runState, n *Node, rt ResourceRegistration,
	scope *EvalContext, addr string,
) (*PlanStep, error) {
	prior, err := priorEntryForPlan(rs, addr, n)
	if err != nil {
		return nil, err
	}
	bodyVal, err := evaluateBody(n.Body, scope)
	if err != nil {
		return nil, err
	}
	if err := rejectTemporaryValue(addr, bodyVal); err != nil {
		return nil, err
	}
	display, unresolved, err := publicDisplayMap(bodyVal)
	if err != nil {
		return nil, err
	}
	if err := e.prepareDesiredInputs(rs, n, display, unresolved); err != nil {
		return nil, err
	}
	step := &PlanStep{
		Address:          addr,
		Kind:             n.Category(),
		Binding:          bindingForNode(n),
		Inputs:           display,
		UnresolvedInputs: unresolved,
	}
	if config, pending := e.pendingInternalConfig(rs, n, addr); pending {
		step.DeferredConfig = config
	} else {
		configuration, err := e.configurationProjectionFor(rs, n, addr)
		if err != nil {
			return nil, err
		}
		step.Configuration = configuration
	}
	if prior == nil {
		step.Decision = DecisionCreate
		return step, nil
	}
	step.PriorConfiguration = prior.Configuration.Clone()
	priorConfig, err := prior.Configuration.PublicMap()
	if err != nil {
		return nil, err
	}
	inputs := withoutPending(display, unresolved)
	priorBinding := bindingFromEntry(prior)
	bindingChanged := !sameBinding(priorBinding, step.Binding)
	implementationChanged := bindingChanged &&
		!sameResourceImplementationKind(priorBinding, step.Binding)
	priorRT := rt
	priorAlias := n.Alias
	if implementationChanged {
		priorRT, priorAlias, err = e.resourceRegistrationForBinding(rs, addr, priorBinding)
		if err != nil {
			return nil, err
		}
		step.PriorBinding = priorBinding
	}
	migrated, err := migrateEntry(priorRT, priorAlias, prior.SchemaVersion,
		MigrationState{Inputs: prior.Inputs, Outputs: prior.Outputs})
	if err != nil {
		return nil, err
	}
	// Copy before applying defaults so the prior snapshot map is not mutated.
	priorInputs := cloneMap(migrated.Inputs)
	if priorInputs == nil {
		priorInputs = map[string]any{}
	}
	if !implementationChanged {
		if err := e.applyInputDefaults(rs, n, priorInputs, nil); err != nil {
			return nil, err
		}
	}
	// Older snapshots omit empty output objects. The entry itself
	// establishes that the resource had an observation.
	if migrated.Outputs == nil {
		migrated.Outputs = map[string]any{}
	}
	step.PriorOutputs = migrated.Outputs
	step.PriorInputs = priorInputs
	probe, err := newReceiverGuarded(rt)
	if err != nil {
		return nil, err
	}
	if err := e.decodeInputs(probe, inputs); err != nil {
		return nil, err
	}
	inputsSame := false
	if implementationChanged {
		step.ReplacementReasons = []string{"binding"}
	} else {
		inputsSame, err = e.sameResourceInputs(rt, probe, priorInputs, unresolved)
		if err != nil {
			return nil, err
		}
	}
	configAddr, configPending := e.pendingInternalConfig(rs, n, addr)
	if !implementationChanged {
		step.PendingReplacementReasons = rt.PendingReplacementReasons(unresolved, configPending)
	}
	if configPending && !implementationChanged {
		resolvedPrior, err := e.resolveResourcePrior(resourcePrior{
			Inputs:        priorInputs,
			Outputs:       migrated.Outputs,
			Observed:      migrated.Outputs,
			Configuration: priorConfig,
		})
		if err != nil {
			return nil, err
		}
		reasons, err := rt.KnownReplacementReasons(
			probe,
			e.configFor(rs, n, addr),
			resolvedPrior,
			unresolved,
			true,
		)
		if err != nil {
			return nil, err
		}
		step.ReplacementReasons = append(step.ReplacementReasons, reasons...)
	}
	slices.Sort(step.ReplacementReasons)
	step.ReplacementReasons = slices.Compact(step.ReplacementReasons)
	step.mayChangeOutputs = implementationChanged || !inputsSame || len(unresolved) > 0
	step.regeneratesOutputs = len(step.ReplacementReasons) > 0 ||
		len(step.PendingReplacementReasons) > 0
	readConfig := e.configFor(rs, n, addr)
	if implementationChanged || bindingChanged && configPending {
		readConfig, err = e.priorBindingConfiguration(rs, step, priorBinding.Alias)
		if err != nil {
			if _, prepErr := e.preparePriorConfigurations(
				rs.operation.ctx, rs, rs.prior, e.Inputs, true, []*state.Entry{prior},
			); prepErr != nil {
				return nil, prepErr
			}
			readConfig, err = e.priorBindingConfiguration(rs, step, priorBinding.Alias)
			if err != nil {
				return nil, err
			}
		}
	}
	if configPending {
		if bindingChanged && !implementationChanged {
			step.PriorBinding = priorBinding
			step.PendingReplacementReasons = append(step.PendingReplacementReasons, "binding")
			slices.Sort(step.PendingReplacementReasons)
		}
		step.DeferredConfig = configAddr
		setResourceDecision(step, inputsSame)
		return step, nil
	}
	if rs.pendingReadDecls == nil {
		rs.pendingReadDecls = map[string]bool{}
	}
	rs.pendingReadDecls[declarationAddress(step.Address)] = true
	rs.pendingReads = append(rs.pendingReads, &pendingRead{
		step:       step,
		readRT:     priorRT,
		classifyRT: rt,
		receiver:   probe,
		alias:      priorAlias,
		readConfig: readConfig,
		desiredCfg: e.configFor(rs, n, addr),
		prior: resourcePrior{
			Inputs:        priorInputs,
			Outputs:       migrated.Outputs,
			Configuration: priorConfig,
		},
		inputsSame:      inputsSame,
		fallbackBinding: fallbackBinding(bindingChanged, implementationChanged, priorBinding),
	})
	return step, nil
}

func fallbackBinding(
	bindingChanged, implementationChanged bool,
	prior *state.Binding,
) *state.Binding {
	if !bindingChanged || implementationChanged {
		return nil
	}
	return cloneBinding(prior)
}

func (e *Executor) readResourceTarget(
	ctx context.Context, rs *runState, pr *pendingRead,
) (map[string]any, error) {
	observed, err := e.readObserved(ctx, pr.readRT, pr.alias, pr.readConfig, pr.prior)
	if !errors.Is(err, ErrNotFound) || pr.fallbackBinding == nil {
		return observed, err
	}
	pr.step.PriorBinding = cloneBinding(pr.fallbackBinding)
	rt, alias, err := e.resourceRegistrationForBinding(rs, pr.step.Address, pr.fallbackBinding)
	if err != nil {
		return nil, priorBindingUnavailableError(pr.fallbackBinding, err)
	}
	config, err := e.priorBindingConfiguration(rs, pr.step, alias)
	if err != nil {
		return nil, err
	}
	pr.readRT = rt
	return e.readObserved(ctx, rt, alias, config, pr.prior)
}

func (e *Executor) priorBindingConfiguration(
	rs *runState, step *PlanStep, alias string,
) (any, error) {
	config, projection, err := e.priorTargetConfiguration(rs, step.Address, alias)
	if err != nil {
		return nil, err
	}
	if !rs.applying {
		step.PriorTargetConfiguration = projection
	} else if err := compareConfigurationProjections(
		step.PriorTargetConfiguration, projection,
	); err != nil {
		return nil, fmt.Errorf("configuration for %s changed; plan again\n%w", alias, err)
	}
	return config, nil
}

func (e *Executor) runPendingReads(ctx context.Context, rs *runState) error {
	if len(rs.pendingReads) == 0 {
		return nil
	}
	jobs := make([]boundedReadJob[*pendingRead], len(rs.pendingReads))
	for i, pr := range rs.pendingReads {
		lock, timeout := e.nodeLimits(pr.step.Address)
		jobs[i] = boundedReadJob[*pendingRead]{item: pr, lock: lock, timeout: timeout}
	}
	runBoundedReads(
		ctx,
		e.effectiveParallelism(),
		jobs,
		func(callCtx context.Context, _ int, pr *pendingRead) {
			start := time.Now()
			e.emitPlanEvent(PlanEvent{
				Address: pr.step.Address,
				Kind:    NodeResource,
				Op:      PlanOpRefresh,
				Stage:   StageStart,
				Time:    start,
			})
			pr.observed, pr.err = guard(
				"reading this resource",
				true,
				func() (map[string]any, error) {
					return e.readResourceTarget(callCtx, rs, pr)
				},
			)
			stage := StageDone
			var evErr error
			if pr.err != nil && !errors.Is(pr.err, ErrNotFound) {
				stage = StageFail
				evErr = pr.err
			}
			e.emitPlanEvent(PlanEvent{
				Address: pr.step.Address,
				Kind:    NodeResource,
				Op:      PlanOpRefresh,
				Stage:   stage,
				Elapsed: time.Since(start),
				Err:     evErr,
			})
		},
		func(_ int, pr *pendingRead, err error) {
			pr.err = err
		},
	)
	return nil
}

func priorBindingUnavailableError(binding *state.Binding, err error) error {
	return diagnostic.Context(fmt.Sprintf(
		"prior binding %s is needed after current binding read returned not found; "+
			"restore the import alias and library config or edit state manually",
		priorBindingLabel(binding),
	), err)
}

func priorBindingLabel(binding *state.Binding) string {
	if binding == nil {
		return "metadata"
	}
	parts := make([]string, 0, 3)
	if binding.Alias != "" {
		parts = append(parts, "import alias "+binding.Alias)
	}
	if binding.LibraryPath != "" {
		parts = append(parts, "library path "+binding.LibraryPath)
	}
	if binding.Export != "" {
		parts = append(parts, "kind "+binding.Export)
	}
	if len(parts) == 0 {
		return "metadata"
	}
	return strings.Join(parts, ", ")
}

func (e *Executor) pendingReadBlocksNode(rs *runState, node *Node) bool {
	if len(rs.pendingReadDecls) == 0 || node == nil {
		return false
	}
	for _, dependency := range e.DAG.Edges[node.Address] {
		if rs.pendingReadDecls[declarationAddress(dependency)] {
			return true
		}
	}
	return false
}

func (e *Executor) finishPendingReads(ctx context.Context, rs *runState) error {
	if len(rs.pendingReads) == 0 {
		return nil
	}
	reads := rs.pendingReads
	if err := e.runPendingReads(ctx, rs); err != nil {
		return err
	}
	if err := e.finalizePendingReads(rs); err != nil {
		return err
	}
	for _, read := range reads {
		rs.indexStepChanges(read.step)
		if err := e.seedStepAttrs(rs, read.step); err != nil {
			return diagnostic.Context(read.step.Address, err)
		}
	}
	rs.pendingReads = nil
	rs.pendingReadDecls = nil
	return nil
}

func (e *Executor) finalizePendingReads(rs *runState) error {
	for _, pr := range rs.pendingReads {
		if err := e.finalizeResourceRead(pr); err != nil {
			return diagnostic.Context(pr.step.Address, err)
		}
	}
	return nil
}

func (e *Executor) finalizeResourceRead(pr *pendingRead) error {
	if errors.Is(pr.err, ErrNotFound) {
		pr.step.PriorBinding = nil
		pr.step.PriorTargetConfiguration = nil
		pr.step.Decision = DecisionCreate
		pr.step.ReplacementReasons = nil
		pr.step.PendingReplacementReasons = nil
		pr.step.AllowedDecisions = nil
		pr.step.regeneratesOutputs = true
		pr.step.mayChangeOutputs = true
		return nil
	}
	if pr.err != nil {
		if pr.fallbackBinding != nil && pr.step.PriorBinding != nil {
			return diagnostic.Context("prior read", pr.err)
		}
		return diagnostic.Context("read", pr.err)
	}
	pr.step.ObservedOutputs = pr.observed
	expected, err := e.stableIDForObservation(
		pr.readRT,
		pr.prior.Inputs,
		pr.prior.Outputs,
		pr.observed,
	)
	if err != nil {
		return err
	}
	if pr.step.PriorBinding == nil {
		resolvedPrior, err := e.resolveResourcePrior(resourcePrior{
			Inputs:        pr.prior.Inputs,
			Outputs:       pr.prior.Outputs,
			Observed:      pr.observed,
			Configuration: pr.prior.Configuration,
		})
		if err != nil {
			return err
		}
		reasons, err := pr.classifyRT.KnownReplacementReasons(
			pr.receiver,
			pr.desiredCfg,
			resolvedPrior,
			pr.step.UnresolvedInputs,
			false,
		)
		if err != nil {
			return err
		}
		pr.step.ReplacementReasons = append(pr.step.ReplacementReasons, reasons...)
		slices.Sort(pr.step.ReplacementReasons)
		pr.step.ReplacementReasons = slices.Compact(pr.step.ReplacementReasons)
	} else {
		pr.step.ReplacementReasons = []string{"binding"}
	}
	setResourceDecision(pr.step, pr.inputsSame)
	if pr.step.Decision == DecisionReplace {
		pr.step.ExpectedStableID = expected
	}
	return nil
}

func setResourceDecision(step *PlanStep, inputsSame bool) {
	changed := !inputsSame || step.Drift()
	step.Decision = DecisionNoOp
	if changed {
		step.Decision = DecisionUpdate
	}
	if len(step.ReplacementReasons) > 0 {
		step.Decision = DecisionReplace
	}
	if len(step.UnresolvedInputs) > 0 || step.DeferredConfig != "" {
		var allowed []Decision
		if step.DeferredConfig != "" {
			allowed = append(allowed, DecisionCreate)
		}
		if len(step.ReplacementReasons) == 0 {
			if !changed {
				allowed = append(allowed, DecisionNoOp)
			}
			allowed = append(allowed, DecisionUpdate)
			step.Decision = DecisionUpdate
		}
		if len(step.ReplacementReasons) > 0 || len(step.PendingReplacementReasons) > 0 {
			allowed = append(allowed, DecisionReplace)
			step.Decision = DecisionReplace
		}
		step.AllowedDecisions = allowed
	}
	step.mayChangeOutputs = step.Decision != DecisionNoOp
	step.regeneratesOutputs = step.Decision == DecisionReplace ||
		slices.Contains(step.AllowedDecisions, DecisionCreate)
}

func (e *Executor) readObserved(
	ctx context.Context,
	rt ResourceRegistration,
	alias string,
	cfg any,
	prior resourcePrior,
) (map[string]any, error) {
	receiver, err := newReceiverGuarded(rt)
	if err != nil {
		blameLibrary(err, alias)
		return nil, err
	}
	if err := e.decodeInputs(receiver, prior.Inputs); err != nil {
		return nil, err
	}
	resolvedPrior, err := e.resolveResourcePrior(prior)
	if err != nil {
		return nil, err
	}
	outputs, err := callResourceRead(ctx, rt, receiver, cfg, resolvedPrior)
	if err != nil {
		blameLibrary(err, alias)
		return nil, err
	}
	return outputs, nil
}
