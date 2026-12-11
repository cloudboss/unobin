package lang

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func identField(name string, value Expr) *Field {
	return &Field{
		Key:   FieldKey{Kind: FieldIdent, Name: name},
		Value: value,
	}
}

func inputDecl(name string, fields ...*Field) *Field {
	return identField(name, &ObjectLit{Fields: fields})
}

func inputsObject(decls ...*Field) *ObjectLit {
	return &ObjectLit{Fields: decls}
}

func atomicType(name string) *TypeAtomic {
	return &TypeAtomic{Name: name}
}

func intLit(n int64) *NumberLit {
	return &NumberLit{ParsedInt: n}
}

func floatLit(f float64) *NumberLit {
	return &NumberLit{IsFloat: true, ParsedFloat: f}
}

func strLit(s string) *StringLit {
	return &StringLit{Value: s}
}

func literalEval(e Expr) (any, error) {
	return literalValue(e)
}

func TestValidateInputsRequiresLibraryConfigResolver(t *testing.T) {
	src, err := os.ReadFile("testdata/ub/inputs/valid/library-config-value.ub")
	require.NoError(t, err)
	decl := parseInputsBlock(t, string(src))
	declErrs := ValidateInputDeclarations(decl)
	require.Equal(t, 0, declErrs.Len(), declErrs.Error())

	_, errs := ValidateInputs(decl, map[string]any{
		"aws-config": map[string]any{"region": "us-east-1"},
	}, nil)

	require.Equal(t, 1, errs.Len())
	require.Contains(t, errs.Err().Error(), `library-config "github.com/acme/aws"`)
}

func TestValidateInputsPresenceDefaultsAndUnknownKeys(t *testing.T) {
	decl := inputsObject(
		identField("@description", strLit("ignored meta")),
		inputDecl("required", identField("type", atomicType("string"))),
		inputDecl("opt", identField("type", &TypeOptional{Elem: atomicType("string")})),
		inputDecl("with-default",
			identField("type", atomicType("integer")),
			identField("default", intLit(42)),
		),
	)

	t.Run("applies defaults and optional nil", func(t *testing.T) {
		got, errs := ValidateInputs(decl, map[string]any{
			"required": "ok",
		}, literalEval)
		require.Equal(t, 0, errs.Len(), errs.Error())
		assert.Equal(t, map[string]any{
			"required":     "ok",
			"opt":          nil,
			"with-default": int64(42),
		}, got)
	})

	t.Run("accepts explicit null for optional", func(t *testing.T) {
		got, errs := ValidateInputs(decl, map[string]any{
			"required":     "ok",
			"opt":          nil,
			"with-default": int64(7),
		}, literalEval)
		require.Equal(t, 0, errs.Len(), errs.Error())
		assert.Nil(t, got["opt"])
		assert.Equal(t, int64(7), got["with-default"])
	})

	t.Run("rejects null required, unknown key, and missing eval", func(t *testing.T) {
		_, errs := ValidateInputs(decl, map[string]any{
			"required": nil,
			"extra":    "nope",
		}, nil)
		require.Equal(t, 3, errs.Len())
		msg := errs.Err().Error()
		assert.Contains(t, msg, `input "required": required but is null`)
		assert.Contains(t, msg, `input "with-default": cannot evaluate default`)
		assert.Contains(t, msg, `unknown input "extra"`)
	})

	t.Run("rejects missing required and failing default eval", func(t *testing.T) {
		failEval := func(Expr) (any, error) { return nil, errors.New("boom") }
		_, errs := ValidateInputs(decl, map[string]any{}, failEval)
		require.Equal(t, 2, errs.Len())
		msg := errs.Err().Error()
		assert.Contains(t, msg, `input "required": required but not provided`)
		assert.Contains(t, msg, `input "with-default": invalid default: boom`)
	})
}

