package runtime

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
)

func evaluate(expr lang.Expr, scope *EvalContext) (*evaluatedValue, error) {
	if scope == nil {
		scope = &EvalContext{}
	}
	value, err := evaluateExpression(expr, scope)
	if err != nil {
		if scope.literalOnly {
			return pendingEvaluatedValue(nil, nil, lifetimePublic), nil
		}
		return nil, err
	}
	return value, nil
}

func evaluateExpression(expr lang.Expr, scope *EvalContext) (*evaluatedValue, error) {
	switch e := expr.(type) {
	case *lang.StringLit:
		return newEvaluatedValue(e.Value)
	case *lang.NumberLit:
		if e.IsFloat {
			return newEvaluatedValue(e.ParsedFloat)
		}
		return newEvaluatedValue(e.ParsedInt)
	case *lang.BoolLit:
		return newEvaluatedValue(e.Value)
	case *lang.NullLit:
		return newEvaluatedValue(nil)
	case *lang.Ident:
		if value, ok := scope.boundValues[e.Name]; ok {
			return value, nil
		}
		if value, ok := scope.Bindings[e.Name]; ok {
			return newEvaluatedValue(value)
		}
		return newEvaluatedValue(e.Name)
	case *lang.ObjectLit:
		return evaluateObjectLit(e, scope)
	case *lang.ArrayLit:
		return evaluateArrayLit(e, scope)
	case *lang.DotPath:
		return evaluatePath(e, scope)
	case *lang.Conditional:
		return evaluateConditional(e, scope)
	case *lang.Infix:
		return evaluateInfix(e, scope)
	case *lang.Prefix:
		return evaluatePrefix(e, scope)
	case *lang.InterpolatedString:
		return evaluateInterpolated(e, scope)
	case *lang.Call:
		return evaluateCall(e, scope)
	case *lang.Comprehension:
		return evaluateComprehension(e, scope)
	default:
		return nil, fmt.Errorf("eval: unsupported expression %T", expr)
	}
}

func evaluateObjectLit(expr *lang.ObjectLit, scope *EvalContext) (*evaluatedValue, error) {
	members := make(map[string]*evaluatedValue, len(expr.Fields))
	for _, field := range expr.Fields {
		if scope.literalOnly && field.Key.Kind == lang.FieldIdent && field.Key.IsMeta() {
			continue
		}
		key := field.Key.Name
		if field.Key.Kind == lang.FieldString {
			key = field.Key.String
		}
		value, err := evaluate(field.Value, scope)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("key %q", key), err)
		}
		members[key] = value
	}
	return objectEvaluatedValue(members), nil
}

func evaluateArrayLit(expr *lang.ArrayLit, scope *EvalContext) (*evaluatedValue, error) {
	elements := make([]*evaluatedValue, len(expr.Elements))
	for i, item := range expr.Elements {
		value, err := evaluate(item, scope)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("index %d", i), err)
		}
		elements[i] = value
	}
	return listEvaluatedValue(elements), nil
}

func evaluateConditional(expr *lang.Conditional, scope *EvalContext) (*evaluatedValue, error) {
	condition, err := evaluate(expr.Cond, scope)
	if err != nil {
		return nil, err
	}
	if condition.isPending() {
		return pendingWithPossibleExpressions(scope, condition, expr.Then, expr.Else), nil
	}
	boolean, ok := condition.scalar.(bool)
	if !ok {
		return nil, fmt.Errorf("eval: if: condition must be a boolean, got %s",
			evaluatedTypeMessage(condition))
	}
	branch := expr.Else
	if boolean {
		branch = expr.Then
	}
	selected, err := evaluate(branch, scope)
	if err != nil {
		return nil, err
	}
	return controlledValue(selected, condition), nil
}

