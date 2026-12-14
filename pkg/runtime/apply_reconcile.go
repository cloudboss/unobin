package runtime

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// reconcileChangedOutputs re-reads the resources this apply may have left
// stale and writes their settled outputs back to state and the eval
// scope. A resource's computed outputs are read at its own create or
// update time, so a sibling that mutates it later in the same apply -- a
// NAT gateway associating an Elastic IP, a listener filling a target
// group's load-balancer ARNs -- leaves the snapshot describing the
// resource as it stood before that side effect. The resources at risk
// are the dependencies of the steps that ran: a step can mutate only what
// it references, so its dependencies are the ones to re-read; the step's
// own outputs came back fresh from its create or update. Reads run after
// every step, so one pass settles them. Reconciliation only sharpens the
// snapshot: a read error, or a resource the cloud still reports absent
// right after creating it, leaves the applied outputs in place for the
// next plan to read again, and never fails an apply whose own work has
// already succeeded.
func (e *Executor) reconcileChangedOutputs(
	ctx context.Context, rs *runState, pf *PlanFile,
) error {
	applied := *pf
	applied.Steps = slices.Clone(pf.Steps)
	for i := range applied.Steps {
		step := &applied.Steps[i]
		if decision, ok := rs.appliedDecisions[step.Address]; ok {
			step.Decision = decision
		}
	}
	addrs := reconcileTargets(&applied, rs.dependsOn, rs.prior)
	entries := make([]*state.Entry, 0, len(addrs))
	for _, addr := range addrs {
		if ent := rs.nextEntry(addr); ent != nil {
			entries = append(entries, ent)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	type reread struct {
		ent  *state.Entry
		gone bool
		err  error
	}
	results := make([]reread, len(entries))
	jobs := make([]boundedReadJob[*state.Entry], len(entries))
	for i, ent := range entries {
		lock, timeout := e.nodeLimits(ent.Address)
		jobs[i] = boundedReadJob[*state.Entry]{item: ent, lock: lock, timeout: timeout}
	}
	runBoundedReads(
		ctx,
		e.effectiveParallelism(),
		jobs,
		func(callCtx context.Context, i int, ent *state.Entry) {
			var gone bool
			updated, err := guard("reconciling this resource", true, func() (*state.Entry, error) {
				u, g, rerr := e.refreshLeaf(callCtx, rs, ent)
				gone = g
				return u, rerr
			})
			results[i] = reread{ent: updated, gone: gone, err: err}
		},
		func(i int, _ *state.Entry, err error) {
			results[i] = reread{err: err}
		},
	)
	changed := map[string]bool{}
	outputsChanged := false
	var panicErr error
	for _, r := range results {
		if r.err != nil {
			if panicErr == nil {
				if _, ok := errors.AsType[*PanicError](r.err); ok {
					panicErr = r.err
				}
			}
			continue
		}
		if r.gone {
			continue
		}
		previous := rs.nextEntry(r.ent.Address)
		different := previous == nil || !sameInputs(previous.Outputs, r.ent.Outputs)
		rs.upsertNext(r.ent)
		e.seedReconciled(rs, r.ent)
		if !different {
			continue
		}
		outputsChanged = true
		changed[r.ent.Address] = true
		for parent := DirectParent(r.ent.Address); parent != ""; parent = DirectParent(parent) {
			changed[parent] = true
		}
	}
	if outputsChanged {
		rs.eval.generation++
		rs.eval.locals = e.rootLocalScope()
		if err := e.reconcileCompositeOutputs(rs, &applied, changed); err != nil &&
			panicErr == nil {
			panicErr = err
		}
		rs.eval.generation++
		rs.eval.locals = e.rootLocalScope()
	}
	return panicErr
}

func (e *Executor) reconcileCompositeOutputs(
	rs *runState, pf *PlanFile, changed map[string]bool,
) error {
	affected := maps.Clone(changed)
	if affected == nil {
		affected = map[string]bool{}
	}
	if e.DAG != nil {
		g := buildStepGraph(pf, e.DAG)
		queue := slices.Sorted(maps.Keys(affected))
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, dep := range g.dependents[cur] {
				if !affected[dep] {
					affected[dep] = true
					queue = append(queue, dep)
				}
				for parent := DirectParent(dep); parent != ""; parent = DirectParent(parent) {
					if !affected[parent] {
						affected[parent] = true
						queue = append(queue, parent)
					}
				}
			}
		}
	}
	var steps []*PlanStep
	for i := range pf.Steps {
		step := &pf.Steps[i]
		if step.Composite && step.Decision != DecisionDestroy && affected[step.Address] {
			steps = append(steps, step)
		}
	}
	orderIndex := make(map[string]int, len(rs.order))
	for i, addr := range rs.order {
		orderIndex[addr] = i
	}
	slices.SortStableFunc(steps, func(a, b *PlanStep) int {
		if len(orderIndex) > 0 {
			ai, aOK := orderIndex[declarationAddress(a.Address)]
			bi, bOK := orderIndex[declarationAddress(b.Address)]
			if aOK && bOK && ai != bi {
				return cmp.Compare(ai, bi)
			}
		}
		if len(a.Address) != len(b.Address) {
			return len(b.Address) - len(a.Address)
		}
		return cmp.Compare(a.Address, b.Address)
	})
	rs.forEachInstances = map[string]map[string]evaluatedEntry{}
	for addr, scope := range rs.composites {
		if !affected[addr] || scope == nil {
			continue
		}
		if node := e.DAG.Nodes[declarationAddress(addr)]; node != nil {
			scope.generation++
			scope.locals = compositeLocalScope(node)
		}
	}
	refreshedInputs := map[string]bool{}
	var refreshScopeInputs func(addr string) error
	refreshScopeInputs = func(addr string) error {
		if refreshedInputs[addr] {
			return nil
		}
		if parent := DirectParent(addr); parent != "" && affected[parent] {
			if err := refreshScopeInputs(parent); err != nil {
				return err
			}
		}
		refreshedInputs[addr] = true
		node := e.DAG.Nodes[declarationAddress(addr)]
		if node == nil || !node.IsComposite() {
			return nil
		}
		scope, err := e.ensureCompositeScope(rs, addr)
		if err != nil {
			return err
		}
		if err := e.refreshCompositeScopeInputs(rs, node, addr, scope); err != nil {
			return err
		}
		scope.generation++
		scope.locals = compositeLocalScope(node)
		return nil
	}
	var panicErr error
	for _, step := range steps {
		node := e.DAG.Nodes[declarationAddress(step.Address)]
		if node == nil {
			continue
		}
		err := guardErr("reconciling composite outputs", true, func() error {
			if err := refreshScopeInputs(step.Address); err != nil {
				return err
			}
			scope, err := e.ensureCompositeScope(rs, step.Address)
			if err != nil {
				return err
			}
			scope.generation++
			scope.locals = compositeLocalScope(node)
			return e.finalizeComposite(rs, node, step.Address,
				step.SensitiveInputs, step.SensitiveOutputs)
		})
		if err != nil && panicErr == nil {
			if _, ok := errors.AsType[*PanicError](err); ok {
				panicErr = err
			}
		}
	}
	return panicErr
}

func (e *Executor) refreshCompositeScopeInputs(
	rs *runState, boundary *Node, callSite string, scope *EvalContext,
) error {
	parent, err := e.enclosingScope(rs, callSite)
	if err != nil || parent == nil {
		return err
	}
	setAddr, instKey := splitInstanceAddress(callSite)
	bodyScope := parent
	if boundary.ForEach != nil {
		instances, err := forEachInstancesFor(rs, setAddr, boundary.ForEach, parent)
		if err != nil {
			return err
		}
		entry, ok := instances[instKey]
		if !ok {
			return nil
		}
		bodyScope = childScopeWithEach(parent, entry)
	}
	args, err := evaluateBody(boundary.Body, bodyScope)
	if err != nil {
		return err
	}
	if err := applyCompositeInputDefaults(boundary, args); err != nil {
		return err
	}
	if args != nil && args.kind != valueNull {
		plain, err := args.display()
		if err != nil {
			return err
		}
		if values, ok := plain.(map[string]any); ok {
			scope.Inputs = values
		}
		scope.callerInputValue = args
		scope.inputValue = rebaseDisplayRefs(args, "input")
	}
	return nil
}

// reconcileTargets returns the addresses of the resources whose outputs
// this apply may have left stale: the persisted resource dependencies of
// every step that created, updated, replaced, reran, or deleted a provider
// resource, including prior dependencies dropped during an update,
// replacement, or deletion. Actions and composite call sites among those
// dependencies are left out, since only a primitive resource is re-read by
// address. The result holds one address per resource in step-then-dependency
// order.
func reconcileTargets(
	pf *PlanFile, dependsOn map[string][]string, prior *state.Snapshot,
) []string {
	byAddr := make(map[string]*PlanStep, len(pf.Steps))
	kept := make(map[string]bool, len(pf.Steps))
	for i := range pf.Steps {
		s := &pf.Steps[i]
		byAddr[s.Address] = s
		if reconcilableLeaf(s) {
			kept[s.Address] = true
		}
	}
	priorDeps := BuildPriorDependencyMap(prior)
	seen := map[string]bool{}
	var out []string
	addTarget := func(dep string) {
		if seen[dep] {
			return
		}
		d, ok := byAddr[dep]
		if !ok || !reconcilableLeaf(d) {
			return
		}
		seen[dep] = true
		out = append(out, dep)
	}
	for i := range pf.Steps {
		step := &pf.Steps[i]
		if !stepTriggersReconcile(step) {
			continue
		}
		for _, dep := range dependsOn[step.Address] {
			addTarget(dep)
		}
		for _, dep := range collapseDependsOn(step.Address, priorDeps, kept) {
			addTarget(dep)
		}
	}
	return out
}

func stepTriggersReconcile(s *PlanStep) bool {
	if stepMutates(s) {
		return true
	}
	return s.Decision == DecisionDestroy && s.Kind == NodeResource && !s.Composite && !s.AlreadyGone
}

// stepMutates reports whether a step's apply could change another
// resource as a side effect. A create, update, replace, or action rerun
// can; a no-op, skip, plain read, or destroy cannot.
func stepMutates(s *PlanStep) bool {
	switch s.Decision {
	case DecisionCreate, DecisionUpdate, DecisionReplace, DecisionRerun:
		return true
	default:
		return false
	}
}

// reconcilableLeaf reports whether a step names a primitive resource
// entry that can be re-read by address: a resource, not a composite call
// site, and not being destroyed.
func reconcilableLeaf(s *PlanStep) bool {
	return s.Kind == NodeResource && !s.Composite && s.Decision != DecisionDestroy
}

// seedReconciled overwrites a reconciled resource's attributes in the
// eval scope, so a stack output evaluated after the reconcile reads its
// settled value rather than the one captured when the resource applied.
// A scope that can no longer be built (a composite instance no longer in
// its iterable) is left as is; the state entry already holds the settled
// outputs.
func (e *Executor) seedReconciled(rs *runState, ent *state.Entry) {
	parent, err := e.enclosingScope(rs, ent.Address)
	if err != nil {
		return
	}
	tmpl, instKey := splitInstanceAddress(ent.Address)
	attrs := mergeAttrs(ent.Inputs, ent.Outputs)
	_ = seedScopeValue(parent, NodeResource, tmpl, instKey, attrs)
}
