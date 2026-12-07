package check

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func TestCheckLocalCycleGraphDoesNotTaintNonCyclicLocals(t *testing.T) {
	rc := &referenceChecker{errs: lang.NewErrorList(0), seen: map[string]bool{}}
	graph := map[string][]string{
		"a": {"b"},
		"b": {"a"},
		"c": {"a"},
		"d": {"e"},
		"e": {},
	}
	pos := map[string]lang.Position{
		"a": {Line: 1},
		"b": {Line: 2},
		"c": {Line: 3},
		"d": {Line: 4},
		"e": {Line: 5},
	}
	rc.checkLocalCycleGraph(graph, pos, []string{"a", "b", "c", "d", "e"})
	assert.Equal(t, []string{`local "a" is part of a cycle`}, rc.errs.Messages())

	rc2 := &referenceChecker{errs: lang.NewErrorList(0), seen: map[string]bool{}}
	rc2.checkLocalCycleGraph(graph, pos, []string{"c", "a", "b", "d", "e"})
	assert.Equal(t, []string{`local "a" is part of a cycle`}, rc2.errs.Messages())
}

func TestStateMoveTemplateAddressHandlesBracketQuoteInKey(t *testing.T) {
	got := stateMoveTemplateAddress(`resource.bucket['a\']b']/resource.item['k']`)
	assert.Equal(t, "resource.bucket/resource.item", got)
}

func TestTypeFromLangInputResolvesNestedLibraryConfig(t *testing.T) {
	schema := runtime.LibraryConfigSchema{
		Path:     "example.com/aws",
		Identity: "example.com/aws.Configuration",
		Digest:   "abc",
		Fields:   []typecheck.ObjectField{{Name: "region", Type: typecheck.TString()}},
	}
	checker := NewSyntax(syntax.FactoryBody{}, nil, nil, "")
	checker.libraryConfigSchemas[""] = map[string]runtime.LibraryConfigSchema{
		"example.com/aws": schema,
	}
	rc := &referenceChecker{Checker: checker, errs: lang.NewErrorList(0), seen: map[string]bool{}}
	listType := &lang.TypeList{
		Elem: &lang.TypeLibraryConfig{Path: &lang.StringLit{Value: "example.com/aws"}},
	}
	got := rc.typeFromLangInput("", listType)
	assert.True(t, got.Equal(typecheck.TList(schema.TypecheckType())), "got %s", got)
	require.Empty(t, rc.errs.Messages())
}

func TestCheckSyntaxOutputsRejectsNestedBytesAndAsset(t *testing.T) {
	body := syntax.FactoryBody{
		Assets: []syntax.AssetDecl{
			{Name: syntax.Ident{Name: "cfg"}},
		},
	}
	checker := NewSyntax(body, nil, nil, "")
	rc := &referenceChecker{Checker: checker, errs: lang.NewErrorList(0), seen: map[string]bool{}}
	outputs := []syntax.OutputDecl{
		{
			Name: syntax.Ident{Name: "wrapped"},
			Body: &lang.ObjectLit{
				Fields: []*lang.Field{{
					Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "value"},
					Value: &lang.ArrayLit{
						Elements: []lang.Expr{
							&lang.DotPath{
								Root: &lang.Ident{Name: "asset"},
								Segments: []lang.DotSegment{
									{Name: "cfg"},
									{Name: "content"},
								},
							},
						},
					},
				}},
			},
		},
		{
			Name: syntax.Ident{Name: "whole"},
			Body: &lang.ObjectLit{
				Fields: []*lang.Field{{
					Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "value"},
					Value: &lang.DotPath{
						Root:     &lang.Ident{Name: "asset"},
						Segments: []lang.DotSegment{{Name: "cfg"}},
					},
				}},
			},
		},
	}
	rc.checkSyntaxOutputsBlock(outputs, "")
	require.Equal(t, []string{
		`factory output "wrapped" cannot return asset content`,
		`factory output "whole" cannot return asset content`,
	}, rc.errs.Messages())
}

func TestCheckBodyTypesChecksQuotedKeysAndUnknownCompositeInputs(t *testing.T) {
	compBody := syntax.FactoryBody{
		Inputs: []syntax.InputDecl{
			{
				Name: syntax.Ident{Name: "apiVersion"},
				Type: &lang.TypeAtomic{Name: "string"},
			},
		},
	}
	owner := &runtime.Node{
		Kind:                runtime.NodeResource,
		Alias:               "app",
		Type:                "service",
		CompositeSyntaxBody: &compBody,
		Body: &lang.ObjectLit{
			Fields: []*lang.Field{
				{
					Key:   lang.FieldKey{Kind: lang.FieldString, String: "apiVersion"},
					Value: &lang.NumberLit{Value: "42", ParsedInt: 42},
				},
				{
					Key:   lang.FieldKey{Kind: lang.FieldIdent, Name: "bogus"},
					Value: &lang.StringLit{Value: "x"},
				},
			},
		},
	}
	checker := NewSyntax(syntax.FactoryBody{}, nil, nil, "")
	rc := &referenceChecker{Checker: checker, errs: lang.NewErrorList(0), seen: map[string]bool{}}
	targets := rc.bodyTargets(owner)
	rc.checkBodyTypes(owner.Body, targets, &typecheck.Scope{}, owner)
	rc.checkRequiredPresence(owner, targets)
	msgs := rc.errs.Messages()
	assert.Contains(t, msgs, "type mismatch: expected string, got integer")
	assert.Contains(t, msgs, `unknown field "bogus" on app.service`)
	assert.NotContains(t, msgs, `missing required input "apiVersion" on app.service`)
}

func TestCheckChainedConstraintForEachTypesBindings(t *testing.T) {
	body := syntax.FactoryBody{
		Inputs: []syntax.InputDecl{
			{
				Name: syntax.Ident{Name: "groups"},
				Type: &lang.TypeList{
					Elem: &lang.TypeObject{
						Fields: []*lang.TypeObjectField{
							{
								Name: "items",
								Type: &lang.TypeList{Elem: &lang.TypeAtomic{Name: "integer"}},
							},
						},
					},
				},
			},
		},
	}
	checker := NewSyntax(body, nil, nil, "")
	rc := &referenceChecker{Checker: checker, errs: lang.NewErrorList(0), seen: map[string]bool{}}
	constraint := &lang.ObjectLit{
		Fields: []*lang.Field{
			{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "@for-each"},
				Value: &lang.ArrayLit{
					Elements: []lang.Expr{
						&lang.ObjectLit{
							Fields: []*lang.Field{{
								Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "@group"},
								Value: &lang.DotPath{
									Root:     &lang.Ident{Name: "input"},
									Segments: []lang.DotSegment{{Name: "groups"}},
								},
							}},
						},
						&lang.ObjectLit{
							Fields: []*lang.Field{{
								Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "@item"},
								Value: &lang.DotPath{
									Root: &lang.Ident{Name: "@group"},
									Segments: []lang.DotSegment{
										{Name: "value"},
										{Name: "items"},
									},
								},
							}},
						},
					},
				},
			},
			{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "require"},
				Value: &lang.Infix{
					Op: "==",
					Left: &lang.DotPath{
						Root:     &lang.Ident{Name: "@item"},
						Segments: []lang.DotSegment{{Name: "value"}},
					},
					Right: &lang.StringLit{Value: "wrong-type"},
				},
			},
		},
	}
	rc.checkConstraintTypeExprs([]lang.Expr{constraint}, "")
	require.NotEmpty(t, rc.errs.Messages())
	assert.Contains(t, rc.errs.Messages()[0], "comparing integer with string")
}
