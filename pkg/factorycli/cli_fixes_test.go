package factorycli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
)

func TestLoadParallelismResolvesStackLocals(t *testing.T) {
	path := filepath.Join("testdata", "ub", "parallelism", "valid", "local-ref.ub")
	config, err := parseStackFile(path)
	require.NoError(t, err)

	n, err := loadParallelism(config, path)
	require.NoError(t, err)
	assert.Equal(t, 4, n)
}

func TestPinFileHandlesTrailingCommentAndEscapesQuotes(t *testing.T) {
	path := filepath.Join("testdata", "ub", "pin", "valid", "trailing-comment.ub")
	src, err := os.ReadFile(path)
	require.NoError(t, err)

	out, action, err := pinFile(src, "example.com/app", "v2'beta", `rev\2`)
	require.NoError(t, err)
	assert.Equal(t, pinActionAppendedEntry, action)

	formatted, err := lang.Canonicalize("stack.ub", out)
	require.NoError(t, err)
	assert.Contains(t, string(formatted), "# keep v1")
	assert.Contains(t, string(formatted), `v2\'beta`)
	assert.Contains(t, string(formatted), `rev\\2`)
}

func TestRenderInputsTemplateHandlesMultilineDescAndTypes(t *testing.T) {
	parsed := &parsedFactory{
		syntaxBody: &syntax.FactoryBody{
			Inputs: []syntax.InputDecl{
				{
					Name: syntax.Ident{Name: "cfg"},
					Type: &lang.TypeLibraryConfig{Path: &lang.StringLit{Value: "example.com/aws"}},
					Body: &lang.ObjectLit{
						Fields: []*lang.Field{
							{
								Key:   lang.FieldKey{Kind: lang.FieldIdent, Name: "description"},
								Value: &lang.StringLit{Value: "Line one\nLine two\n"},
							},
						},
					},
				},
				{
					Name: syntax.Ident{Name: "pair"},
					Type: &lang.TypeTuple{
						Elements: []lang.TypeExpr{
							&lang.TypeAtomic{Name: "string"},
							&lang.TypeAtomic{Name: "integer"},
						},
					},
				},
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, renderSchemaTemplate(&buf, parsed, Info{
		FactoryName:     "demo",
		FactoryVersion:  "v1",
		ContentRevision: "abc",
	}))
	formatted, err := lang.Canonicalize("stack.ub", buf.Bytes())
	require.NoError(t, err, "raw template:\n%s", buf.String())
	text := string(formatted)
	assert.Contains(t, text, "# Line one\n")
	assert.Contains(t, text, "# Line two\n")
	assert.Contains(t, text, "cfg:  {}")
	assert.Contains(t, text, "pair: []")
}

func TestPrintPlanIncludesConditionalNoOpAndSkipSteps(t *testing.T) {
	plan := &runtime.Plan{
		Steps: []*runtime.PlanStep{
			{
				Address:          "resource.maybe",
				Kind:             runtime.NodeResource,
				Decision:         runtime.DecisionNoOp,
				AllowedDecisions: []runtime.Decision{runtime.DecisionNoOp, runtime.DecisionUpdate},
			},
			{
				Address:          "action.hook",
				Kind:             runtime.NodeAction,
				Decision:         runtime.DecisionSkip,
				AllowedDecisions: []runtime.Decision{runtime.DecisionSkip, runtime.DecisionRerun},
			},
		},
	}

	var buf bytes.Buffer
	printPlan(&buf, plan, true)
	out := buf.String()
	assert.Contains(t, out, "[?] resource.maybe")
	assert.Contains(t, out, "[?] action.hook")
	assert.Contains(t, out, "2 conditional")
	assert.NotContains(t, out, "No changes.")
}