func evaluatePrefix(expr *lang.Prefix, scope *EvalContext) (*evaluatedValue, error) {
	operand, err := evaluate(expr.Expr, scope)
	if err != nil {
		return nil, err
	}
	if operand.isPending() {
		return operand, nil
	}
	var result any
	switch expr.Op {
	case "-":
		switch scalar := operand.scalar.(type) {
		case int64:
			result, err = arithInt("-", 0, scalar)
			if err != nil {
				return nil, err
			}
		case float64:
			result = -scalar
		default:
			return nil, fmt.Errorf("eval: -: operand must be a number, got %s",
				evaluatedTypeMessage(operand))
		}
	case "!":
		boolean, ok := operand.scalar.(bool)
		if !ok {
			return nil, fmt.Errorf("eval: !: operand must be a boolean, got %s",
				evaluatedTypeMessage(operand))
		}
		result = !boolean
	default:
		return nil, fmt.Errorf("eval: unknown prefix operator %q", expr.Op)
	}
	value, err := newEvaluatedValue(result)
	if err != nil {
		return nil, err
	}
	return controlledValue(value, operand), nil
}

func evaluateInterpolated(
	expr *lang.InterpolatedString, scope *EvalContext,
) (*evaluatedValue, error) {
	var text strings.Builder
	var operands []*evaluatedValue
	anyPending := false
	for _, part := range expr.Parts {
		if part.Expr == nil {
			text.WriteString(part.Lit)
			continue
		}
		value, err := evaluate(part.Expr, scope)
		if err != nil {
			return nil, err
		}
		operands = append(operands, value)
		if value.isPending() {
			anyPending = true
			continue
		}
		ordinary, err := value.display()
		if err != nil {
			return nil, err
		}
		rendered, err := interpolatedSlot(ordinary, part.Verb)
		if err != nil {
			return nil, err
		}
		text.WriteString(rendered)
	}
	if anyPending {
		return pendingFromValues(operands...), nil
	}
	value, err := newEvaluatedValue(text.String())
	if err != nil {
		return nil, err
	}
	return controlledValue(value, operands...), nil
}

func evaluateInfix(expr *lang.Infix, scope *EvalContext) (*evaluatedValue, error) {
	left, err := evaluate(expr.Left, scope)
	if err != nil {
		return nil, err
	}
	if left.isPending() && (expr.Op == "&&" || expr.Op == "||" || expr.Op == "??") {
		return pendingWithPossibleExpressions(scope, left, expr.Right), nil
	}
	switch expr.Op {
	case "&&", "||":
		boolean, ok := left.scalar.(bool)
		if !ok {
			return nil, fmt.Errorf("eval: %s: left operand must be a boolean, got %s",
				expr.Op, evaluatedTypeMessage(left))
		}
		if expr.Op == "&&" && !boolean || expr.Op == "||" && boolean {
			return left, nil
		}
	case "??":
		if left.kind != valueNull && left.kind != valueAbsent {
			return left, nil
		}
	}
	right, err := evaluate(expr.Right, scope)
	if err != nil {
		return nil, err
	}
	if left.isPending() || right.isPending() {
		return pendingFromValues(left, right), nil
	}
	var result any
	switch expr.Op {
	case "??":
		return controlledValue(right, left), nil
	case "&&", "||":
		if _, ok := right.scalar.(bool); !ok {
			return nil, fmt.Errorf("eval: %s: right operand must be a boolean, got %s",
				expr.Op, evaluatedTypeMessage(right))
		}
		return controlledValue(right, left), nil
	case "+", "-", "*", "/":
		leftVal, err := left.display()
		if err != nil {
			return nil, err
		}
		rightVal, err := right.display()
		if err != nil {
			return nil, err
		}
		result, err = evalArith(expr.Op, leftVal, rightVal)
		if err != nil {
			return nil, err
		}
	case "<", "<=", ">", ">=":
		leftVal, err := left.display()
		if err != nil {
			return nil, err
		}
		rightVal, err := right.display()
		if err != nil {
			return nil, err
		}
		result, err = evalCmp(expr.Op, leftVal, rightVal)
		if err != nil {
			return nil, err
		}
	case "==", "!=":
		return evaluateEquality(expr.Op, left, right, scope)
	default:
		return nil, fmt.Errorf("eval: unknown operator %q", expr.Op)
	}
	if err != nil {
		return nil, err
	}
	value, err := newEvaluatedValue(result)
	if err != nil {
		return nil, err
	}
	return controlledValue(value, left, right), nil
}

