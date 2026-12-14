package runtime

import (
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/lang"
)

func evalTestFixture(
	t *testing.T, inputs *evaluatedValue,
) (*EvalContext, map[string]lang.Expr, *atomic.Int64) {
	t.Helper()
	calls := &atomic.Int64{}
	libs := map[string]*Library{"example": {
		Functions: map[string]FunctionType{
			"next": {Func: func([]any) (any, error) {
				return fmt.Sprintf("call-%d", calls.Add(1)), nil
			}},
		},
	}}
	source := ubtest.ReadValidFixture(t, "testdata/ub/evaluated-values", "expressions")
	body := syntaxFactoryBody(t, source)
	exec := &Executor{Libraries: libs, SyntaxSource: &body}
	scope, err := exec.newEvalScope(nil, nil)
	require.NoError(t, err)
	scope.inputValue = inputs
	return scope, syntaxLocalMap(body.Locals), calls
}

func TestUnifiedEvaluatorKnownAndSinglePassPlanBody(t *testing.T) {
	inputs, err := newEvaluatedValue(map[string]any{
		"choose": true, "name": "first", "items": []any{"a", "b"},
	})
	require.NoError(t, err)
	scope, exprs, calls := evalTestFixture(t, inputs)

	val, err := evaluate(exprs["value"], scope)
	require.NoError(t, err)
	got, err := val.ordinary()
	require.NoError(t, err)
	want := map[string]any{
		"integer": int64(9007199254740994), "float": float64(2.5),
		"negative-zero": math.Copysign(0, -1), "selected": "first",
		"items": []any{
			map[string]any{"name": "a", "scope": "first"},
			map[string]any{"name": "b", "scope": "first"},
		},
		"memo": []any{"call-1", "call-1"},
	}
	require.Equal(t, want, got)
	require.True(t, math.Signbit(got.(map[string]any)["negative-zero"].(float64)))
	require.Equal(t, int64(1), calls.Load())

	// planEvalBody evaluates a partially pending body once without retrying functions.
	planScope, planExprs, planCalls := evalTestFixture(t, inputs)
	display, unresolved, err := planEvalBody(planExprs["pending-body"], planScope)
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"values": []any{"call-1", PendingValue{Refs: []string{"resource.service.id"}}},
	}, display)
	require.Equal(t, map[string][]string{"values": {"resource.service.id"}}, unresolved)
	require.Equal(t, int64(1), planCalls.Load())
}

func TestEvaluatorHandlesPendingTemporaryOriginsAndRedaction(t *testing.T) {
	origin := lookupOrigin{address: "data-source.session", binding: "example.lookup"}
	secret, err := newEvaluatedValue("secret-token")
	require.NoError(t, err)
	secret = secret.withOrigins(origin)

	privateList, err := newEvaluatedValue([]any{"secret-dup", "secret-dup"})
	require.NoError(t, err)
	privateList = privateList.withOrigins(origin)

	privateObj, err := newEvaluatedValue(map[string]any{"secret-k": "secret-v"})
	require.NoError(t, err)
	privateObj = privateObj.withOrigins(origin)

	region, err := newEvaluatedValue("east")
	require.NoError(t, err)
	choose, err := newEvaluatedValue(true)
	require.NoError(t, err)

	inputs := objectEvaluatedValue(map[string]*evaluatedValue{
		"secret": secret, "private-list": privateList, "private-object": privateObj,
		"region": region, "choose": choose,
	})
	scope, exprs, _ := evalTestFixture(t, inputs)
	scope.nonpersistentLookups = map[string]bool{"data-source.session": true}

	t.Run("pending conditional detects unseeded unsaved lookup", func(t *testing.T) {
		val, err := evaluate(exprs["pending-cond"], scope)
		require.NoError(t, err)
		require.True(t, val.isPending())
		require.Equal(t, lifetimePublic|lifetimeTemporary, val.lifetimes)
		require.NotEmpty(t, valueOrigins(val))
	})

	t.Run("pending base still tracks temporary index", func(t *testing.T) {
		val, err := evaluate(exprs["pending-index-temp"], scope)
		require.NoError(t, err)
		require.True(t, val.isPending())
		require.NotZero(t, val.lifetimes&lifetimeTemporary)
		require.Equal(t, []lookupOrigin{origin}, valueOrigins(val))
	})

	t.Run("pending merge preserves temporary child lifetimes", func(t *testing.T) {
		val, err := evaluate(exprs["pending-merge-secret"], scope)
		require.NoError(t, err)
		require.True(t, val.isPending())
		require.Equal(t, lifetimePublic|lifetimeTemporary, val.lifetimes)
	})

	t.Run("merge keeps eager evalPrereqs separate from pending", func(t *testing.T) {
		for _, name := range []string{"pending-merge-add", "pending-merge-eq", "pending-merge-if"} {
			val, err := evaluate(exprs[name], scope)
			require.NoError(t, err)
			require.False(t, val.isPending(), name)
			require.Equal(t, []valuePrerequisite{{address: "resource.service.id"}},
				valueEvalPrereqs(val), name)
			_, err = val.ordinary()
			require.ErrorIs(t, err, ErrEvalNotFound, name)
		}
		sel, err := evaluate(exprs["pending-merge-domain-selected"], scope)
		require.NoError(t, err)
		require.False(t, sel.isPending())
		require.Equal(t, "east", sel.scalar)
	})

	t.Run("conditional merge preserves public sibling and temporary sibling", func(t *testing.T) {
		val, err := evaluate(exprs["conditional-merge"], scope)
		require.NoError(t, err)
		name, ok := val.member("name")
		require.True(t, ok)
		require.Empty(t, valueOrigins(name))
		require.Equal(t, "east", name.scalar)
		token, ok := val.member("token")
		require.True(t, ok)
		require.Equal(t, []lookupOrigin{origin}, valueOrigins(token))
	})

	t.Run("comprehension and splat redact private keys and values", func(t *testing.T) {
		for _, name := range []string{"private-dup-key", "private-comp-err", "private-splat-err"} {
			_, err := evaluate(exprs[name], scope)
			require.Error(t, err, name)
			require.NotContains(t, err.Error(), "secret", name)
		}
	})
}

