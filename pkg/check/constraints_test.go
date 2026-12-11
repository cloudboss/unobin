package check

import (
	"testing"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/typecheck"
	"github.com/stretchr/testify/require"
)

func checkConstraintFixture(t testing.TB, name string) string {
	t.Helper()
	return ubtest.ReadValidFixture(t, "testdata/ub/constraints", name)
}

// constrainedLibs returns a single Go library whose `thing` resource
// requires exactly one of name or size, the same constraint the plan-time
// tests use, so a literal node can be checked against it at compile.
func constrainedLibs() map[string]*runtime.Library {
	return map[string]*runtime.Library{
		"core": {Schema: &runtime.LibrarySchema{
			Resources: map[string]*runtime.TypeSchema{
				"thing": {Constraints: []lang.ConstraintSpec{
					{Kind: "exactly-one-of", Fields: []string{"input.name", "input.size"}},
				}},
				"plain": {},
			},
		}},
	}
}

func referencePredicateLib() map[string]*runtime.Library {
	return map[string]*runtime.Library{
		"core": {Schema: &runtime.LibrarySchema{
			Resources: map[string]*runtime.TypeSchema{
				"thing": {
					Inputs: map[string]typecheck.Type{
						"tags":  typecheck.TMap(typecheck.TString()),
						"items": typecheck.TList(typecheck.TString()),
					},
					Constraints: []lang.ConstraintSpec{
						{
							Kind:    "predicate",
							When:    "true",
							Require: "(@core.length(input.tags) >= 1)",
							Message: "tags are required",
						},
						{
							Kind:    "predicate",
							When:    "true",
							Require: "(@core.length(input.items) >= 1)",
							Message: "items are required",
						},
					},
				},
			},
		}},
	}
}

func defaultedPredicateLib() map[string]*runtime.Library {
	return map[string]*runtime.Library{
		"core": {Schema: &runtime.LibrarySchema{
			Resources: map[string]*runtime.TypeSchema{
				"thing": {
					Inputs: map[string]typecheck.Type{
						"domain": typecheck.TString(),
						"mode":   typecheck.TInteger(),
					},
					Constraints: []lang.ConstraintSpec{
						{
							Kind:    "predicate",
							When:    "true",
							Require: "(@core.length(input.domain) >= 1)",
							Message: "domain is required",
						},
						{
							Kind:    "predicate",
							When:    "true",
							Require: "(input.mode >= 0)",
							Message: "mode must be non-negative",
						},
					},
					Defaults: []lang.DefaultSpec{{Field: "input.mode", Value: "420"}},
				},
			},
		}},
	}
}

func checkSyntaxLiteralConstraints(
	t *testing.T,
	src string,
	libs map[string]*runtime.Library,
) *lang.ErrorList {
	t.Helper()
	fixture := parseSyntaxFactoryFixture(t, checkFactorySource(src))
	return NewSyntax(fixture.body, libs, nil, "").LiteralConstraints()
}

func TestCheckLiteralConstraints(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "literal violation is reported",
			src:  checkConstraintFixture(t, "literal-violation"),
			want: []string{
				"resource.x: constraints[0] (exactly-one-of " +
					"[name, size]): expected exactly one to be set, got 2 (name, size)",
			},
		},
		{
			name: "satisfied literal passes",
			src:  checkConstraintFixture(t, "satisfied-literal"),
			want: nil,
		},
		{
			name: "neither field set is reported",
			src:  checkConstraintFixture(t, "neither-field"),
			want: []string{
				"resource.x: constraints[0] (exactly-one-of " +
					"[name, size]): expected exactly one to be set, got 0 ()",
			},
		},
		{
			name: "input reference in a constrained field defers to plan",
			src:  checkConstraintFixture(t, "input-reference"),
			want: nil,
		},
		{
			name: "literal violation is reported despite an unrelated input reference",
			src:  checkConstraintFixture(t, "unrelated-input-reference"),
			want: []string{
				"resource.x: constraints[0] (exactly-one-of " +
					"[name, size]): expected exactly one to be set, got 2 (name, size)",
			},
		},
		{
			name: "output reference defers to plan",
			src:  checkConstraintFixture(t, "output-reference"),
			want: nil,
		},
		{
			name: "type without constraints passes",
			src:  checkConstraintFixture(t, "type-without-constraints"),
			want: nil,
		},
		{
			name: "unimported alias is skipped",
			src:  checkConstraintFixture(t, "unimported-alias"),
			want: nil,
		},
		{
			name: "two violations are both reported",
			src:  checkConstraintFixture(t, "two-violations"),
			want: []string{
				"resource.x: constraints[0] (exactly-one-of " +
					"[name, size]): expected exactly one to be set, got 2 (name, size)",
				"resource.y: constraints[0] (exactly-one-of " +
					"[name, size]): expected exactly one to be set, got 2 (name, size)",
			},
		},
		{
			name: "one literal violation alongside a deferred node",
			src:  checkConstraintFixture(t, "violation-with-deferred-node"),
			want: []string{
				"resource.x: constraints[0] (exactly-one-of " +
					"[name, size]): expected exactly one to be set, got 2 (name, size)",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := checkSyntaxLiteralConstraints(t, tt.src, constrainedLibs())
			require.Equal(t, tt.want, errs.Messages())
		})
	}
}