func evaluateEquality(
	op string, left, right *evaluatedValue, scope *EvalContext,
) (*evaluatedValue, error) {
	if scope.partialConstraints {
		leftNull := left.kind == valueNull || left.kind == valueAbsent
		rightNull := right.kind == valueNull || right.kind == valueAbsent
		if leftNull || rightNull {
			equal := leftNull && rightNull
			if op == "!=" {
				equal = !equal
			}
			val, err := newEvaluatedValue(equal)
			if err != nil {
				return nil, err
			}
			return controlledValue(val, left, right), nil
		}
		if left.hasPending() || right.hasPending() {
			return pendingFromValues(left, right), nil
		}
	}
	leftPlain, leftErr := left.knownOrdinary()
	rightPlain, rightErr := right.knownOrdinary()
	if leftErr != nil || rightErr != nil {
		return pendingFromValues(left, right), nil
	}
	resolver := expressionAssetResolver(scope)
	equal, err := equalValues(leftPlain, rightPlain, &resolver)
	if err != nil {
		return nil, diagnostic.Context("eval: "+op, err)
	}
	if op == "!=" {
		equal = !equal
	}
	val, err := newEvaluatedValue(equal)
	if err != nil {
		return nil, err
	}
	return controlledValue(val, left, right), nil
}

func evaluatePath(path *lang.DotPath, scope *EvalContext) (*evaluatedValue, error) {
	value, err := lookupEvaluatedPath(path, scope)
	if err != nil {
		return nil, err
	}
	if value.kind != valuePending || path.Root.Name == "local" || scope.literalOnly {
		return value, nil
	}
	if len(value.displayRefs) > 0 {
		return value, nil
	}
	copied := *value
	copied.displayRefs = []string{pendingNavigationPath(path.Root.Name, path.Segments)}
	return &copied, nil
}

func lookupEvaluatedPath(path *lang.DotPath, scope *EvalContext) (*evaluatedValue, error) {
	if value, ok := scope.boundValues[path.Root.Name]; ok {
		return navigateValue(value, path.Root.Name, path.Segments, scope)
	}
	if value, ok := scope.Bindings[path.Root.Name]; ok {
		root, err := newEvaluatedValue(value)
		if err != nil {
			return nil, err
		}
		return navigateValue(root, path.Root.Name, path.Segments, scope)
	}
	if root := scope.valueRoots[path.Root.Name]; root != nil {
		return navigateValue(root, path.Root.Name, path.Segments, scope)
	}
	var raw any
	switch path.Root.Name {
	case "input":
		if scope.inputValue != nil {
			return navigateValue(scope.inputValue, "input", path.Segments, scope)
		}
		raw = scope.Inputs
	case "resource":
		raw = scope.Resources
	case "data-source":
		raw = scope.Data
	case "action":
		raw = scope.Actions
	case "asset":
		value, err := evalAsset(path, scope)
		if err != nil {
			return nil, err
		}
		return newEvaluatedValue(value)
	case "local":
		if len(path.Segments) == 0 || path.Segments[0].Name == "" {
			return nil, errors.New("eval: local reference needs a name")
		}
		name := path.Segments[0].Name
		if scope.locals == nil {
			return nil, diagnostic.Context(
				fmt.Sprintf("eval: local %q is not declared", name), ErrEvalNotFound,
			)
		}
		value, err := scope.locals.forceValue(name, scope)
		if err != nil {
			return nil, err
		}
		return navigateValue(value, "local."+name, path.Segments[1:], scope)
	case lang.CoreNamespace:
		return nil, fmt.Errorf("eval: %s names functions; call one, e.g. %s.length(...)",
			lang.CoreNamespace, lang.CoreNamespace)
	default:
		return lookupEachPath(path, scope)
	}
	value, err := newEvaluatedValue(raw)
	if err != nil {
		return nil, err
	}
	return navigateValue(value, path.Root.Name, path.Segments, scope)
}

