package runtime

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
)

func evaluateLength(call *lang.Call, scope *EvalContext) (*evaluatedValue, error) {
	if len(call.Args) != 1 {
		return nil, fmt.Errorf("length: expected %s, got %d", argWord(1), len(call.Args))
	}
	arg, err := evaluate(call.Args[0], scope)
	if err != nil {
		return nil, diagnostic.Context("eval: @core.length arg 0", err)
	}
	if arg.isPending() {
		pending := pendingFromValues(arg)
		pending.waitingContext = "eval: @core.length arg 0"
		return pending, nil
	}
	operands := []*evaluatedValue{arg}
	var length int64
	switch arg.kind {
	case valueScalar:
		resolved, err := resolveCoreScalar(scope, "@core.length", 0, arg, operands)
		if err != nil {
			return nil, err
		}
		s, ok := resolved.(string)
		if !ok {
			return nil, coreEvalError(
				"@core.length",
				operands,
				fmt.Errorf(
					"length: argument must be a string, list, or map, got %s",
					lang.TypeMessage(resolved),
				),
			)
		}
		length = int64(utf8.RuneCountInString(s))
	case valueList:
		length = int64(len(arg.elements))
	case valueObject:
		length = int64(len(arg.members))
	default:
		return nil, coreEvalError(
			"@core.length",
			operands,
			fmt.Errorf(
				"length: argument must be a string, list, or map, got %s",
				evaluatedTypeMessage(arg),
			),
		)
	}
	val, err := newEvaluatedValue(length)
	if err != nil {
		return nil, err
	}
	return attachParentMetadata(val, arg.origins, arg.domainOrigins, valueEvalPrereqs(arg)), nil
}

func evaluateHasKey(call *lang.Call, scope *EvalContext) (*evaluatedValue, error) {
	if len(call.Args) != 2 {
		return nil, fmt.Errorf("has-key: expected %s, got %d", argWord(2), len(call.Args))
	}
	coll, err := evaluate(call.Args[0], scope)
	if err != nil {
		return nil, diagnostic.Context("eval: @core.has-key arg 0", err)
	}
	keyVal, err := evaluate(call.Args[1], scope)
	if err != nil {
		return nil, diagnostic.Context("eval: @core.has-key arg 1", err)
	}
	operands := []*evaluatedValue{coll, keyVal}
	if coll.kind == valuePending {
		pending := pendingFromValues(operands...)
		pending.waitingContext = "eval: @core.has-key arg 0"
		return pending, nil
	}
	if keyVal.isPending() {
		pending := pendingFromValues(operands...)
		pending.waitingContext = "eval: @core.has-key arg 1"
		return pending, nil
	}
	if keyVal.kind == valueNull || keyVal.kind == valueAbsent {
		return nil, coreEvalError(
			"@core.has-key", operands, errors.New("has-key: argument 2 must be a string, got null"),
		)
	}
	if keyVal.kind != valueScalar {
		return nil, coreEvalError(
			"@core.has-key",
			operands,
			fmt.Errorf("has-key: argument 2 must be a string, got %s", evaluatedTypeMessage(keyVal)),
		)
	}
	resolvedKey, err := resolveCoreScalar(scope, "@core.has-key", 1, keyVal, operands)
	if err != nil {
		return nil, err
	}
	key, ok := resolvedKey.(string)
	if !ok {
		return nil, coreEvalError(
			"@core.has-key",
			operands,
			fmt.Errorf(
				"has-key: argument 2 must be a string, got %s", lang.TypeMessage(resolvedKey),
			),
		)
	}
	switch coll.kind {
	case valueNull, valueAbsent:
		val, err := newEvaluatedValue(false)
		if err != nil {
			return nil, err
		}
		return attachParentMetadata(
			val,
			mergeOrigins(coll.origins, valueOrigins(keyVal)),
			coll.domainOrigins,
			valueEvalPrereqs(operands...),
		), nil
	case valueObject:
		if coll.pendingDomain && !coll.definiteMembers[key] {
			pending := pendingFromValues(operands...)
			pending.waitingContext = "eval: @core.has-key arg 0"
			return pending, nil
		}
		_, present := coll.members[key]
		val, err := newEvaluatedValue(present)
		if err != nil {
			return nil, err
		}
		domain := coll.domainOrigins
		if coll.definiteMembers[key] {
			domain = nil
		}
		return attachParentMetadata(
			val,
			mergeOrigins(coll.origins, valueOrigins(keyVal)),
			domain,
			valueEvalPrereqs(operands...),
		), nil
	default:
		return nil, coreEvalError(
			"@core.has-key",
			operands,
			fmt.Errorf("has-key: argument must be a map, got %s", evaluatedTypeMessage(coll)),
		)
	}
}

