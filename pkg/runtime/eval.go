package runtime

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"strconv"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
)

// ErrEvalNotFound is returned by Eval when an address or field cannot
// be resolved in the current scope.
var ErrEvalNotFound = errors.New("not found")

// EvalContext provides the values that addresses resolve against. Inputs
// is the validated inputs map. Resources, Data, and Actions hold the outputs
// of nodes that have already executed, indexed by source address path.
// Libraries is the import table for alias.func calls; Bindings holds
// comprehension-bound names.
type EvalContext struct {
	inputValue           *evaluatedValue
	callerInputValue     *evaluatedValue
	boundValues          map[string]*evaluatedValue
	eachValues           map[string]evaluatedEntry
	valueRoots           map[string]*evaluatedValue
	repeated             map[string]bool
	scopeAddress         string
	operation            *operationContext
	view                 string
	generation           uint64
	literalOnly          bool
	localStack           map[string]bool
	nonpersistentLookups map[string]bool

	Inputs     map[string]any
	Resources  map[string]any
	Data       map[string]any
	Actions    map[string]any
	Libraries  map[string]*Library
	Bindings   map[string]any
	Assets     *asset.Set
	AssetCache *asset.Cache

	Each map[string]lang.EachValue

	// MissingAsNull makes path navigation yield null instead of
	// ErrEvalNotFound when a key is absent or a parent is null.
	MissingAsNull bool

	// partialConstraints lets constraint expressions inspect known parts of
	// collections that contain pending values.
	partialConstraints bool

	locals *localScope
}

// Eval evaluates an expression and returns ordinary Go values.
func Eval(e lang.Expr, ctx *EvalContext) (any, error) {
	value, err := evaluate(e, ctx)
	if err != nil {
		return nil, err
	}
	if ctx != nil && ctx.partialConstraints {
		if value.isPending() {
			return nil, lang.ErrConstraintPending
		}
		return value.display()
	}
	return value.ordinary()
}

func interpolatedSlot(v any, verb string) (string, error) {
	switch v.(type) {
	case nil:
		return "", fmt.Errorf("eval: interpolation slot is null")
	case []any, map[string]any:
		return "", fmt.Errorf(
			"eval: interpolation slot must be a scalar, got %s", lang.TypeMessage(v))
	}
	if verb != "" {
		return fmt.Sprintf(verb, v), nil
	}
	return renderScalar(v), nil
}

func renderScalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func evalArith(op string, a, b any) (any, error) {
	if op == "+" {
		as, aStr := a.(string)
		bs, bStr := b.(string)
		if aStr && bStr {
			return as + bs, nil
		}
	}
	if ai, ok := a.(int64); ok {
		if bi, ok := b.(int64); ok {
			return arithInt(op, ai, bi)
		}
	}
	af, aOK := numericFloat(a)
	bf, bOK := numericFloat(b)
	if !aOK || !bOK {
		if op == "+" {
			return nil, fmt.Errorf(
				"eval: +: operands must both be numbers or both be strings, got %s and %s",
				lang.TypeMessage(a), lang.TypeMessage(b))
		}
		return nil, fmt.Errorf(
			"eval: %s: operands must be numbers, got %s and %s",
			op, lang.TypeMessage(a), lang.TypeMessage(b))
	}
	return arithFloat(op, af, bf)
}

func addOverflows(a, b int64) bool {
	return b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b
}

func arithInt(op string, a, b int64) (any, error) {
	switch op {
	case "+":
		if addOverflows(a, b) {
			break
		}
		return a + b, nil
	case "-":
		if b > 0 && a < math.MinInt64+b || b < 0 && a > math.MaxInt64+b {
			break
		}
		return a - b, nil
	case "*":
		if a == math.MinInt64 && b == -1 {
			break
		}
		product := a * b
		if b != 0 && product/b != a {
			break
		}
		return product, nil
	case "/":
		if b == 0 {
			return nil, fmt.Errorf("eval: division by zero")
		}
		if a == math.MinInt64 && b == -1 {
			break
		}
		return a / b, nil
	default:
		return nil, fmt.Errorf("eval: unknown arithmetic operator %q", op)
	}
	return nil, errors.New("eval: integer overflow")
}

func arithFloat(op string, a, b float64) (any, error) {
	var res float64
	switch op {
	case "+":
		res = a + b
	case "-":
		res = a - b
	case "*":
		res = a * b
	case "/":
		if b == 0 {
			return nil, fmt.Errorf("eval: division by zero")
		}
		res = a / b
	default:
		return nil, fmt.Errorf("eval: unknown arithmetic operator %q", op)
	}
	if math.IsNaN(res) || math.IsInf(res, 0) {
		return nil, errors.New("eval: numeric overflow")
	}
	return res, nil
}