func TestValidateInputsTypesAndNestedContainers(t *testing.T) {
	nestedObj := &TypeObject{
		Fields: []*TypeObjectField{
			{
				Name: "host",
				Decl: &ObjectLit{Fields: []*Field{
					identField("type", atomicType("string")),
					identField("default", strLit("localhost")),
					identField("min-length", intLit(3)),
				}},
			},
			{Name: "port", Type: atomicType("integer")},
			{Name: "note", Type: &TypeOptional{Elem: atomicType("string")}},
		},
	}
	openObj := &TypeObject{
		Open: true,
		Fields: []*TypeObjectField{
			{Name: "name", Type: atomicType("string")},
		},
	}

	decl := inputsObject(
		inputDecl("opaque-val", identField("type", atomicType("opaque"))),
		inputDecl("num", identField("type", atomicType("number"))),
		inputDecl("flag", identField("type", atomicType("boolean"))),
		inputDecl("empty", identField("type", &TypeOptional{Elem: atomicType("null")})),
		inputDecl("tags", identField("type", &TypeList{Elem: atomicType("string")})),
		inputDecl("labels", identField("type", &TypeMap{Elem: atomicType("integer")})),
		inputDecl("pair", identField("type", &TypeTuple{
			Elements: []TypeExpr{atomicType("string"), atomicType("boolean")},
		})),
		inputDecl("endpoint", identField("type", nestedObj)),
		inputDecl("open", identField("type", openObj)),
	)

	got, errs := ValidateInputs(decl, map[string]any{
		"opaque-val": map[string]any{"any": []any{int64(1)}},
		"num":        int64(5),
		"flag":       true,
		"tags":       []any{"a", "b"},
		"labels":     map[string]any{"k": int64(3)},
		"pair":       []any{"x", false},
		"endpoint":   map[string]any{"port": int64(8080)},
		"open":       map[string]any{"name": "svc", "passthrough": int64(99)},
	}, literalEval)
	require.Equal(t, 0, errs.Len(), errs.Error())
	assert.Equal(t, map[string]any{
		"host": "localhost",
		"port": int64(8080),
		"note": nil,
	}, got["endpoint"])
	assert.Equal(t, map[string]any{
		"name":        "svc",
		"passthrough": int64(99),
	}, got["open"])

	badCases := []struct {
		name    string
		decl    *ObjectLit
		values  map[string]any
		wantErr string
	}{
		{
			name:    "string mismatch",
			decl:    inputsObject(inputDecl("x", identField("type", atomicType("string")))),
			values:  map[string]any{"x": int64(1)},
			wantErr: "expected string, got integer",
		},
		{
			name:    "integer mismatch with float",
			decl:    inputsObject(inputDecl("x", identField("type", atomicType("integer")))),
			values:  map[string]any{"x": 1.5},
			wantErr: "expected integer, got number",
		},
		{
			name:    "number accepts float rejects bool",
			decl:    inputsObject(inputDecl("x", identField("type", atomicType("number")))),
			values:  map[string]any{"x": true},
			wantErr: "expected number, got boolean",
		},
		{
			name:    "boolean mismatch",
			decl:    inputsObject(inputDecl("x", identField("type", atomicType("boolean")))),
			values:  map[string]any{"x": "true"},
			wantErr: "expected boolean, got string",
		},
		{
			name:    "list element mismatch",
			decl:    inputsObject(inputDecl("x", identField("type", &TypeList{Elem: atomicType("string")}))),
			values:  map[string]any{"x": []any{"ok", int64(2)}},
			wantErr: "element 1: expected string",
		},
		{
			name:    "map value mismatch",
			decl:    inputsObject(inputDecl("x", identField("type", &TypeMap{Elem: atomicType("integer")}))),
			values:  map[string]any{"x": map[string]any{"k": "bad"}},
			wantErr: `key "k": expected integer`,
		},
		{
			name: "tuple wrong length",
			decl: inputsObject(inputDecl("x", identField("type", &TypeTuple{
				Elements: []TypeExpr{atomicType("string"), atomicType("integer")},
			}))),
			values:  map[string]any{"x": []any{"only-one"}},
			wantErr: "expected tuple of 2 elements, got 1",
		},
		{
			name:    "closed object rejects unknown field",
			decl:    inputsObject(inputDecl("x", identField("type", nestedObj))),
			values:  map[string]any{"x": map[string]any{"port": int64(80), "bogus": true}},
			wantErr: `unknown field "bogus"`,
		},
		{
			name:    "nested object field modifier violated",
			decl:    inputsObject(inputDecl("x", identField("type", nestedObj))),
			values:  map[string]any{"x": map[string]any{"host": "ab", "port": int64(80)}},
			wantErr: `field "host": string length 2 is below min-length 3`,
		},
	}

	for _, tt := range badCases {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := ValidateInputs(tt.decl, tt.values, literalEval)
			require.Greater(t, errs.Len(), 0)
			assert.Contains(t, errs.Err().Error(), tt.wantErr)
		})
	}
}