func evaluateLookup(call *lang.Call, scope *EvalContext) (*evaluatedValue, error) {
	if len(call.Args) != 2 {
		return nil, fmt.Errorf("lookup: expected %s, got %d", argWord(2), len(call.Args))
	}
	coll, err := evaluate(call.Args[0], scope)
	if err != nil {
		return nil, diagnostic.Context("eval: @core.lookup arg 0", err)
	}
	keyVal, err := evaluate(call.Args[1], scope)
	if err != nil {
		return nil, diagnostic.Context("eval: @core.lookup arg 1", err)
	}
	operands := []*evaluatedValue{coll, keyVal}
	if coll.kind == valuePending {
		pending := pendingFromValues(operands...)
		pending.waitingContext = "eval: @core.lookup arg 0"
		return pending, nil
	}
	if keyVal.isPending() {
		pending := pendingFromValues(operands...)
		pending.waitingContext = "eval: @core.lookup arg 1"
		return pending, nil
	}
	if coll.kind == valueNull || coll.kind == valueAbsent {
		val := &evaluatedValue{kind: valueNull, lifetimes: lifetimePublic}
		return attachParentMetadata(
			val,
			mergeOrigins(coll.origins, valueOrigins(keyVal)),
			coll.domainOrigins,
			valueEvalPrereqs(operands...),
		), nil
	}
	if keyVal.kind != valueScalar {
		return nil, coreEvalError(
			"@core.lookup", operands, errors.New("lookup: key must be a string or integer"),
		)
	}
	resolvedKey, err := resolveCoreScalar(scope, "@core.lookup", 1, keyVal, operands)
	if err != nil {
		return nil, err
	}
	switch key := resolvedKey.(type) {
	case string:
		if coll.kind != valueObject {
			return nil, coreEvalError(
				"@core.lookup",
				operands,
				fmt.Errorf(
					"eval: cannot navigate into %s at lookup.%s",
					evaluatedTypeMessage(coll), key,
				),
			)
		}
		if coll.pendingDomain && !coll.definiteMembers[key] {
			pending := pendingFromValues(operands...)
			pending.waitingContext = "eval: @core.lookup arg 0"
			return pending, nil
		}
		if member, ok := coll.member(key); ok {
			res := controlledValue(member, keyVal)
			return attachParentMetadata(res, nil, nil, valueEvalPrereqs(coll)), nil
		}
		val := &evaluatedValue{kind: valueNull, lifetimes: lifetimePublic}
		return attachParentMetadata(
			val,
			mergeOrigins(coll.origins, valueOrigins(keyVal)),
			coll.domainOrigins,
			valueEvalPrereqs(operands...),
		), nil
	case int64:
		if coll.kind != valueList {
			return nil, coreEvalError(
				"@core.lookup",
				operands,
				fmt.Errorf(
					"eval: cannot index into %s at lookup[%d]",
					evaluatedTypeMessage(coll), key,
				),
			)
		}
		if coll.pendingDomain {
			pending := pendingFromValues(operands...)
			pending.waitingContext = "eval: @core.lookup arg 0"
			return pending, nil
		}
		if key >= 0 && key < int64(len(coll.elements)) {
			elem, ok := coll.element(int(key))
			if ok {
				res := controlledValue(elem, keyVal)
				return attachParentMetadata(res, nil, nil, valueEvalPrereqs(coll)), nil
			}
		}
		val := &evaluatedValue{kind: valueNull, lifetimes: lifetimePublic}
		return attachParentMetadata(
			val,
			mergeOrigins(coll.origins, valueOrigins(keyVal)),
			coll.domainOrigins,
			valueEvalPrereqs(operands...),
		), nil
	default:
		return nil, coreEvalError(
			"@core.lookup", operands, errors.New("lookup: key must be a string or integer"),
		)
	}
}

func resolveCoreScalar(
	scope *EvalContext, name string, pos int, val *evaluatedValue, operands []*evaluatedValue,
) (any, error) {
	resolved, err := expressionAssetResolver(scope).resolveLeaf(val.scalar, true)
	if err != nil {
		if len(valueOrigins(operands...)) > 0 {
			return nil, fmt.Errorf("eval: %s: temporary argument could not be resolved", name)
		}
		return nil, diagnostic.Context(fmt.Sprintf("eval: %s: arg %d", name, pos), err)
	}
	return resolved, nil
}

func coreEvalError(name string, operands []*evaluatedValue, err error) error {
	if len(valueOrigins(operands...)) > 0 {
		return fmt.Errorf("eval: %s: function failed with temporary arguments", name)
	}
	return err
}
