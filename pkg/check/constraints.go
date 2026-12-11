package check

import (
	"maps"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

// LiteralConstraints reports cross-field violations that can be decided
// without stack inputs or upstream outputs. Missing required inputs are
// left to the type checker.
func (c *Checker) LiteralConstraints() *lang.ErrorList {
	errs := lang.NewErrorList(0)
	type parsedConstraints struct {
		entries   []lang.ConstraintEntry
		parseErrs *lang.ErrorList
	}
	specCache := map[*runtime.TypeSchema]parsedConstraints{}
	for _, addr := range slices.Sorted(maps.Keys(c.dag.Nodes)) {
		n := c.dag.Nodes[addr]
		if n.IsComposite() {
			checkCompositeLiteralConstraints(errs, n)
			continue
		}
		switch n.Kind {
		case runtime.NodeResource, runtime.NodeDataSource, runtime.NodeAction:
		default:
			continue
		}
		lib := c.libraries[n.Composite][n.Alias]
		if lib == nil || lib.Schema == nil {
			continue
		}
		schema := lib.Schema.ForType(n.Kind, n.Type)
		if schema == nil || len(schema.Constraints) == 0 {
			continue
		}
		values, err := runtime.LiteralConstraintInputs(n.Body, schema.Defaults)
		if err != nil {
			errs.Addf(lang.ErrSchema, n.Body.Span().Start, "%s: %v", n.Address, err)
			continue
		}
		if values == nil {
			continue
		}
		deferMissingRequiredInputs(values, schema)
		parsed, ok := specCache[schema]
		if !ok {
			entries, parseErrs := lang.ParseSpecs(schema.Constraints)
			parsed = parsedConstraints{entries: entries, parseErrs: parseErrs}
			specCache[schema] = parsed
		}
		addLiteralConstraintErrors(errs, n, parsed.parseErrs)
		eval := runtime.ConstraintEvaluator(runtime.EvalContext{Inputs: values})
		for i, entry := range parsed.entries {
			checked := lang.CheckPartialConstraintEntry(
				i, entry, values, eval, lang.DisplayNodeRelative, runtime.IsPendingValue,
			)
			addLiteralConstraintErrors(errs, n, checked)
		}
	}
	return errs
}

func checkCompositeLiteralConstraints(errs *lang.ErrorList, n *runtime.Node) {
	constraints := n.CompositeSyntaxBody.Constraints
	if len(constraints) == 0 {
		return
	}
	values, err := runtime.LiteralConstraintInputs(n.Body, nil)
	if err != nil {
		errs.Addf(lang.ErrSchema, n.Body.Span().Start, "%s: %v", n.Address, err)
		return
	}
	if values == nil {
		return
	}
	defaultScope := &runtime.EvalContext{Libraries: n.Libraries}
	for _, input := range n.CompositeSyntaxBody.Inputs {
		name := input.Name.Name
		if _, ok := values[name]; ok {
			continue
		}
		if defExpr := inputDeclDefaultExpr(input.Body); defExpr != nil {
			val, evalErr := runtime.Eval(defExpr, defaultScope)
			if evalErr == nil {
				values[name] = val
			} else {
				values[name] = runtime.PendingValue{}
			}
			continue
		}
		_, optional, defaulted := syntaxInputType(input)
		if !optional && !defaulted {
			values[name] = runtime.PendingValue{}
		}
	}
	elements := make([]lang.Expr, len(constraints))
	for i, constraint := range constraints {
		elements[i] = constraint.Value
	}
	eval := runtime.ConstraintEvaluator(runtime.EvalContext{Inputs: values, Libraries: n.Libraries})
	checked := lang.CheckPartialConstraints(
		&lang.ArrayLit{Elements: elements}, values, eval, lang.DisplayNodeRelative,
		runtime.IsPendingValue,
	)
	addLiteralConstraintErrors(errs, n, checked)
}

func inputDeclDefaultExpr(body *lang.ObjectLit) lang.Expr {
	if body == nil {
		return nil
	}
	for _, fld := range body.Fields {
		if fld.Key.Kind == lang.FieldIdent && fld.Key.Name == "default" {
			return fld.Value
		}
	}
	return nil
}

func addLiteralConstraintErrors(errs *lang.ErrorList, n *runtime.Node, details *lang.ErrorList) {
	pos := n.Body.Span().Start
	for _, err := range details.Errors() {
		errs.Addf(lang.ErrSchema, pos, "%s: %s", n.Address, err.Msg)
	}
}

func deferMissingRequiredInputs(values map[string]any, schema *runtime.TypeSchema) {
	optionalDefaults := topLevelOptionalDefaults(schema.Defaults)
	for name, t := range schema.Inputs {
		if t.Kind == typecheck.Unknown || t.Kind == typecheck.Optional || optionalDefaults[name] {
			continue
		}
		if _, ok := values[name]; !ok {
			values[name] = runtime.PendingValue{}
		}
	}
}

func topLevelOptionalDefaults(specs []lang.DefaultSpec) map[string]bool {
	out := map[string]bool{}
	for _, s := range specs {
		if !s.Optional {
			continue
		}
		path, ok := strings.CutPrefix(s.Field, "input.")
		if !ok || strings.Contains(path, ".") {
			continue
		}
		out[path] = true
	}
	return out
}