func TestCheckLiteralConstraintsAppliesDefaultsBeforePredicates(t *testing.T) {
	errs := checkSyntaxLiteralConstraints(
		t,
		checkConstraintFixture(t, "defaulted-predicate"),
		defaultedPredicateLib(),
	)
	require.Equal(t, 0, errs.Len(), "got: %v", errs.Err())
}

func TestCheckLiteralConstraintsSkipsPredicatesMissingRequiredInputs(t *testing.T) {
	errs := checkSyntaxLiteralConstraints(
		t,
		checkConstraintFixture(t, "missing-required-predicate"),
		defaultedPredicateLib(),
	)
	require.Equal(t, 0, errs.Len(), "got: %v", errs.Err())
}

func TestCheckLiteralConstraintsSkipsPredicatesMissingRequiredReferences(t *testing.T) {
	errs := checkSyntaxLiteralConstraints(
		t,
		checkConstraintFixture(t, "missing-reference-predicate"),
		referencePredicateLib(),
	)
	require.Equal(t, 0, errs.Len(), "got: %v", errs.Err())
}

func TestCheckTypesGeneratedConstraintFixtures(t *testing.T) {
	ubtest.RequireInvalidFixtureGoldens(t, "testdata/ub/constraint-types")
	ubtest.Run(t, "testdata/ub/constraint-types", func(name string, src []byte) (string, []string) {
		file, err := syntax.ParseSource("factory.ub", src)
		if err != nil {
			return "", []string{err.Error()}
		}
		if file.Factory == nil {
			return "", []string{"missing factory block"}
		}
		errs := NewSyntax(file.Factory.Body, nil, nil, "").References(nil)
		return "", errs.Messages()
	})
}

// TestCheckLiteralConstraintsLengthPredicate proves a lowered length
// condition runs at the compile site: the predicate calls @core.length
// with no import table in the evaluation context, and an explicitly
// empty list literal is caught before plan.
func TestCheckLiteralConstraintsLengthPredicate(t *testing.T) {
	libs := map[string]*runtime.Library{
		"core": {Schema: &runtime.LibrarySchema{
			Resources: map[string]*runtime.TypeSchema{
				"thing": {Constraints: []lang.ConstraintSpec{{
					Kind:    "predicate",
					When:    "true",
					Require: "((input.items != null) && (@core.length(input.items) >= 1))",
					Message: "items must list at least one entry",
				}}},
			},
		}},
	}
	errs := checkSyntaxLiteralConstraints(t, checkConstraintFixture(t, "length-predicate-empty"), libs)
	require.Equal(t, 1, errs.Len(), "got: %v", errs.Err())
	require.Contains(t, errs.Errors()[0].Error(), "items must list at least one entry")

	ok := checkSyntaxLiteralConstraints(t, checkConstraintFixture(t, "length-predicate-ok"), libs)
	require.Equal(t, 0, ok.Len(), "got: %v", ok.Err())
}