func lookupEachPath(path *lang.DotPath, scope *EvalContext) (*evaluatedValue, error) {
	if !strings.HasPrefix(path.Root.Name, "@") {
		return nil, fmt.Errorf("eval: unknown address root %q", path.Root.Name)
	}
	entry, hasEntry := scope.eachValues[path.Root.Name]
	binding, hasBinding := scope.Each[path.Root.Name]
	if !hasEntry && !hasBinding {
		if path.Root.Name == "@each" {
			return nil, errors.New("eval: @each is only valid inside a @for-each body")
		}
		return nil, fmt.Errorf("eval: %s is not bound; declare it in a chained @for-each",
			path.Root.Name)
	}
	if len(path.Segments) == 0 {
		return nil, fmt.Errorf("eval: %s requires .key or .value", path.Root.Name)
	}
	var value *evaluatedValue
	var err error
	switch path.Segments[0].Name {
	case "key":
		if hasEntry {
			value = entry.key
		} else {
			value, err = newEvaluatedValue(binding.Key)
		}
	case "value":
		if hasEntry {
			value = entry.value
		} else {
			value, err = newEvaluatedValue(binding.Value)
		}
	default:
		return nil, fmt.Errorf("eval: %s.%s: only %s.key and %s.value are valid",
			path.Root.Name, path.Segments[0].Name, path.Root.Name, path.Root.Name)
	}
	if err != nil {
		return nil, err
	}
	return navigateValue(value, path.Root.Name+"."+path.Segments[0].Name,
		path.Segments[1:], scope)
}

func missingValue(path string, scope *EvalContext) *evaluatedValue {
	if scope.literalOnly {
		return pendingEvaluatedValue(nil, nil, lifetimePublic)
	}
	if scope.MissingAsNull {
		return &evaluatedValue{kind: valueAbsent, lifetimes: lifetimePublic}
	}
	display := path
	qualified := path
	if scope.scopeAddress != "" &&
		(strings.HasPrefix(path, "resource.") || strings.HasPrefix(path, "data-source.") ||
			strings.HasPrefix(path, "action.")) {
		qualified = scope.scopeAddress + "/" + path
	}
	prereq := valuePrerequisite{
		address:    qualified,
		view:       scope.view,
		generation: scope.generation,
	}
	lifetimes := lifetimePublic
	var origins []lookupOrigin
	if scope.isNonpersistentAddress(qualified) || scope.isNonpersistentAddress(display) {
		lifetimes = lifetimeTemporary
		origins = []lookupOrigin{{address: qualified, generation: scope.generation}}
	}
	pending := pendingEvaluatedValue([]valuePrerequisite{prereq}, origins, lifetimes)
	pending.displayRefs = []string{display}
	pending.pendingPath = true
	return pending
}

func navigateValue(
	value *evaluatedValue, path string, segments []lang.DotSegment, scope *EvalContext,
) (*evaluatedValue, error) {
	if value.referencePath != "" {
		path = value.referencePath
	}
	for index, segment := range segments {
		if value.kind == valuePending {
			return navigatePending(value, segments[index:], scope)
		}
		if (value.kind == valueNull || value.kind == valueAbsent) &&
			(segment.Guarded || scope.MissingAsNull) {
			return value, nil
		}
		if segment.Splat {
			return navigateSplat(value, path, segments[index+1:], scope)
		}
		var err error
		value, path, err = navigateSegment(value, path, segment, scope)
		if err != nil || value == nil {
			return value, err
		}
		if value.kind == valueAbsent || value.kind == valuePending && len(segments[index+1:]) == 0 {
			return value, nil
		}
	}
	if value.kind == valueObject || value.kind == valueList {
		copied := *value
		copied.referencePath = path
		return copied.scopeSnapshot(), nil
	}
	return value, nil
}

