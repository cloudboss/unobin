package runtime

import (
	"fmt"
	"maps"
	"sync"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
)

type localValueKey struct {
	name       string
	operation  *operationContext
	view       string
	generation uint64
}

type localScope struct {
	exprs  map[string]lang.Expr
	values map[localValueKey]*evaluatedValue
	mu     sync.Mutex
}

func newLocalScope(block *lang.ObjectLit) *localScope {
	return newLocalScopeFromMap(lang.FieldMap(block))
}

func newLocalScopeFromMap(exprs map[string]lang.Expr) *localScope {
	if exprs == nil {
		exprs = map[string]lang.Expr{}
	}
	return &localScope{
		exprs:  maps.Clone(exprs),
		values: map[localValueKey]*evaluatedValue{},
	}
}

func localsBlock(f *lang.File) *lang.ObjectLit {
	return lang.TopLevelBlock(f, "locals")
}

// NewEvalContext returns an EvalContext whose local references resolve
// against f's locals block.
func NewEvalContext(f *lang.File) *EvalContext {
	return &EvalContext{locals: newLocalScope(localsBlock(f))}
}

// NewEvalContextFromLocals returns an EvalContext whose local references
// resolve against exprs.
func NewEvalContextFromLocals(exprs map[string]lang.Expr) *EvalContext {
	return &EvalContext{locals: newLocalScopeFromMap(exprs)}
}

func (e *Executor) rootLocalExprs() map[string]lang.Expr {
	if e == nil || e.SyntaxSource == nil {
		return nil
	}
	return syntaxLocalMap(e.SyntaxSource.Locals)
}

func (e *Executor) rootLocalScope() *localScope {
	return newLocalScopeFromMap(e.rootLocalExprs())
}

func (ls *localScope) invalidate() {
	if ls == nil {
		return
	}
	ls.mu.Lock()
	clear(ls.values)
	ls.mu.Unlock()
}

func (ls *localScope) forceValue(name string, ctx *EvalContext) (*evaluatedValue, error) {
	cacheable := !ctx.literalOnly && !ctx.MissingAsNull && !ctx.partialConstraints
	key := localValueKey{
		name:       name,
		operation:  ctx.operation,
		view:       ctx.view,
		generation: ctx.generation,
	}
	if cacheable {
		ls.mu.Lock()
		v, cached := ls.values[key]
		ls.mu.Unlock()
		if cached {
			return v, nil
		}
	}
	expr, ok := ls.exprs[name]
	if !ok {
		return nil, diagnostic.Context(
			fmt.Sprintf("eval: local %q is not declared", name), ErrEvalNotFound,
		)
	}
	if ctx.localStack[name] {
		return nil, fmt.Errorf("eval: local %q refers to itself through a cycle", name)
	}
	child := *ctx
	child.boundValues = nil
	child.eachValues = nil
	child.Bindings = nil
	child.Each = nil
	child.localStack = maps.Clone(ctx.localStack)
	if child.localStack == nil {
		child.localStack = map[string]bool{}
	}
	child.localStack[name] = true
	v, err := evaluate(expr, &child)
	if err != nil {
		return nil, err
	}
	if cacheable && !v.hasPending() && len(valueEvalPrereqs(v)) == 0 {
		ls.mu.Lock()
		ls.values[key] = v
		ls.mu.Unlock()
	}
	return v, nil
}