func TestCheckLiteralConstraintsWithNestedReferences(t *testing.T) {
	rules, err := lang.ParseSource("partial-rules.ub",
		[]byte(checkConstraintFixture(t, "partial-rules")))
	require.NoError(t, err)
	expr := make(map[string]string)
	for _, field := range rules.Body.Fields {
		formatted, err := lang.FormatExpr(field.Value)
		require.NoError(t, err)
		expr[field.Key.Name] = string(formatted)
	}
	libs := constrainedLibs()
	schema := libs["core"].Schema.Resources["thing"]
	schema.Constraints = []lang.ConstraintSpec{
		{Kind: "exactly-one-of", Fields: []string{"input.metadata.name", "input.metadata.generate-name"}},
		{Kind: "predicate", When: "true", Require: expr["limit"], Message: "too many topology terms"},
		{Kind: "predicate", When: "true", Require: expr["label"], Message: "owner must match"},
		{Kind: "predicate", When: "true", Require: expr["namespace"], Message: "namespace must match"},
	}
	schema.Defaults = []lang.DefaultSpec{{Field: "input.metadata.namespace", Value: expr["default"]}}
	errs := checkSyntaxLiteralConstraints(t, checkConstraintFixture(t, "partial-containers"), libs)
	require.Equal(t, []string{
		"resource.conflict: constraints[0] (exactly-one-of [metadata.name, metadata.generate-name]): " +
			"expected exactly one to be set, got 2 (metadata.name, metadata.generate-name)",
		"resource.conflict: constraints[1] (predicate): too many topology terms",
		"resource.generated: constraints[1] (predicate): too many topology terms",
	}, errs.Messages())
}

func TestCheckLiteralCompositeConstraintsWithNestedReferences(t *testing.T) {
	libs := constrainedLibs()
	fixture := parseSyntaxCompositeFixture(t, checkConstraintFixture(t, "partial-composite"))
	libs["core"].ResourceComposites = map[string]*runtime.CompositeType{
		"thing": {Name: "thing", SyntaxBody: &fixture.body},
	}
	errs := checkSyntaxLiteralConstraints(t, checkConstraintFixture(t, "partial-containers"), libs)
	require.Equal(t, []string{
		"resource.conflict: constraints[0] (exactly-one-of [metadata.name, metadata.generate-name]): " +
			"expected exactly one to be set, got 2 (metadata.name, metadata.generate-name)",
		"resource.conflict: constraints[1] (predicate): too many topology terms",
		"resource.generated: constraints[1] (predicate): too many topology terms",
	}, errs.Messages())
}

// TestCheckLiteralConstraintsInsideComposite proves the check reaches
// the nodes inside a composite body: a literal violation there is
// reported under the call site's address, and a conforming body
// passes.
func TestCheckLiteralConstraintsInsideComposite(t *testing.T) {
	compositeLibs := func(fixtureName string) map[string]*runtime.Library {
		fixture := parseSyntaxCompositeFixture(t, checkConstraintFixture(t, fixtureName))
		body := fixture.body
		return map[string]*runtime.Library{
			"bundle": {ResourceComposites: map[string]*runtime.CompositeType{
				"file-pair": {
					Name:       "file-pair",
					SyntaxBody: &body,
					Libraries:  constrainedLibs(),
				},
			}},
		}
	}
	root := checkConstraintFixture(t, "composite-root")

	errs := checkSyntaxLiteralConstraints(t, root, compositeLibs("composite-body-violation"))
	require.Equal(t, []string{
		"resource.demo/resource.inner: " +
			"constraints[0] (exactly-one-of [name, size]): " +
			"expected exactly one to be set, got 2 (name, size)",
	}, errs.Messages())

	ok := checkSyntaxLiteralConstraints(t, root, compositeLibs("composite-body-ok"))
	require.Empty(t, ok.Messages())
}

func TestCheckLiteralCompositeConstraintsEvaluatesDefaults(t *testing.T) {
	fixture := parseSyntaxCompositeFixture(t, checkConstraintFixture(t, "composite-default-lib"))
	body := fixture.body
	libs := map[string]*runtime.Library{
		"app": {ResourceComposites: map[string]*runtime.CompositeType{
			"svc": {Name: "svc", SyntaxBody: &body},
		}},
	}
	errs := checkSyntaxLiteralConstraints(t, checkConstraintFixture(t, "composite-default-root"), libs)
	require.Equal(t, []string{
		"resource.bad: constraints[1] (predicate): prod needs at least 2 replicas",
	}, errs.Messages())
}

// TestCheckLiteralConstraintsDeterministic runs each case repeatedly and
// requires byte-identical messages, so map iteration order cannot leak
// into the reported diagnostics.
func TestCheckLiteralConstraintsDeterministic(t *testing.T) {
	src := checkConstraintFixture(t, "deterministic-violations")
	libs := constrainedLibs()
	first := checkSyntaxLiteralConstraints(t, src, libs).Messages()
	require.Len(t, first, 3)
	for range 20 {
		require.Equal(t, first, checkSyntaxLiteralConstraints(t, src, libs).Messages())
	}
}