// navigatePending keeps inspecting trailing index expressions on a pending base
// so temporary origins and prerequisites inside index expressions are retained.
func navigatePending(
	value *evaluatedValue, remaining []lang.DotSegment, scope *EvalContext,
) (*evaluatedValue, error) {
	copied := *value
	copied.pendingPrereqs = append([]valuePrerequisite(nil), value.pendingPrereqs...)
	copied.displayRefs = append([]string(nil), value.displayRefs...)
	var extras []*evaluatedValue
	staticPrefix := true
	for _, seg := range remaining {
		if seg.Index != nil {
			selector, err := evaluate(seg.Index, scope)
			if err != nil {
				return nil, err
			}
			extras = append(extras, selector)
			if selector.hasTemporaryOrigin() || selector.isPending() {
				staticPrefix = false
			}
		}
		if copied.pendingPath && staticPrefix {
			for i := range copied.pendingPrereqs {
				copied.pendingPrereqs[i].address = pendingNavigationPath(
					copied.pendingPrereqs[i].address, []lang.DotSegment{seg},
				)
			}
			for i := range copied.displayRefs {
				copied.displayRefs[i] = pendingNavigationPath(
					copied.displayRefs[i], []lang.DotSegment{seg},
				)
			}
		}
	}
	if len(extras) == 0 {
		return &copied, nil
	}
	all := append([]*evaluatedValue{&copied}, extras...)
	result := pendingFromValues(all...)
	result.pendingPath = copied.pendingPath && staticPrefix
	return result, nil
}

func navigateSplat(
	value *evaluatedValue, path string, rest []lang.DotSegment, scope *EvalContext,
) (*evaluatedValue, error) {
	if value.kind != valueList {
		return nil, fmt.Errorf("eval: cannot splat %s at %s",
			evaluatedTypeMessage(value), path+"[*]")
	}
	entries, err := value.entries()
	if err != nil {
		return nil, err
	}
	privateDomain := value.hasTemporaryOrigin()
	elements := make([]*evaluatedValue, len(entries))
	for i, entry := range entries {
		elemPath := fmt.Sprintf("%s[%d]", path, i)
		if privateDomain {
			elemPath = path + "[temporary]"
		}
		selected, err := navigateValue(entry.value, elemPath, rest, scope)
		if err != nil {
			return nil, err
		}
		elements[i] = selected
	}
	out := listEvaluatedValue(elements)
	out.domainOrigins = mergeOrigins(value.origins, value.domainOrigins)
	out.evalPrereqs = mergePrereqs(value.evalPrereqs)
	return out, nil
}

