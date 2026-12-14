package runtime

import (
	"reflect"
	"time"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
)

func outputFieldNames(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	collectOutputFieldNames(t, map[reflect.Type]bool{}, out)
	if len(out) == 0 {
		return nil
	}
	return out
}

func collectOutputFieldNames(t reflect.Type, seen map[reflect.Type]bool, out map[string]bool) {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]() || seen[t] {
		return
	}
	seen[t] = true
	meta, err := ub.ObjectMetadata(t)
	if err == nil {
		for name, idx := range meta.Fields {
			field := t.Field(idx)
			if defaultFieldSquashed(field) {
				collectOutputFieldNames(field.Type, seen, out)
				continue
			}
			out[name] = true
		}
	}
	for i := range t.NumField() {
		field := t.Field(i)
		if field.Anonymous && !field.IsExported() && defaultFieldSquashed(field) {
			collectOutputFieldNames(field.Type, seen, out)
		}
	}
}

func (e *Executor) declaredOutputFields(rs *runState, step *PlanStep) map[string]bool {
	alias, typeName, ok := stepBindingParts(step)
	if !ok {
		return nil
	}
	lib := e.librariesForAddress(rs, declarationAddress(step.Address))[alias]
	if lib == nil {
		return nil
	}
	var outType reflect.Type
	switch step.Kind {
	case NodeResource:
		if rt, ok := lib.Resources[typeName]; ok {
			outType = rt.OutputType()
		}
	case NodeDataSource:
		if dt, ok := lib.DataSources[typeName]; ok {
			outType = dt.OutputType()
		}
	case NodeAction:
		if at, ok := lib.Actions[typeName]; ok {
			outType = at.OutputType()
		}
	}
	return outputFieldNames(outType)
}

func omitFields(values map[string]any, skip map[string]bool) map[string]any {
	if len(values) == 0 || len(skip) == 0 {
		return values
	}
	filtered := make(map[string]any, len(values))
	for name, val := range values {
		if skip[name] {
			continue
		}
		filtered[name] = val
	}
	return filtered
}

func (e *Executor) notePlannedStep(rs *runState, step *PlanStep) error {
	if rs.plannedAddresses[step.Address] {
		return nil
	}
	if err := e.seedStepAttrs(rs, step); err != nil {
		return err
	}
	if rs.plannedAddresses == nil {
		rs.plannedAddresses = map[string]bool{}
	}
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
		node := e.DAG.Nodes[declarationAddress(step.Address)]
		origin := lookupOrigin{address: step.Address, binding: bindingLabel(node)}
		prereq := valuePrerequisite{
			address:    step.Address,
			view:       scope.view,
			generation: scope.generation,
		}
		pending := pendingEvaluatedValue(
			[]valuePrerequisite{prereq}, []lookupOrigin{origin}, lifetimeTemporary,
		)
		pending.pendingPath = true
		return seedScopeValue(scope, step.Kind, tmpl, instKey, pending)
	}
	outputs := step.PriorOutputs
	if step.ObservedOutputs != nil {
		outputs = step.ObservedOutputs
	}
	if step.regeneratesOutputs || step.mayChangeOutputs {
		outputs = nil
	}
	known := knownFields(step, step.Inputs)
	if outputs == nil {
		known = omitFields(known, e.declaredOutputFields(rs, step))
	}
	attrs := mergeAttrs(known, outputs)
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