func TestLiteralValues(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want map[string]any
	}{
		{
			name: "all scalar literals",
			src:  `{ name: 'x', size: 1, on: true }`,
			want: map[string]any{"name": "x", "size": int64(1), "on": true},
		},
		{
			name: "arithmetic reduces",
			src:  `{ size: 1 + 2 }`,
			want: map[string]any{"size": int64(3)},
		},
		{
			name: "empty body",
			src:  `{}`,
			want: map[string]any{},
		},
		{
			name: "meta field is skipped",
			src:  `{ name: 'x', @lock: 'shared' }`,
			want: map[string]any{"name": "x"},
		},
		{
			name: "input reference defers its field",
			src:  `{ name: input.who }`,
			want: map[string]any{"name": runtime.PendingValue{}},
		},
		{
			name: "output reference defers its field",
			src:  `{ name: resource.a.id }`,
			want: map[string]any{"name": runtime.PendingValue{}},
		},
		{
			name: "nested reference defers its field",
			src:  `{ tags: { owner: input.who } }`,
			want: map[string]any{"tags": map[string]any{"owner": runtime.PendingValue{}}},
		},
		{
			name: "literal fields reduce alongside a deferred one",
			src:  `{ name: 'x', size: input.n }`,
			want: map[string]any{"name": "x", "size": runtime.PendingValue{}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values, err := runtime.LiteralConstraintInputs(parseValue(t, tt.src), nil)
			require.NoError(t, err)
			require.Equal(t, tt.want, values)
		})
	}
}

func TestLiteralValuesNonObjectBody(t *testing.T) {
	values, err := runtime.LiteralConstraintInputs(parseValue(t, `'not an object'`), nil)
	require.NoError(t, err)
	require.Nil(t, values)
}

// checkLiteralMsgs runs the compile-time check against one core.thing
// resource whose type carries specs and whose body is the given literal,
// returning the address-and-constraint messages.
func checkLiteralMsgs(t *testing.T, specs []lang.ConstraintSpec, body string) []string {
	t.Helper()
	libs := map[string]*runtime.Library{
		"core": {Schema: &runtime.LibrarySchema{
			Resources: map[string]*runtime.TypeSchema{"thing": {Constraints: specs}},
		}},
	}
	src := "resources" + ": {\n  x: core.thing " + body + "\n}\n"
	return checkSyntaxLiteralConstraints(t, src, libs).Messages()
}

// TestCheckLiteralConstraintKinds covers the constraint kinds and the
// predicate path through the compile-time check, including a predicate
// that reads an input the body omits: the check must fill it with null so
// the condition evaluates instead of failing.
func TestCheckLiteralConstraintKinds(t *testing.T) {
	const addr = "resource.x: "
	pred := []lang.ConstraintSpec{{
		Kind: "predicate", When: "input.name != null", Require: "input.size != null",
	}}
	tests := []struct {
		name  string
		specs []lang.ConstraintSpec
		body  string
		want  []string
	}{
		{
			name: "at-least-one-of with none set is reported",
			specs: []lang.ConstraintSpec{{Kind: "at-least-one-of",
				Fields: []string{"input.name", "input.size"}}},
			body: `{ region: 'us' }`,
			want: []string{addr + "constraints[0] (at-least-one-of [name, size]): " +
				"expected at least one to be set, got none"},
		},
		{
			name: "required-together with one set is reported",
			specs: []lang.ConstraintSpec{{Kind: "required-together",
				Fields: []string{"input.name", "input.size"}}},
			body: `{ name: 'a' }`,
			want: []string{addr + "constraints[0] (required-together [name, size]): " +
				"expected all set or all null, got 1 set (name)"},
		},
		{
			name:  "predicate with unmet requirement is reported",
			specs: pred,
			body:  `{ name: 'a' }`,
			want:  []string{addr + "constraints[0] (predicate): predicate requirement not satisfied"},
		},
		{
			name:  "predicate with met requirement passes",
			specs: pred,
			body:  `{ name: 'a', size: 1 }`,
			want:  nil,
		},
		{
			name:  "predicate whose condition is false passes",
			specs: pred,
			body:  `{ size: 1 }`,
			want:  nil,
		},
		{
			name: "splat constraint names the violating element",
			specs: []lang.ConstraintSpec{{Kind: "exactly-one-of",
				Fields: []string{"input.items[*].a", "input.items[*].b"}}},
			body: `{ items: [{ a: 1 }, { a: 1, b: 2 }] }`,
			want: []string{addr + "constraints[0] (exactly-one-of [items[1].a, items[1].b]): " +
				"expected exactly one to be set, got 2 (items[1].a, items[1].b)"},
		},
		{
			name: "splat constraint passes when every element conforms",
			specs: []lang.ConstraintSpec{{Kind: "exactly-one-of",
				Fields: []string{"input.items[*].a", "input.items[*].b"}}},
			body: `{ items: [{ a: 1 }, { b: 2 }] }`,
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, checkLiteralMsgs(t, tt.specs, tt.body))
		})
	}
}