func navigateSegment(
	value *evaluatedValue, path string, segment lang.DotSegment, scope *EvalContext,
) (*evaluatedValue, string, error) {
	key := segment.Name
	var selector *evaluatedValue
	if segment.Index != nil {
		var err error
		selector, err = evaluate(segment.Index, scope)
		if err != nil {
			return nil, path, err
		}
		if selector.isPending() {
			return pendingFromValues(value, selector), path, nil
		}
		if position, ok := selector.scalar.(int64); ok {
			if selector.hasTemporaryOrigin() || value.hasTemporaryOrigin() {
				path += "[temporary]"
			} else {
				path = fmt.Sprintf("%s[%d]", path, position)
			}
			if value.kind != valueList {
				return nil, path, fmt.Errorf("eval: cannot index into %s at %s",
					evaluatedTypeMessage(value), path)
			}
			if value.pendingDomain {
				return pendingFromValues(value, selector), path, nil
			}
			elem, ok := value.element(int(position))
			if !ok {
				if scope.MissingAsNull || scope.literalOnly {
					missing := missingValue(path, scope)
					return controlledValue(missing, selector), path, nil
				}
				return nil, path, fmt.Errorf("eval: %s: %w", path, ErrEvalNotFound)
			}
			if elem.referencePath != "" &&
				!selector.hasTemporaryOrigin() && !value.hasTemporaryOrigin() {
				path = elem.referencePath
			}
			return controlledValue(elem, selector), path, nil
		}
		var ok bool
		key, ok = selector.scalar.(string)
		if !ok {
			return nil, path, fmt.Errorf("eval: index must be a string or integer, got %s",
				evaluatedTypeMessage(selector))
		}
	}
	if selector != nil && selector.hasTemporaryOrigin() || value.hasTemporaryOrigin() {
		path += "[temporary]"
	} else {
		path += "." + key
	}
	if value.kind != valueObject {
		return nil, path, fmt.Errorf("eval: cannot navigate into %s at %s",
			evaluatedTypeMessage(value), path)
	}
	if value.pendingDomain && !value.definiteMembers[key] {
		return pendingFromValues(value, selector), path, nil
	}
	selected, ok := value.member(key)
	if !ok {
		if segment.Index != nil && !value.pendingDomain &&
			!scope.MissingAsNull && !scope.literalOnly &&
			!isNodeRefPath(path) {
			return nil, path, fmt.Errorf("eval: %s: %w", path, ErrEvalNotFound)
		}
		missing := missingValue(path, scope)
		missing = attachParentMetadata(missing, value.origins, value.domainOrigins, value.evalPrereqs)
		return controlledValue(missing, selector), path, nil
	}
	if selected.referencePath != "" &&
		(selector == nil || !selector.hasTemporaryOrigin()) && !value.hasTemporaryOrigin() {
		path = selected.referencePath
	}
	return controlledValue(selected, selector), path, nil
}

func isNodeRefPath(path string) bool {
	return strings.HasPrefix(path, "resource.") ||
		strings.HasPrefix(path, "data-source.") ||
		strings.HasPrefix(path, "action.") ||
		strings.Contains(path, "/resource.") ||
		strings.Contains(path, "/data-source.") ||
		strings.Contains(path, "/action.")
}

func pendingNavigationPath(path string, segments []lang.DotSegment) string {
	for _, segment := range segments {
		if segment.Name != "" {
			path += "." + segment.Name
			continue
		}
		if segment.Splat {
			path += "[*]"
			continue
		}
		switch index := segment.Index.(type) {
		case *lang.StringLit:
			path = instanceAddress(path, index.Value)
		case *lang.NumberLit:
			path += fmt.Sprintf("[%d]", index.ParsedInt)
		default:
			return path
		}
	}
	return path
}

func evaluateCall(call *lang.Call, scope *EvalContext) (*evaluatedValue, error) {
	if call.Library == nil {
		name := ""
		if call.Callee != nil {
			name = call.Callee.Name
		}
		return nil, fmt.Errorf(
			"eval: function %q must be qualified with %s or an imported library, "+
				"e.g. %s.%s(...)",
			name, lang.CoreNamespace, lang.CoreNamespace, name)
	}
	core := call.Library.Name == lang.CoreNamespace
	name := call.Library.Name + "." + call.Func.Name
	fn, err := resolveCallable(call, scope, core)
	if err != nil {
		return nil, err
	}
	if core {
		switch call.Func.Name {
		case "merge":
			return evaluateMerge(call, scope)
		case "length":
			return evaluateLength(call, scope)
		case "has-key":
			return evaluateHasKey(call, scope)
		case "lookup":
			return evaluateLookup(call, scope)
		}
	}
	args := make([]any, len(call.Args))
	operands := make([]*evaluatedValue, len(call.Args))
	pendingArg := -1
	for i, argExpr := range call.Args {
		val, err := evaluate(argExpr, scope)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("eval: %s arg %d", name, i), err)
		}
		operands[i] = val
		if val.isPending() {
			if pendingArg == -1 {
				pendingArg = i
			}
			continue
		}
		args[i], err = val.ordinary()
		if err != nil {
			if errors.Is(err, ErrEvalNotFound) {
				if pendingArg == -1 {
					pendingArg = i
				}
				continue
			}
			return nil, err
		}
	}
	if pendingArg != -1 {
		pending := pendingFromValues(operands...)
		pending.waitingContext = fmt.Sprintf("eval: %s arg %d", name, pendingArg)
		return pending, nil
	}
	resolver := expressionAssetResolver(scope)
	errCtx := "eval: " + name + ":"
	if !core {
		resolver.materializePaths = true
		resolver.catalog = nil
		errCtx = "eval: " + name
	}
	if err := resolver.resolveArgs(args, errCtx); err != nil {
		if len(valueOrigins(operands...)) > 0 {
			return nil, fmt.Errorf("eval: %s: temporary argument could not be resolved", name)
		}
		return nil, err
	}
	result, err := guard("calling "+name, core, func() (any, error) { return fn.Func(args) })
	if !core {
		blameLibrary(err, call.Library.Name)
	}
	if err != nil {
		if len(valueOrigins(operands...)) > 0 {
			return nil, fmt.Errorf("eval: %s: function failed with temporary arguments", name)
		}
		return nil, err
	}
	val, err := newEvaluatedValue(result)
	if err != nil {
		return nil, err
	}
	return controlledValue(val, operands...), nil
}

