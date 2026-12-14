package runtime

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func (e *Executor) newStateScopes(
	op *operationContext,
	snapshot *state.Snapshot, inputs map[string]any,
) (*runState, error) {
	root, err := e.newEvalScope(nil, inputs)
	if err != nil {
		return nil, err
	}
	root.operation = op
	root.view = "prior"
	rs := &runState{
		operation:        op,
		eval:             root,
		composites:       map[string]*EvalContext{},
		forEachInstances: map[string]map[string]evaluatedEntry{},
		scopeSnapshot:    indexSnapshotEntries(snapshot),
		scopeChildren:    map[string][]*state.Entry{},
	}
	if snapshot != nil {
		for _, entry := range snapshot.Entries {
			parent := DirectParent(entry.Address)
			rs.scopeChildren[parent] = append(rs.scopeChildren[parent], entry)
		}
	}
	if err := seedScopeEntries(root, rs.scopeChildren[""]); err != nil {
		return nil, err
	}
	return rs, nil
}

func seedScopeEntries(scope *EvalContext, entries []*state.Entry) error {
	for _, entry := range entries {
		category := Category(entry.Category)
		if category != NodeResource && category != NodeDataSource && category != NodeAction {
			continue
		}
		attrs := cloneMap(entry.Outputs)
		if !entry.Composite {
			attrs = mergeAttrs(entry.Inputs, entry.Outputs)
		}
		address, key := splitInstanceAddress(entry.Address)
		if err := seedScopeValue(scope, category, address, key, attrs); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) scopeBoundary(
	rs *runState, address string, parent *EvalContext,
) (*Node, error) {
	if rs.scopeSnapshot == nil {
		if e.DAG != nil {
			if boundary := e.DAG.Nodes[declarationAddress(address)]; boundary != nil {
				return boundary, nil
			}
		}
		return nil, fmt.Errorf("composite %s: boundary node not in DAG", address)
	}
	category, binding, found := rs.savedCompositeBinding(address)
	if e.DAG != nil {
		if boundary := e.DAG.Nodes[declarationAddress(address)]; boundary != nil {
			if !found || (boundary.IsComposite() && boundary.Category() == category &&
				sameCompositeImplementation(binding, bindingForNode(boundary))) {
				return boundary, nil
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("composite %s: boundary entry not in state", address)
	}
	alias, export, ok := bindingParts(binding)
	if !ok {
		return nil, fmt.Errorf("composite %s: missing binding", address)
	}
	library := parent.Libraries[alias]
	if library == nil {
		return nil, fmt.Errorf("composite %s: library %q is not imported", address, alias)
	}
	if library.LibraryPath != binding.LibraryPath {
		return nil, fmt.Errorf(
			"composite %s: library %q resolves to %q, expected %q",
			address, alias, library.LibraryPath, binding.LibraryPath,
		)
	}
	composite := library.Composite(category, export)
	if composite == nil || composite.SyntaxBody == nil {
		return nil, fmt.Errorf("composite %s: library %s has no %s %q",
			address, alias, category, export)
	}
	boundary := &Node{
		Address:             declarationAddress(address),
		Kind:                category,
		Alias:               alias,
		LibraryPath:         binding.LibraryPath,
		Type:                export,
		CompositeSyntaxBody: composite.SyntaxBody,
		Libraries:           composite.Libraries,
		AssetSetID:          composite.AssetSetID,
		Nonpersistent:       category == NodeDataSource && rs.scopeSnapshot.find(address) == nil,
	}
	return boundary, nil
}

func (e *Executor) stateScopeInputs(
	rs *runState, boundary *Node, address string, parent *EvalContext,
) (*evaluatedValue, error) {
	sc := rs.scopeSnapshot.snapshot.FindScope(address)
	var savedEntry *state.Entry
	if sc == nil || sc.Arguments == nil {
		savedEntry = rs.scopeSnapshot.find(address)
	}
	if boundary.Body == nil {
		var args *evaluatedValue
		var err error
		if sc != nil && sc.Arguments != nil {
			args, err = evaluatedValueFromProjection(address, nil, sc.Arguments)
		} else if savedEntry != nil && savedEntry.Inputs != nil {
			args, err = newEvaluatedValue(cloneMap(savedEntry.Inputs))
		} else {
			args = objectEvaluatedValue(map[string]*evaluatedValue{})
		}
		if err != nil {
			return nil, err
		}
		if args.kind == valueObject {
			if err := applyCompositeInputDefaults(boundary, args); err != nil {
				return nil, err
			}
		}
		return args, nil
	}
	savedField := func(name string) (*evaluatedValue, bool, error) {
		if sc != nil && sc.Arguments != nil && sc.Arguments.Kind == state.ProjectionObject {
			if proj, ok := sc.Arguments.Members[name]; ok {
				val, err := evaluatedValueFromProjection(address, []string{name}, &proj)
				return val, true, err
			}
			return nil, false, nil
		}
		if savedEntry != nil {
			if prior, ok := savedEntry.Inputs[name]; ok {
				val, err := newEvaluatedValue(cloneValue(prior))
				return val, true, err
			}
		}
		return nil, false, nil
	}
	scope := parent
	declaration, key := splitInstanceAddress(address)
	missingEach := false
	if boundary.ForEach != nil {
		instances, err := forEachInstancesFor(rs, declaration, boundary.ForEach, parent)
		if err != nil && !errors.Is(err, ErrEvalNotFound) {
			return nil, err
		}
		if entry, ok := instances[key]; ok {
			scope = childScopeWithEach(parent, entry)
		} else {
			missingEach = true
		}
	}
	body, ok := boundary.Body.(*lang.ObjectLit)
	if !ok {
		return nil, fmt.Errorf("call arguments must be an object literal")
	}
	members := make(map[string]*evaluatedValue, len(body.Fields))
	for _, field := range body.Fields {
		if field.Key.Kind != lang.FieldIdent || field.Key.IsMeta() {
			continue
		}
		if missingEach && referencesEach(field.Value) {
			val, ok, err := savedField(field.Key.Name)
			if err != nil {
				return nil, diagnostic.Context(field.Key.Name, err)
			}
			if ok {
				members[field.Key.Name] = val
				continue
			}
			return nil, diagnostic.Context(field.Key.Name, ErrEvalNotFound)
		}
		value, err := evaluate(field.Value, scope)
		if err != nil {
			return nil, diagnostic.Context(field.Key.Name, err)
		}
		if value.hasPending() || len(valueEvalPrereqs(value)) > 0 {
			val, ok, err := savedField(field.Key.Name)
			if err != nil {
				return nil, diagnostic.Context(field.Key.Name, err)
			}
			if ok && !val.hasPending() {
				members[field.Key.Name] = val
				continue
			}
			members[field.Key.Name] = value
			continue
		}
		members[field.Key.Name] = value
	}
	if sc != nil && sc.Arguments != nil && sc.Arguments.Kind == state.ProjectionObject {
		for _, name := range sortedKeys(sc.Arguments.Members) {
			if _, present := members[name]; present {
				continue
			}
			proj := sc.Arguments.Members[name]
			val, err := evaluatedValueFromProjection(address, []string{name}, &proj)
			if err != nil {
				return nil, diagnostic.Context(name, err)
			}
			members[name] = val
		}
	} else if savedEntry != nil {
		for _, name := range sortedKeys(savedEntry.Inputs) {
			if _, present := members[name]; present {
				continue
			}
			val, err := newEvaluatedValue(cloneValue(savedEntry.Inputs[name]))
			if err != nil {
				return nil, diagnostic.Context(name, err)
			}
			members[name] = val
		}
	}
	args := objectEvaluatedValue(members)
	if err := applyCompositeInputDefaults(boundary, args); err != nil {
		return nil, err
	}
	return args, nil
}

func referencesEach(expression lang.Expr) bool {
	found := false
	lang.ScanExpr(expression, lang.ScanCallbacks{
		DotPath: func(path *lang.DotPath, _ lang.ScanContext) lang.ScanDecision {
			if path.Root.Name == "@each" {
				found = true
			}
			return lang.ScanContinue
		},
	})
	return found
}

func (e *Executor) seedPriorInternalConfigurations(
	run *runState,
	prior *state.Snapshot, inputs map[string]any,
) error {
	_, err := e.preparePriorConfigurations(run.operation.ctx, run, prior, inputs, false, nil)
	return err
}

func (e *Executor) scopeConfigurationNodes(owner string, boundary *Node) []*Node {
	if boundary != nil {
		return extractSyntaxLibraryConfigs(boundary.CompositeSyntaxBody.LibraryConfigs, owner)
	}
	var nodes []*Node
	for _, address := range slices.Sorted(maps.Keys(e.DAG.Nodes)) {
		node := e.DAG.Nodes[address]
		if node.Category() == NodeLibraryConfig && node.Composite == "" {
			nodes = append(nodes, node)
		}
	}
	return nodes
}

func (e *Executor) seedPriorConfigNode(rs *runState, node *Node, scope *EvalContext) error {
	rs.operation.markPriorConfigurationBinding(node.Address)
	library := scope.Libraries[node.Alias]
	value, err := evaluateConfiguration(node.Body, scope, library)
	if err != nil {
		return diagnostic.Context(node.Address, err)
	}
	if library != nil {
		if err := validateConfigurationNonpersistence(node.Address, library, value); err != nil {
			return err
		}
	}
	if scopeAddr, inputPath, missing := findMissingTemporaryInput(value); missing {
		if rs.configErrors != nil {
			rs.configErrors[node.Address] = missingTemporaryInputError(
				node.Address, scopeAddr, inputPath,
			)
		}
		return nil
	}
	raw, err := value.ordinaryMap()
	if errors.Is(err, ErrEvalNotFound) {
		return nil
	}
	if err != nil {
		return diagnostic.Context(node.Address, err)
	}
	if library == nil || library.Configuration == nil {
		return fmt.Errorf("%s: library %q declares no configuration", node.Address, node.Alias)
	}
	decoded, err := e.decodeLibraryConfig(library, raw)
	if err != nil {
		return diagnostic.Context(node.Address, err)
	}
	rs.operation.storePriorInternalConfiguration(node.Address, decoded)
	if rs.priorConfigProjections != nil {
		proj, err := durableProjection(value)
		if err != nil {
			return diagnostic.Context(node.Address, err)
		}
		rs.priorConfigProjections[node.Address] = &proj
	}
	return nil
}
