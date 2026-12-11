package runtime

import (
	"fmt"
	"maps"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
)

type compositeOutputDecl struct {
	name string
	body lang.Expr
}

func compositeLocalScope(n *Node) *localScope {
	return newLocalScopeFromMap(compositeLocalExprs(n))
}

func compositeLocalExprs(n *Node) map[string]lang.Expr {
	if n == nil || n.CompositeSyntaxBody == nil {
		return nil
	}
	return syntaxLocalMap(n.CompositeSyntaxBody.Locals)
}

// CompositeInputNames returns the input names declared by a composite
// boundary.
func CompositeInputNames(n *Node) map[string]bool {
	out := map[string]bool{}
	if n == nil || n.CompositeSyntaxBody == nil {
		return out
	}
	for _, decl := range n.CompositeSyntaxBody.Inputs {
		out[decl.Name.Name] = true
	}
	return out
}

func compositeInputNames(n *Node) map[string]bool {
	return CompositeInputNames(n)
}

func applyCompositeInputDefaults(n *Node, inputs *evaluatedValue) error {
	if n == nil || n.CompositeSyntaxBody == nil {
		return nil
	}
	cloned := false
	for _, decl := range n.CompositeSyntaxBody.Inputs {
		if _, present := inputs.members[decl.Name.Name]; present || decl.Body == nil {
			continue
		}
		for _, field := range decl.Body.Fields {
			if field.Key.Kind != lang.FieldIdent || field.Key.Name != "default" {
				continue
			}
			value, err := evaluate(field.Value, &EvalContext{})
			if err == nil {
				_, err = value.ordinary()
			}
			if err != nil {
				return diagnostic.Context(fmt.Sprintf("input %q: default", decl.Name.Name), err)
			}
			if !cloned {
				members := make(map[string]*evaluatedValue, len(inputs.members)+1)
				maps.Copy(members, inputs.members)
				inputs.members = members
				cloned = true
			}
			inputs.members[decl.Name.Name] = value
		}
	}
	return nil
}

func compositeConstraints(n *Node) *lang.ArrayLit {
	if n == nil || n.CompositeSyntaxBody == nil {
		return nil
	}
	values := make([]lang.Expr, 0, len(n.CompositeSyntaxBody.Constraints))
	for _, decl := range n.CompositeSyntaxBody.Constraints {
		values = append(values, decl.Value)
	}
	return &lang.ArrayLit{Elements: values}
}

func checkCompositeConstraintValues(n *Node, scope *EvalContext) *lang.ErrorList {
	constraints := compositeConstraints(n)
	if constraints == nil || len(constraints.Elements) == 0 || scope == nil {
		return lang.NewErrorList(0)
	}
	values := make(map[string]any, len(scope.Inputs))
	for name := range compositeInputNames(n) {
		values[name] = nil
	}
	maps.Copy(values, scope.Inputs)
	eval := ConstraintEvaluator(EvalContext{
		Inputs:     values,
		Libraries:  n.Libraries,
		Assets:     scope.Assets,
		AssetCache: scope.AssetCache,
	})
	return lang.CheckPartialConstraints(
		constraints,
		values,
		eval,
		lang.DisplayNodeRelative,
		IsPendingValue,
	)
}

func compositeOutputs(n *Node) []compositeOutputDecl {
	if n == nil || n.CompositeSyntaxBody == nil {
		return nil
	}
	out := make([]compositeOutputDecl, 0, len(n.CompositeSyntaxBody.Outputs))
	for _, decl := range n.CompositeSyntaxBody.Outputs {
		out = append(out, compositeOutputDecl{name: decl.Name.Name, body: decl.Body})
	}
	return out
}

func planCompositeOutputs(n *Node, scope *EvalContext) (map[string]any, error) {
	return evalCompositeOutputDecls(compositeOutputs(n), scope, true)
}

func evalCompositeOutputs(n *Node, scope *EvalContext) (map[string]any, error) {
	return evalCompositeOutputDecls(compositeOutputs(n), scope, false)
}

func evalCompositeOutputDecls(
	outputs []compositeOutputDecl,
	scope *EvalContext,
	deferMissing bool,
) (map[string]any, error) {
	if len(outputs) == 0 {
		return nil, nil
	}
	value, err := evaluateCompositeOutputDecls(outputs, scope)
	if err != nil {
		return nil, err
	}
	if deferMissing {
		return value.displayMap()
	}
	return value.ordinaryMap()
}

func evaluateCompositeOutputDecls(
	outputs []compositeOutputDecl, scope *EvalContext,
) (*evaluatedValue, error) {
	out := make(map[string]*evaluatedValue, len(outputs))
	for _, output := range outputs {
		inner := lang.OutputValueExpr(output.body)
		if inner == nil {
			return nil, fmt.Errorf("composite output %q: missing wrapper", output.name)
		}
		val, err := evaluate(inner, scope)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf(
				"composite output %q", output.name,
			), err)
		}
		out[output.name] = val
	}
	return objectEvaluatedValue(out), nil
}