func evalCmp(op string, a, b any) (any, error) {
	if c, ok := numericCmp(a, b); ok {
		switch op {
		case "<":
			return c < 0, nil
		case "<=":
			return c <= 0, nil
		case ">":
			return c > 0, nil
		case ">=":
			return c >= 0, nil
		}
	}
	if as, aok := a.(string); aok {
		if bs, bok := b.(string); bok {
			switch op {
			case "<":
				return as < bs, nil
			case "<=":
				return as <= bs, nil
			case ">":
				return as > bs, nil
			case ">=":
				return as >= bs, nil
			}
		}
	}
	return nil, fmt.Errorf(
		"eval: %s: operands must be numbers or strings, got %s and %s",
		op, lang.TypeMessage(a), lang.TypeMessage(b))
}

func numericCmp(a, b any) (int, bool) {
	ai, aInt := a.(int64)
	bi, bInt := b.(int64)
	if aInt && bInt {
		return cmp.Compare(ai, bi), true
	}
	af, aFloat := a.(float64)
	bf, bFloat := b.(float64)
	switch {
	case aInt && bFloat:
		return lang.CompareIntFloat(ai, bf), true
	case aFloat && bInt:
		return -lang.CompareIntFloat(bi, af), true
	case aFloat && bFloat:
		return cmp.Compare(af, bf), true
	default:
		return 0, false
	}
}

func numericFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func evalAsset(path *lang.DotPath, ctx *EvalContext) (any, error) {
	if len(path.Segments) == 0 || path.Segments[0].Name == "" {
		return nil, fmt.Errorf("eval: asset requires a name")
	}
	name := path.Segments[0].Name
	object := "asset." + name
	if ctx == nil || ctx.Assets == nil {
		return nil, fmt.Errorf(
			"eval: %s: no asset set is available in this scope",
			object,
		)
	}

	internalPath := ""
	rest := path.Segments[1:]
	if len(rest) > 0 && rest[0].Index != nil {
		literal, ok := rest[0].Index.(*lang.StringLit)
		if !ok {
			return nil, fmt.Errorf(
				"eval: %s: internal entry selection must be a string literal",
				object,
			)
		}
		internalPath = literal.Value
		object += "['" + internalPath + "']"
		rest = rest[1:]
	}

	value, err := ctx.Assets.Value(name, internalPath)
	if err != nil {
		return nil, fmt.Errorf("eval: %s: %w", object, err)
	}
	if len(rest) == 0 {
		return value, nil
	}
	if len(rest) != 1 ||
		rest[0].Name == "" ||
		rest[0].Index != nil ||
		rest[0].Splat ||
		rest[0].Guarded {
		return nil, fmt.Errorf("eval: %s: invalid asset reference", object)
	}
	switch rest[0].Name {
	case "path":
		return value.Path, nil
	case "content":
		return value.Content, nil
	case "content-sha256":
		return value.ContentSHA256, nil
	case "mode":
		return value.Mode, nil
	default:
		return nil, fmt.Errorf(
			"eval: %s: unknown asset attribute %q",
			object,
			rest[0].Name,
		)
	}
}

func mapStep(cur any, key, path string) (any, string, error) {
	path = path + "." + key
	m, ok := cur.(map[string]any)
	if !ok {
		return nil, path, fmt.Errorf(
			"eval: cannot navigate into %s at %s", lang.TypeMessage(cur), path)
	}
	next, exists := m[key]
	if !exists {
		return nil, path, diagnostic.Context("eval: "+path, ErrEvalNotFound)
	}
	return next, path, nil
}

func indexElement(cur any, i int64, path string) (any, string, error) {
	path = fmt.Sprintf("%s[%d]", path, i)
	lst, ok := cur.([]any)
	if !ok {
		return nil, path, fmt.Errorf(
			"eval: cannot index into %s at %s", lang.TypeMessage(cur), path)
	}
	if i < 0 || i >= int64(len(lst)) {
		return nil, path, diagnostic.Context("eval: "+path, ErrEvalNotFound)
	}
	return lst[i], path, nil
}

// ApplyBindings copies iteration bindings onto ctx for constraint evaluation.
func ApplyBindings(ctx *EvalContext, binds []lang.EachBinding) {
	if len(binds) == 0 {
		return
	}
	merged := make(map[string]lang.EachValue, len(ctx.Each)+len(binds))
	maps.Copy(merged, ctx.Each)
	for _, b := range binds {
		merged[b.Name] = lang.EachValue{Key: b.Key, Value: b.Value}
	}
	ctx.Each = merged
}

// ConstraintEvaluator lets predicates inspect known parts of inputs. Missing
// optional fields read as null, and pending values defer the predicate.
func ConstraintEvaluator(scope EvalContext) lang.ConstraintEvalFunc {
	scope.MissingAsNull = true
	scope.partialConstraints = true
	return func(expr lang.Expr, binds []lang.EachBinding) (any, error) {
		ctx := scope
		ApplyBindings(&ctx, binds)
		value, err := Eval(expr, &ctx)
		if errors.Is(err, ErrEvalNotFound) {
			return nil, nil
		}
		return value, err
	}
}