func TestValidateInputsModifiers(t *testing.T) {
	const largeInt = int64(1)<<53 + 1
	const largeBound = int64(1) << 53

	tests := []struct {
		name    string
		decl    *ObjectLit
		value   any
		wantErr string
	}{
		{
			name: "pattern matches",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("pattern", strLit("^[a-z]+-[0-9]+$")),
			)),
			value: "app-12",
		},
		{
			name: "pattern mismatch",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("pattern", strLit("^[a-z]+$")),
			)),
			value:   "APP",
			wantErr: `does not match pattern`,
		},
		{
			name: "pattern invalid regex",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("pattern", strLit("[bad")),
			)),
			value:   "abc",
			wantErr: "pattern: invalid regex",
		},
		{
			name: "integer bounds exact above 2^53",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("integer")),
				identField("minimum", intLit(largeInt)),
				identField("maximum", intLit(largeInt)),
			)),
			value: largeInt,
		},
		{
			name: "integer minimum distinguishes 2^53 from 2^53+1",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("integer")),
				identField("minimum", intLit(largeInt)),
			)),
			value:   largeBound,
			wantErr: "is below minimum",
		},
		{
			name: "integer maximum distinguishes 2^53+1 from 2^53",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("integer")),
				identField("maximum", intLit(largeBound)),
			)),
			value:   largeInt,
			wantErr: "is above maximum",
		},
		{
			name: "float bounds pass",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("number")),
				identField("minimum", floatLit(1.5)),
				identField("maximum", floatLit(2.5)),
			)),
			value: 2.0,
		},
		{
			name: "float above maximum",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("number")),
				identField("maximum", floatLit(2.5)),
			)),
			value:   2.6,
			wantErr: "is above maximum",
		},
		{
			name: "min-length and max-length count runes not bytes",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("min-length", intLit(2)),
				identField("max-length", intLit(2)),
			)),
			value: "é😀",
		},
		{
			name: "max-length exceeded",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("max-length", intLit(2)),
			)),
			value:   "abc",
			wantErr: "string length 3 is above max-length 2",
		},
		{
			name: "min-items and max-items pass",
			decl: inputsObject(inputDecl("x",
				identField("type", &TypeList{Elem: atomicType("string")}),
				identField("min-items", intLit(1)),
				identField("max-items", intLit(2)),
			)),
			value: []any{"a", "b"},
		},
		{
			name: "min-items violated",
			decl: inputsObject(inputDecl("x",
				identField("type", &TypeList{Elem: atomicType("string")}),
				identField("min-items", intLit(2)),
			)),
			value:   []any{"a"},
			wantErr: "list has 1 items, below min-items 2",
		},
		{
			name: "max-items violated",
			decl: inputsObject(inputDecl("x",
				identField("type", &TypeList{Elem: atomicType("string")}),
				identField("max-items", intLit(1)),
			)),
			value:   []any{"a", "b"},
			wantErr: "list has 2 items, above max-items 1",
		},
		{
			name: "enum matches int and float equivalence",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("number")),
				identField("enum", &ArrayLit{Elements: []Expr{intLit(1), floatLit(2.5)}}),
			)),
			value: 1.0,
		},
		{
			name: "enum rejects disallowed value",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("enum", &ArrayLit{Elements: []Expr{strLit("dev"), strLit("prod")}}),
			)),
			value:   "staging",
			wantErr: "not one of the allowed enum values",
		},
		{
			name: "format date-time valid",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("format", &Ident{Name: "date-time"}),
			)),
			value: "2026-04-05T10:20:30Z",
		},
		{
			name: "format date-time invalid",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("format", &Ident{Name: "date-time"}),
			)),
			value:   "yesterday",
			wantErr: "is not a valid date-time",
		},
		{
			name: "format unknown",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("format", &Ident{Name: "email"}),
			)),
			value:   "a@b.c",
			wantErr: `unknown format "email"`,
		},
		{
			name: "format ip valid",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("format", &Ident{Name: "ip"}),
			)),
			value: "192.0.2.1",
		},
		{
			name: "format ip invalid",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("string")),
				identField("format", &Ident{Name: "ip"}),
			)),
			value:   "not-an-ip",
			wantErr: "is not a valid ip",
		},
		{
			name: "enum distinguishes adjacent large int64 values",
			decl: inputsObject(inputDecl("x",
				identField("type", atomicType("integer")),
				identField("enum", &ArrayLit{Elements: []Expr{
					&NumberLit{Value: "9007199254740992", ParsedInt: 9007199254740992},
				}}),
			)),
			value:   int64(9007199254740993),
			wantErr: "not one of the allowed enum values",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := ValidateInputs(tt.decl, map[string]any{"x": tt.value}, literalEval)
			if tt.wantErr == "" {
				require.Equal(t, 0, errs.Len(), errs.Error())
				return
			}
			require.Greater(t, errs.Len(), 0)
			assert.Contains(t, errs.Err().Error(), tt.wantErr)
		})
	}
}

