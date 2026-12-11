package runtime

import "errors"

func (e *Executor) seedFromPriorState(rs *runState) error {
	if rs.prior == nil {
		return nil
	}
	for _, ent := range rs.prior.Entries {
		if ent.Composite {
			continue
		}
		category := Category(ent.Category)
		if category != NodeAction && category != NodeResource {
			continue
		}
		scope, err := e.priorEntryScope(rs, ent.Address)
		if errors.Is(err, ErrEvalNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if scope == nil {
			continue
		}
		tmpl, instKey := splitInstanceAddress(ent.Address)
		if err := seedScopeValue(scope, category, tmpl, instKey, ent.Outputs); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) notePlannedStep(rs *runState, step *PlanStep) error {
	if rs.plannedAddresses[step.Address] {
		return nil
	}
	if err := e.seedStepAttrs(rs, step); err != nil {
		return err
	}
	if rs.plannedByDeclaration == nil {
		rs.plannedByDeclaration = map[string][]*PlanStep{}
	}
	if rs.plannedAddresses == nil {
		rs.plannedAddresses = map[string]bool{}
	}
	declaration := declarationAddress(step.Address)
	rs.plannedByDeclaration[declaration] = append(rs.plannedByDeclaration[declaration], step)
	rs.plannedAddresses[step.Address] = true
	rs.indexStepChanges(step)
	return nil
}

// seedStepAttrs makes a planned leaf node's attribute view visible to
// the nodes that follow it in the topological walk, so a body that
// reads an input of an upstream node resolves it at plan time rather
// than deferring to apply.
func (e *Executor) seedStepAttrs(rs *runState, step *PlanStep) error {
	if step.Decision == DecisionDestroy {
		return nil
	}
	if step.Composite {
		return e.seedCompositeOutputs(rs, step)
	}
	switch step.Kind {
	case NodeResource, NodeDataSource, NodeAction:
	default:
		return nil
	}
	scope, err := e.enclosingScope(rs, step.Address)
	if err != nil || scope == nil {
		return err
	}
	tmpl, instKey := splitInstanceAddress(step.Address)
	if step.Nonpersistent {
		if unsaved, ok := rs.unsavedDataValues[step.Address]; ok {
			return seedScopeValue(scope, step.Kind, tmpl, instKey, unsaved)
		}
		return nil
	}
	outputs := step.PriorOutputs
	if step.ObservedOutputs != nil {
		outputs = step.ObservedOutputs
	}
	if step.regeneratesOutputs || step.mayChangeOutputs {
		outputs = nil
	}
	attrs := mergeAttrs(knownFields(step, step.Inputs), outputs)
	return seedScopeValue(scope, step.Kind, tmpl, instKey, attrs)
}

// seedCompositeOutputs makes a composite boundary's outputs visible
// to the nodes that follow it in the walk.
func (e *Executor) seedCompositeOutputs(rs *runState, step *PlanStep) error {
	node, ok := e.DAG.Nodes[declarationAddress(step.Address)]
	if !ok || !node.IsComposite() {
		return nil
	}
	scope, ok := rs.composites[step.Address]
	if !ok || scope == nil {
		return nil
	}
	decls := compositeOutputs(node)
	if len(decls) == 0 {
		return nil
	}
	outputs, err := evaluateCompositeOutputDecls(decls, scope)
	if err != nil {
		return err
	}
	nonpersistent := isNonpersistentDataNode(e.DAG, node)
	if !nonpersistent {
		if err := rejectTemporaryValue(step.Address, outputs); err != nil {
			return err
		}
	} else {
		outputs = outputs.withOrigins(lookupOrigin{
			address: step.Address, binding: bindingLabel(node),
		})
	}
	parent, err := e.enclosingScope(rs, step.Address)
	if err != nil {
		return err
	}
	tmpl, instKey := splitInstanceAddress(step.Address)
	return seedScopeValue(parent, node.Category(), tmpl, instKey, outputs)
}

// knownFields returns inputs minus the fields the step left
// unresolved at plan time.
func knownFields(step *PlanStep, inputs map[string]any) map[string]any {
	if len(step.UnresolvedInputs) == 0 {
		return inputs
	}
	known := make(map[string]any, len(inputs))
	for name, value := range inputs {
		if _, pending := step.UnresolvedInputs[name]; pending {
			continue
		}
		known[name] = value
	}
	return known
}

// Removed instances do not seed values into the live plan's environments.
func (e *Executor) priorEntryScope(rs *runState, addr string) (*EvalContext, error) {
	callSite := DirectParent(addr)
	if callSite == "" {
		return rs.eval, nil
	}
	if _, ok := e.DAG.Nodes[declarationAddress(callSite)]; !ok {
		return nil, nil
	}
	scope, err := e.enclosingScope(rs, addr)
	if err != nil {
		if errors.Is(err, ErrInstanceGone) {
			return nil, nil
		}
		return nil, err
	}
	return scope, nil
}

func seedAddress(target map[string]any, addr string, value any) {
	path, ok := addressValuePath(addr)
	if !ok {
		return
	}
	seedPath(target, path, value)
}

func seedAddressInstance(target map[string]any, addr, key string, value any) {
	path, ok := addressValuePath(addr)
	if !ok {
		return
	}
	seedPathInstance(target, path, key, value)
}

func seedPath(target map[string]any, path []string, value any) {
	if len(path) == 0 {
		return
	}
	m := target
	for _, part := range path[:len(path)-1] {
		m = getOrCreate(m, part)
	}
	m[path[len(path)-1]] = value
}

func seedPathInstance(target map[string]any, path []string, key string, value any) {
	if len(path) == 0 {
		return
	}
	m := target
	for _, part := range path {
		m = getOrCreate(m, part)
	}
	m[key] = value
}

// SplitInstanceAddress separates a `<template>['<key>']` address into
// its template part and the instance key. Non-instance addresses
// return unchanged with an empty key.
func SplitInstanceAddress(addr string) (template, key string) {
	return splitInstanceAddress(addr)
}

func splitInstanceAddress(addr string) (template, key string) {
	if template, key, ok := splitEntryKey(addr); ok {
		return template, key
	}
	return addr, ""
}