func resolveCallable(call *lang.Call, scope *EvalContext, core bool) (FunctionType, error) {
	if core {
		fn, ok := coreFunctions[call.Func.Name]
		if !ok {
			return FunctionType{}, fmt.Errorf("eval: %s has no function %q",
				lang.CoreNamespace, call.Func.Name)
		}
		return fn, nil
	}
	library := scope.Libraries[call.Library.Name]
	if library == nil {
		return FunctionType{}, fmt.Errorf("eval: library %q is not imported", call.Library.Name)
	}
	fn, ok := library.Functions[call.Func.Name]
	if !ok {
		return FunctionType{}, fmt.Errorf("eval: library %s has no function %q",
			call.Library.Name, call.Func.Name)
	}
	return fn, nil
}

func evaluateComprehension(
	expr *lang.Comprehension, scope *EvalContext,
) (*evaluatedValue, error) {
	source, err := evaluate(expr.Source, scope)
	if err != nil {
		return nil, err
	}
	if source.isPending() {
		return source, nil
	}
	entries, err := source.entries()
	if err != nil {
		return nil, err
	}
	members := map[string]*evaluatedValue{}
	var groups map[string][]*evaluatedValue
	if expr.Kind == lang.CompMap && expr.Group {
		groups = map[string][]*evaluatedValue{}
	}
	var elements []*evaluatedValue
	membershipOrigins := mergeOrigins(source.origins, source.domainOrigins)
	allOrigins := mergeOrigins(membershipOrigins)
	membershipEvalPrereqs := mergePrereqs(source.evalPrereqs)
	for _, entry := range entries {
		child := *scope
		child.boundValues = maps.Clone(scope.boundValues)
		if child.boundValues == nil {
			child.boundValues = map[string]*evaluatedValue{}
		}
		switch len(expr.Names) {
		case 1:
			child.boundValues[expr.Names[0]] = entry.value
		case 2:
			child.boundValues[expr.Names[0]] = entry.key
			child.boundValues[expr.Names[1]] = entry.value
		}
		if expr.Filter != nil {
			filter, err := evaluate(expr.Filter, &child)
			if err != nil {
				return nil, err
			}
			membershipOrigins = mergeOrigins(membershipOrigins, valueOrigins(filter))
			allOrigins = mergeOrigins(allOrigins, membershipOrigins)
			membershipEvalPrereqs = mergePrereqs(membershipEvalPrereqs, valueEvalPrereqs(filter))
			if filter.isPending() {
				pending := pendingFromValues(source, filter)
				pending.origins = mergeOrigins(pending.origins, allOrigins)
				if len(pending.origins) > 0 {
					pending.lifetimes |= lifetimeTemporary
				}
				return pending, nil
			}
			keep, ok := filter.scalar.(bool)
			if !ok {
				return nil, fmt.Errorf("eval: comprehension filter must be a boolean, got %s",
					evaluatedTypeMessage(filter))
			}
			if !keep {
				continue
			}
		}
		var keyVal *evaluatedValue
		if expr.Kind == lang.CompMap {
			keyVal, err = evaluate(expr.Key, &child)
			if err != nil {
				return nil, err
			}
			membershipOrigins = mergeOrigins(membershipOrigins, valueOrigins(keyVal))
			allOrigins = mergeOrigins(allOrigins, membershipOrigins)
			membershipEvalPrereqs = mergePrereqs(membershipEvalPrereqs, valueEvalPrereqs(keyVal))
			if keyVal.isPending() {
				pending := pendingFromValues(source, keyVal)
				pending.origins = mergeOrigins(pending.origins, allOrigins)
				if len(pending.origins) > 0 {
					pending.lifetimes |= lifetimeTemporary
				}
				return pending, nil
			}
			if _, ok := keyVal.scalar.(string); !ok {
				return nil, fmt.Errorf("eval: comprehension key must be a string, got %s",
					evaluatedTypeMessage(keyVal))
			}
		}
		val, err := evaluate(expr.Value, &child)
		if err != nil {
			return nil, err
		}
		allOrigins = mergeOrigins(allOrigins, valueOrigins(val))
		if expr.Kind == lang.CompMap {
			name := keyVal.scalar.(string)
			if expr.Group {
				groups[name] = append(groups[name], val)
			} else {
				if _, dup := members[name]; dup {
					if keyVal.hasTemporaryOrigin() || len(valueOrigins(keyVal)) > 0 {
						return nil, errors.New("eval: comprehension produced duplicate temporary keys")
					}
					return nil, fmt.Errorf(
						"eval: comprehension produced duplicate key %q; use ... to group", name)
				}
				members[name] = val
			}
		} else {
			elements = append(elements, val)
		}
	}
	var result *evaluatedValue
	if expr.Kind == lang.CompMap {
		if expr.Group {
			members = make(map[string]*evaluatedValue, len(groups))
			for name, group := range groups {
				members[name] = listEvaluatedValue(group)
			}
		}
		result = objectEvaluatedValue(members)
	} else {
		result = listEvaluatedValue(elements)
	}
	result.domainOrigins = membershipOrigins
	result.evalPrereqs = membershipEvalPrereqs
	return result, nil
}