// TestCheckLiteralConstraintsPartialBody covers bodies that mix literal
// and deferred fields: a constraint checks at compile when every field
// it references is literal, defers when any is not, and keeps its
// position in the type's constraint list either way.
func TestCheckLiteralConstraintsPartialBody(t *testing.T) {
	const addr = "resource.x: "
	tests := []struct {
		name  string
		specs []lang.ConstraintSpec
		body  string
		want  []string
	}{
		{
			name: "set constraint referencing a deferred field defers",
			specs: []lang.ConstraintSpec{{Kind: "exactly-one-of",
				Fields: []string{"input.name", "input.size"}}},
			body: `{ name: input.who, size: 1 }`,
			want: nil,
		},
		{
			name: "deferred entry keeps the next entry's index",
			specs: []lang.ConstraintSpec{
				{Kind: "required-together", Fields: []string{"input.region", "input.zone"}},
				{Kind: "exactly-one-of", Fields: []string{"input.name", "input.size"}},
			},
			body: `{ name: 'a', size: 1, region: input.who }`,
			want: []string{addr + "constraints[1] (exactly-one-of [name, size]): " +
				"expected exactly one to be set, got 2 (name, size)"},
		},
		{
			name: "predicate over literal fields checks despite a deferred field",
			specs: []lang.ConstraintSpec{{
				Kind: "predicate", When: "input.name != null", Require: "input.size != null",
			}},
			body: `{ name: 'a', region: input.who }`,
			want: []string{addr + "constraints[0] (predicate): predicate requirement not satisfied"},
		},
		{
			name: "predicate reading a deferred field in when defers",
			specs: []lang.ConstraintSpec{{
				Kind: "predicate", When: "input.name != null", Require: "input.size != null",
			}},
			body: `{ name: input.who, size: 1 }`,
			want: nil,
		},
		{
			name: "predicate reading a deferred field in require defers",
			specs: []lang.ConstraintSpec{{
				Kind: "predicate", When: "true", Require: "input.size != null",
			}},
			body: `{ size: input.n }`,
			want: nil,
		},
		{
			name: "iterating predicate over a literal list checks despite a deferred field",
			specs: []lang.ConstraintSpec{{
				Kind: "predicate", ForEach: "input.items",
				When: "true", Require: "@each.value.a != null",
				Message: "a is required",
			}},
			body: `{ items: [{ a: 1 }, { b: 2 }], region: input.who }`,
			want: []string{addr + "constraints[0] (predicate): a is required (items[1])"},
		},
		{
			name: "iterating predicate over a deferred list defers",
			specs: []lang.ConstraintSpec{{
				Kind: "predicate", ForEach: "input.items",
				When: "true", Require: "@each.value.a != null",
			}},
			body: `{ items: input.who }`,
			want: nil,
		},
		{
			name: "splat constraint over a literal list checks despite a deferred field",
			specs: []lang.ConstraintSpec{{Kind: "exactly-one-of",
				Fields: []string{"input.items[*].a", "input.items[*].b"}}},
			body: `{ items: [{ a: 1, b: 2 }], region: input.who }`,
			want: []string{addr + "constraints[0] (exactly-one-of [items[0].a, items[0].b]): " +
				"expected exactly one to be set, got 2 (items[0].a, items[0].b)"},
		},
		{
			name: "splat constraint over a deferred list defers",
			specs: []lang.ConstraintSpec{{Kind: "exactly-one-of",
				Fields: []string{"input.items[*].a", "input.items[*].b"}}},
			body: `{ items: input.who }`,
			want: nil,
		},
		{
			name: "constraint over absent fields checks despite a deferred field",
			specs: []lang.ConstraintSpec{{Kind: "at-least-one-of",
				Fields: []string{"input.name", "input.size"}}},
			body: `{ region: input.who }`,
			want: []string{addr + "constraints[0] (at-least-one-of [name, size]): " +
				"expected at least one to be set, got none"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, checkLiteralMsgs(t, tt.specs, tt.body))
		})
	}
}
