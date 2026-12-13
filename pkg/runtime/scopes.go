package runtime

import (
	"fmt"

	"github.com/cloudboss/unobin/pkg/lang"
)

func librariesForNode(dag *DAG, root map[string]*Library, n *Node) map[string]*Library {
	if n == nil || n.Composite == "" {
		return root
	}
	if dag != nil {
		if boundary := dag.Nodes[declarationAddress(n.Composite)]; boundary != nil {
			return boundary.Libraries
		}
	}
	return nil
}

func (e *Executor) newEvalScope(
	boundary *Node, inputs map[string]any,
) (*EvalContext, error) {
	value, err := newEvaluatedValue(inputs)
	if err != nil {
		return nil, err
	}
	return e.newValueScope(boundary, value)
}

func (e *Executor) newValueScope(
	boundary *Node, inputs *evaluatedValue,
) (*EvalContext, error) {
	setID := e.RootAssetSetID
	libraries := e.Libraries
	var locals map[string]lang.Expr
	if boundary != nil {
		setID = boundary.AssetSetID
		libraries = boundary.Libraries
		locals = compositeLocalExprs(boundary)
	} else {
		locals = e.rootLocalExprs()
	}
	assets, err := e.assetSet(setID)
	if err != nil {
		return nil, err
	}
	var values map[string]any
	if inputs != nil && inputs.kind != valueNull {
		plain, err := inputs.display()
		if err != nil {
			return nil, err
		}
		var ok bool
		values, ok = plain.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("scope inputs must be an object")
		}
	}
	callerInputs := inputs
	if boundary != nil && inputs != nil {
		inputs = rebaseDisplayRefs(inputs, "input")
	}
	scope := &EvalContext{
		inputValue:           inputs,
		callerInputValue:     callerInputs,
		nonpersistentLookups: nonpersistentLookupSet(e.DAG),
		Inputs:               values,
		Resources:            make(map[string]any),
		Data:                 make(map[string]any),
		Actions:              make(map[string]any),
		Libraries:            libraries,
		Assets:               assets,
		AssetCache:           e.AssetCache,
		locals:               newLocalScopeFromMap(locals),
	}
	if e.DAG != nil {
		parent := ""
		if boundary != nil {
			parent = boundary.Address
		}
		if nodes := e.DAG.repeated[parent]; len(nodes) > 0 {
			scope.repeated = make(map[string]bool, len(nodes))
			for _, node := range nodes {
				scope.repeated[node.Address] = true
				target := scopeMapForCategory(scope, node.Category())
				seedAddress(target, node.Address, map[string]any{})
			}
		}
	}
	return scope, nil
}