func evaluatedTypeMessage(value *evaluatedValue) string {
	ordinary, err := value.display()
	if err != nil {
		return "unknown"
	}
	return lang.TypeMessage(ordinary)
}

func pendingFromValues(values ...*evaluatedValue) *evaluatedValue {
	var lifetimes valueLifetime
	var displayRefs []string
	definitelyTemporary := false
	for _, value := range values {
		if value == nil {
			continue
		}
		if (!value.isPending() && value.hasTemporaryOrigin()) ||
			(value.isPending() && value.lifetimes == lifetimeTemporary) {
			definitelyTemporary = true
		}
		lifetimes |= possibleValueLifetimes(value)
		displayRefs = append(displayRefs, pendingDisplayReferences(value)...)
	}
	if definitelyTemporary {
		lifetimes = lifetimeTemporary
	} else if lifetimes == 0 {
		lifetimes = lifetimePublic
	}
	pendingPrereqs := valuePendingPrereqs(values...)
	evalPrereqs := valueEvalPrereqs(values...)
	if len(pendingPrereqs) == 0 && len(evalPrereqs) > 0 {
		pendingPrereqs = append([]valuePrerequisite(nil), evalPrereqs...)
	}
	result := pendingEvaluatedValue(
		pendingPrereqs, valueOrigins(values...), lifetimes,
	)
	result.evalPrereqs = evalPrereqs
	result.displayRefs = dedupe(displayRefs)
	return result
}

func (scope *EvalContext) isNonpersistentAddress(addr string) bool {
	if scope == nil || len(scope.nonpersistentLookups) == 0 {
		return false
	}
	if scope.nonpersistentLookups[addr] {
		return true
	}
	decl := declarationAddress(addr)
	return scope.nonpersistentLookups[decl]
}