func TestEvalContextReadsDirectResourcesWhenUnseeded(t *testing.T) {
	exec := &Executor{}
	scope, err := exec.newEvalScope(nil, nil)
	require.NoError(t, err)
	scope.Resources["service"] = map[string]any{"id": "direct-id"}
	expr, err := lang.ParseExpr("test", []byte("resource.service.id"))
	require.NoError(t, err)
	val, err := evaluate(expr, scope)
	require.NoError(t, err)
	got, err := val.ordinary()
	require.NoError(t, err)
	require.Equal(t, "direct-id", got)
}

func TestEvaluateIntegerLimits(t *testing.T) {
	ubtest.Run(t, "testdata/ub/integer-limits", func(_ string, src []byte) (string, []string) {
		body := syntaxFactoryBody(t, string(src))
		var values strings.Builder
		var diags []string
		for _, local := range body.Locals {
			got, err := Eval(local.Value, &EvalContext{})
			if err != nil {
				diags = append(diags, local.Name.Name+" "+err.Error())
				continue
			}
			fmt.Fprintf(&values, "%s %T %v\n", local.Name.Name, got, got)
		}
		return values.String(), diags
	})
}

func TestReferencePathPropagation(t *testing.T) {
	localsSrc := map[string]string{
		"wrapped": "{ first: resource.cluster }",
		"plain":   "{ a: { x: 'hi' } }",
	}
	localExprs := make(map[string]lang.Expr, len(localsSrc))
	for name, raw := range localsSrc {
		expr, err := lang.ParseExpr(name, []byte(raw))
		require.NoError(t, err)
		localExprs[name] = expr
	}
	scope := NewEvalContextFromLocals(localExprs)
	scope.Resources = map[string]any{}
	scope.repeated = map[string]bool{"resource.subnets": true}
	require.NoError(t, seedScopeValue(
		scope, NodeResource, "resource.subnets", "a", map[string]any{"cidr": "10.0.1.0/24"},
	))
	require.NoError(t, seedScopeValue(
		scope, NodeResource, "resource.subnets", "b", map[string]any{"cidr": "10.0.2.0/24"},
	))
	require.NoError(t, seedScopeValue(
		scope, NodeResource, "resource.cluster", "", map[string]any{"region": "us-east-1"},
	))
	require.NoError(t, seedScopeValue(
		scope, NodeResource, "resource.app", "", map[string]any{
			"items": []any{map[string]any{"name": "one"}},
		},
	))

	tests := []struct {
		name string
		expr string
		want any
	}{
		{
			name: "comprehension dot access over repeated resource",
			expr: "{for k, s in resource.subnets : k => s.id}",
			want: map[string]any{
				"a": PendingValue{Refs: []string{"resource.subnets['a'].id"}},
				"b": PendingValue{Refs: []string{"resource.subnets['b'].id"}},
			},
		},
		{
			name: "comprehension bracket access over repeated resource",
			expr: "{for k, s in resource.subnets : k => s['id']}",
			want: map[string]any{
				"a": PendingValue{Refs: []string{"resource.subnets['a'].id"}},
				"b": PendingValue{Refs: []string{"resource.subnets['b'].id"}},
			},
		},
		{
			name: "local map wrapping resource dot access",
			expr: "local.wrapped.first.id",
			want: PendingValue{Refs: []string{"resource.cluster.id"}},
		},
		{
			name: "local map wrapping resource bracket access",
			expr: "local.wrapped['first']['id']",
			want: PendingValue{Refs: []string{"resource.cluster.id"}},
		},
		{
			name: "comprehension over local map wrapping resource",
			expr: "{for k, v in local.wrapped : k => v['id']}",
			want: map[string]any{
				"first": PendingValue{Refs: []string{"resource.cluster.id"}},
			},
		},
		{
			name: "comprehension over list inside resource",
			expr: "[for item in resource.app.items : item['id']]",
			want: []any{
				PendingValue{Refs: []string{"resource.app.items[0].id"}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expr, err := lang.ParseExpr(tt.name, []byte(tt.expr))
			require.NoError(t, err)
			val, err := evaluate(expr, scope)
			require.NoError(t, err)
			got, err := val.display()
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}

	t.Run("plain local bracket miss stays an error", func(t *testing.T) {
		expr, err := lang.ParseExpr("plain-miss", []byte("[for k, v in local.plain : v['missing']]"))
		require.NoError(t, err)
		_, err = evaluate(expr, scope)
		require.ErrorIs(t, err, ErrEvalNotFound)
	})

	t.Run("temporary container redacts child reference path", func(t *testing.T) {
		origin := lookupOrigin{address: "data-source.session", binding: "auth.lookup"}
		raw, err := newEvaluatedValue(map[string]any{
			"secret-key": map[string]any{"nested": "val"},
		})
		require.NoError(t, err)
		priv := raw.withOrigins(origin)
		copied := *priv
		copied.referencePath = "data-source.session"
		member, ok := copied.member("secret-key")
		require.True(t, ok)
		require.Equal(t, "data-source.session[temporary]", member.referencePath)
		require.NotContains(t, member.referencePath, "secret-key")
	})
}

func TestCoreStructuralFunctionsEvaluateOnPartialValues(t *testing.T) {
	origin := lookupOrigin{address: "data-source.session", binding: "auth.lookup"}
	secret, err := newEvaluatedValue("secret-token")
	require.NoError(t, err)
	secret = secret.withOrigins(origin)

	privObj, err := newEvaluatedValue(map[string]any{"secret-k": "secret-v"})
	require.NoError(t, err)
	privObj = privObj.withOrigins(origin)

	pathRef, err := newEvaluatedValue(asset.PathRef("unobin-asset:path:example"))
	require.NoError(t, err)

	inputs := objectEvaluatedValue(map[string]*evaluatedValue{
		"secret":         secret,
		"private-object": privObj,
		"asset-path":     pathRef,
	})
	localsSrc := map[string]string{
		"partial-map":  "{ a: resource.cluster.name, b: 'ok' }",
		"partial-list": "[resource.cluster.name, 'ok']",
		"merged-pend":  "@core.merge(resource.pending, { region: 'east' })",
		"mixed-temp":   "{ pub: 'ok', sec: input.secret }",
		"asset-map":    "{ 'unobin-asset:path:example': 'found' }",
	}
	localExprs := make(map[string]lang.Expr, len(localsSrc))
	for name, raw := range localsSrc {
		expr, err := lang.ParseExpr(name, []byte(raw))
		require.NoError(t, err)
		localExprs[name] = expr
	}
	scope := NewEvalContextFromLocals(localExprs)
	scope.inputValue = inputs

	evalExpr := func(t *testing.T, src string) *evaluatedValue {
		t.Helper()
		expr, err := lang.ParseExpr(src, []byte(src))
		require.NoError(t, err)
		val, err := evaluate(expr, scope)
		require.NoError(t, err)
		return val
	}

	t.Run("length on collections with pending values", func(t *testing.T) {
		for _, src := range []string{
			"@core.length(local.partial-map)",
			"@core.length(local.partial-list)",
		} {
			val := evalExpr(t, src)
			require.False(t, val.isPending(), src)
			require.Equal(t, int64(2), val.scalar, src)
			require.Equal(t, []valuePrerequisite{{address: "resource.cluster.name"}},
				valueEvalPrereqs(val), src)
			_, err := val.ordinary()
			require.ErrorIs(t, err, ErrEvalNotFound, src)
		}
		require.True(t, evalExpr(t, "@core.length(local.merged-pend)").isPending())
	})

	t.Run("has-key on partial and merged maps", func(t *testing.T) {
		val := evalExpr(t, "@core.has-key(local.partial-map, 'a')")
		require.False(t, val.isPending())
		require.Equal(t, true, val.scalar)

		val = evalExpr(t, "@core.has-key(local.partial-map, 'missing')")
		require.False(t, val.isPending())
		require.Equal(t, false, val.scalar)

		val = evalExpr(t, "@core.has-key(local.merged-pend, 'region')")
		require.False(t, val.isPending())
		require.Equal(t, true, val.scalar)

		require.True(t, evalExpr(t, "@core.has-key(local.merged-pend, 'other')").isPending())

		val = evalExpr(t, "@core.has-key(null, 'a')")
		require.False(t, val.isPending())
		require.Equal(t, false, val.scalar)
	})

	t.Run("lookup on partial maps, lists, and merged maps", func(t *testing.T) {
		val := evalExpr(t, "@core.lookup(local.partial-map, 'b')")
		require.False(t, val.isPending())
		require.Equal(t, "ok", val.scalar)

		val = evalExpr(t, "@core.lookup(local.partial-map, 'missing')")
		require.False(t, val.isPending())
		require.Equal(t, valueNull, val.kind)

		val = evalExpr(t, "@core.lookup(local.partial-map, 'a')")
		require.True(t, val.isPending())
		got, err := val.display()
		require.NoError(t, err)
		require.Equal(t, PendingValue{Refs: []string{"resource.cluster.name"}}, got)

		val = evalExpr(t, "@core.lookup(local.partial-list, 1)")
		require.False(t, val.isPending())
		require.Equal(t, "ok", val.scalar)

		val = evalExpr(t, "@core.lookup(local.merged-pend, 'region')")
		require.False(t, val.isPending())
		require.Equal(t, "east", val.scalar)

		require.True(t, evalExpr(t, "@core.lookup(local.merged-pend, 'other')").isPending())
	})

	t.Run("asset path references resolve as strings", func(t *testing.T) {
		val := evalExpr(t, "@core.length(input.asset-path)")
		require.Equal(t, int64(len("unobin-asset:path:example")), val.scalar)

		val = evalExpr(t, "@core.has-key(local.asset-map, input.asset-path)")
		require.Equal(t, true, val.scalar)

		val = evalExpr(t, "@core.lookup(local.asset-map, input.asset-path)")
		require.Equal(t, "found", val.scalar)
	})

	t.Run("origins stay scoped to container or selected entry", func(t *testing.T) {
		pub := evalExpr(t, "@core.lookup(local.mixed-temp, 'pub')")
		require.Equal(t, "ok", pub.scalar)
		require.Empty(t, valueOrigins(pub))

		sec := evalExpr(t, "@core.lookup(local.mixed-temp, 'sec')")
		require.Equal(t, "secret-token", sec.scalar)
		require.Equal(t, []lookupOrigin{origin}, valueOrigins(sec))

		pubLen := evalExpr(t, "@core.length(local.mixed-temp)")
		require.Equal(t, int64(2), pubLen.scalar)
		require.Empty(t, valueOrigins(pubLen))

		privLen := evalExpr(t, "@core.length(input.private-object)")
		require.Equal(t, int64(1), privLen.scalar)
		require.Equal(t, []lookupOrigin{origin}, valueOrigins(privLen))

		pubHas := evalExpr(t, "@core.has-key(local.mixed-temp, 'pub')")
		require.Equal(t, true, pubHas.scalar)
		require.Empty(t, valueOrigins(pubHas))

		privHas := evalExpr(t, "@core.has-key(input.private-object, 'secret-k')")
		require.Equal(t, true, privHas.scalar)
		require.Equal(t, []lookupOrigin{origin}, valueOrigins(privHas))
	})
}
