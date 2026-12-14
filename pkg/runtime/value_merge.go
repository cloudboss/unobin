package runtime

import (
	"fmt"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
)

func evaluateMerge(call *lang.Call, scope *EvalContext) (*evaluatedValue, error) {
	result := objectEvaluatedValue(map[string]*evaluatedValue{})
	result.definiteMembers = map[string]bool{}
	var operands []*evaluatedValue
	var domainOrigins []lookupOrigin
	for index, expression := range call.Args {
		operand, err := evaluate(expression, scope)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("eval: @core.merge arg %d", index), err)
		}
		operands = append(operands, operand)
		domainOrigins = mergeOrigins(domainOrigins, operand.origins, operand.domainOrigins)
		if operand.isPending() || operand.hasTemporaryOrigin() {
			clear(result.definiteMembers)
		}
		if operand.kind == valueNull || operand.kind == valueAbsent {
			continue
		}
		if operand.kind == valuePending {
			result.pendingDomain = true
			result.pendingPrereqs = mergePrereqs(result.pendingPrereqs, operand.pendingPrereqs)
			result.displayRefs = dedupe(
				append(result.displayRefs, pendingDisplayReferences(operand)...),
			)
			domainOrigins = mergeOrigins(domainOrigins, valueOrigins(operand))
			continue
		}
		if operand.kind != valueObject {
			return nil, fmt.Errorf("eval: @core.merge: argument %d must be an object, got %s",
				index+1, evaluatedTypeMessage(operand))
		}
		for name := range operand.members {
			member, _ := operand.member(name)
			result.members[name] = member
			result.definiteMembers[name] = len(operand.origins) == 0 &&
				(len(operand.domainOrigins) == 0 || operand.definiteMembers[name]) &&
				(!operand.pendingDomain || operand.definiteMembers[name])
		}
		if operand.pendingDomain {
			result.pendingDomain = true
			result.pendingPrereqs = mergePrereqs(result.pendingPrereqs, operand.pendingPrereqs)
			result.displayRefs = dedupe(
				append(result.displayRefs, pendingDisplayReferences(operand)...),
			)
		}
	}
	result.domainOrigins = domainOrigins
	result.evalPrereqs = valueEvalPrereqs(operands...)
	if result.pendingDomain {
		var lifetimes valueLifetime
		for _, operand := range operands {
			lifetimes |= possibleValueLifetimes(operand)
		}
		if lifetimes == 0 {
			lifetimes = lifetimePublic
		}
		result.lifetimes = lifetimes
	}
	return result, nil
}

func possibleValueLifetimes(value *evaluatedValue) valueLifetime {
	if value == nil {
		return 0
	}
	if value.kind == valuePending || value.pendingDomain {
		lifetimes := value.lifetimes
		for _, child := range value.members {
			lifetimes |= possibleValueLifetimes(child)
		}
		return lifetimes
	}
	if value.hasTemporaryOrigin() {
		return lifetimeTemporary
	}
	lifetimes := lifetimePublic
	for _, child := range value.members {
		lifetimes |= possibleValueLifetimes(child)
	}
	for _, child := range value.elements {
		lifetimes |= possibleValueLifetimes(child)
	}
	return lifetimes
}

func pendingWithPossibleExpressions(
	scope *EvalContext, control *evaluatedValue, exprs ...lang.Expr,
) *evaluatedValue {
	result := pendingFromValues(control)
	for _, expr := range exprs {
		origins, lifetimes := possibleExpressionOrigins(expr, scope)
		if len(origins) > 0 {
			result.origins = mergeOrigins(result.origins, origins)
		}
		result.lifetimes |= lifetimes
	}
	return result
}

func possibleExpressionOrigins(
	expr lang.Expr, scope *EvalContext,
) ([]lookupOrigin, valueLifetime) {
	var values []*evaluatedValue
	var origins []lookupOrigin
	var lifetimes valueLifetime
	var locals map[string]lang.Expr
	if scope != nil && scope.locals != nil {
		locals = scope.locals.exprs
	}
	walkExpandingLocals(expr, locals, func(path *lang.DotPath) {
		if scope != nil && path.Root.Name == "data-source" && len(path.Segments) > 0 &&
			path.Segments[0].Name != "" {
			ref := "data-source." + path.Segments[0].Name
			qualified := ref
			if scope.scopeAddress != "" {
				qualified = scope.scopeAddress + "/" + ref
			}
			if scope.isNonpersistentAddress(qualified) || scope.isNonpersistentAddress(ref) {
				origins = append(origins, lookupOrigin{
					address: qualified, generation: scope.generation,
				})
				lifetimes |= lifetimeTemporary
			}
		}
		if scope == nil {
			return
		}
		value, ok := scope.boundValues[path.Root.Name]
		if !ok {
			if path.Root.Name == "input" {
				value = scope.inputValue
			} else if entry, hasEach := scope.eachValues[path.Root.Name]; hasEach {
				value = objectEvaluatedValue(map[string]*evaluatedValue{
					"key":   entry.key,
					"value": entry.value,
				})
			} else if ev, hasEach := scope.Each[path.Root.Name]; hasEach {
				eachMap := map[string]any{"key": ev.Key, "value": ev.Value}
				value, _ = newEvaluatedValue(eachMap)
			} else if root := scope.valueRoots[path.Root.Name]; root != nil {
				value = root
			}
		}
		for _, segment := range path.Segments {
			if value == nil {
				break
			}
			if value.hasTemporaryOrigin() {
				origins = append(origins, value.origins...)
				origins = append(origins, value.domainOrigins...)
				lifetimes |= lifetimeTemporary
			}
			if value.isPending() {
				lifetimes |= value.lifetimes
			}
			key := segment.Name
			text, literal := segment.Index.(*lang.StringLit)
			if literal {
				key = text.Value
			}
			if (key != "" || literal) && value.kind == valueObject {
				value = value.members[key]
				continue
			}
			if idx, ok := segment.Index.(*lang.NumberLit); ok && !idx.IsFloat &&
				value.kind == valueList && idx.ParsedInt >= 0 &&
				idx.ParsedInt < int64(len(value.elements)) {
				value = value.elements[idx.ParsedInt]
				continue
			}
			break
		}
		if value != nil {
			values = append(values, value)
		}
	})
	if scope != nil {
		lang.Walk(expr, func(node lang.Expr) {
			if id, ok := node.(*lang.Ident); ok {
				if v := scope.boundValues[id.Name]; v != nil {
					values = append(values, v)
				}
			}
		})
	}
	origins = mergeOrigins(origins, valueOrigins(values...))
	for _, v := range values {
		lifetimes |= possibleValueLifetimes(v)
	}
	if len(origins) > 0 {
		lifetimes |= lifetimeTemporary
	}
	if lifetimes == 0 {
		lifetimes = lifetimePublic
	}
	return origins, lifetimes
}