func TestValidateInputsWithLibraryConfigsDefaultsAndErrors(t *testing.T) {
	schema := LibraryConfigSchema{
		Type: &TypeObject{
			Fields: []*TypeObjectField{
				{Name: "region", Type: atomicType("string")},
				{
					Name: "retry",
					Type: &TypeObject{
						Fields: []*TypeObjectField{
							{Name: "attempts", Type: atomicType("integer")},
						},
					},
				},
			},
		},
		Defaults: []DefaultSpec{
			{Field: "input.region", Value: "'us-west-2'"},
			{Field: "input.retry.attempts", Value: "3"},
			{Field: "input.ignored", Value: "'x'", Optional: true},
			{Field: "other.field", Value: "'y'"},
		},
	}
	resolver := func(path string) (LibraryConfigSchema, bool) {
		if path == "github.com/acme/aws" {
			return schema, true
		}
		return LibraryConfigSchema{}, false
	}

	decl := inputsObject(inputDecl("aws", identField("type", &TypeLibraryConfig{
		Path: strLit("github.com/acme/aws"),
	})))

	t.Run("applies top-level and nested defaults without mutating caller input", func(t *testing.T) {
		callerRetry := map[string]any{}
		callerInput := map[string]any{
			"aws": map[string]any{"retry": callerRetry},
		}
		got, errs := ValidateInputsWithLibraryConfigs(decl, callerInput, literalEval, resolver)
		require.Equal(t, 0, errs.Len(), errs.Error())
		assert.Equal(t, map[string]any{
			"region": "us-west-2",
			"retry":  map[string]any{"attempts": int64(3)},
		}, got["aws"])
		assert.Empty(t, callerRetry)
	})

	t.Run("preserves explicit values over defaults", func(t *testing.T) {
		got, errs := ValidateInputsWithLibraryConfigs(decl, map[string]any{
			"aws": map[string]any{
				"region": "eu-west-1",
				"retry":  map[string]any{"attempts": int64(5)},
			},
		}, literalEval, resolver)
		require.Equal(t, 0, errs.Len(), errs.Error())
		assert.Equal(t, "eu-west-1", got["aws"].(map[string]any)["region"])
	})

	t.Run("rejects unavailable schema and non-object value", func(t *testing.T) {
		_, errs := ValidateInputsWithLibraryConfigs(decl, map[string]any{
			"aws": "not-an-object",
		}, literalEval, resolver)
		require.Equal(t, 1, errs.Len())
		assert.Contains(t, errs.Err().Error(), "expected object, got string")

		missingDecl := inputsObject(inputDecl("other", identField("type", &TypeLibraryConfig{
			Path: strLit("github.com/acme/missing"),
		})))
		_, errs = ValidateInputsWithLibraryConfigs(missingDecl, map[string]any{
			"other": map[string]any{},
		}, literalEval, resolver)
		require.Equal(t, 1, errs.Len())
		assert.Contains(t, errs.Err().Error(), "schema is unavailable")
	})
}
