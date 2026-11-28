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
		forEachInstances: map[string]map[string]any{},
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
	if boundary := e.DAG.Nodes[declarationAddress(address)]; boundary != nil {
		return boundary, nil
	}
	if rs.scopeSnapshot == nil {
		return nil, fmt.Errorf("composite %s: boundary node not in DAG", address)
	}
	var category Category
	var binding *state.Binding
	if sc := rs.scopeSnapshot.snapshot.FindScope(address); sc != nil {
		category = Category(sc.Category)
		binding = sc.Binding
	} else if entry := rs.scopeSnapshot.find(address); entry != nil && entry.Composite {
		category = Category(entry.Category)
		binding = entry.Binding
	} else {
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
	composite := library.Composite(category, export)
	if composite == nil || composite.SyntaxBody == nil {
		return nil, fmt.Errorf("composite %s: library %s has no %s %q",
			address, alias, category, export)
	}
	boundary := &Node{
		Address:             declarationAddress(address),
		Kind:                category,
		CompositeSyntaxBody: composite.SyntaxBody,
		Libraries:           composite.Libraries,
		AssetSetID:          composite.AssetSetID,
	}
	return boundary, nil
}

func (e *Executor) stateScopeInputs(
	rs *runState, boundary *Node, address string, parent *EvalContext,
) (*evaluatedValue, error) {
	saved := map[string]any{}
	if sc := rs.scopeSnapshot.snapshot.FindScope(address); sc != nil && sc.Arguments != nil {
		pub, err := sc.Arguments.PublicMap()
		if err != nil {
			return nil, err
		}
		if pub != nil {
			saved = pub
		}
	} else if entry := rs.scopeSnapshot.find(address); entry != nil {
		saved = entry.Inputs
	}
	if boundary.Body == nil {
		return newEvaluatedValue(cloneMap(saved))
	}
	scope := parent
	declaration, key := splitInstanceAddress(address)
	missingEach := false
	if key != "" {
		instances, err := forEachInstancesFor(rs, declaration, boundary.ForEach, parent)
		if err != nil && !errors.Is(err, ErrEvalNotFound) {
			return nil, err
		}
		if value, ok := instances[key]; ok {
			scope = childScopeWithEach(parent, key, value)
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
			if prior, ok := saved[field.Key.Name]; ok {
				val, err := newEvaluatedValue(cloneValue(prior))
				if err != nil {
					return nil, diagnostic.Context(field.Key.Name, err)
				}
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
			if prior, ok := saved[field.Key.Name]; ok {
				val, err := newEvaluatedValue(cloneValue(prior))
				if err != nil {
					return nil, diagnostic.Context(field.Key.Name, err)
				}
				members[field.Key.Name] = val
				continue
			}
			members[field.Key.Name] = value
			continue
		}
		members[field.Key.Name] = value
	}
	return objectEvaluatedValue(members), nil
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
	if prior == nil || e.DAG == nil {
		return nil
	}
	rs, err := e.newStateScopes(run.operation, prior, inputs)
	if err != nil {
		return err
	}
	owners := map[string]bool{"": true}
	for _, entry := range prior.Entries {
		if entry.Composite || entry.Category != string(NodeResource) {
			continue
		}
		for parent := DirectParent(entry.Address); parent != ""; parent = DirectParent(parent) {
			owners[parent] = true
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(owners)) {
		scope := rs.eval
		var boundary *Node
		if owner != "" {
			scope, err = e.ensureCompositeScope(rs, owner)
			if err != nil {
				return err
			}
			parent, err := e.enclosingScope(rs, owner)
			if err != nil {
				return err
			}
			boundary, err = e.scopeBoundary(rs, owner, parent)
			if err != nil {
				return err
			}
		}
		rs.operation.storePriorScopeLibraries(owner, scope.Libraries)
		for _, node := range e.scopeConfigurationNodes(owner, boundary) {
			if err := e.seedPriorConfigNode(rs, node, scope); err != nil {
				return err
			}
		}
	}
	return nil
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
	value, err := evaluateConfiguration(node.Body, scope)
	if err != nil {
		return diagnostic.Context(node.Address, err)
	}
	library := scope.Libraries[node.Alias]
	if library != nil {
		if err := validateConfigurationNonpersistence(node.Address, library, value); err != nil {
			return err
		}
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
	return nil
}
