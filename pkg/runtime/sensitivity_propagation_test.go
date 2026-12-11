package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func TestSensitivityPropagationUntaggedLeafAndDynamicAndEachKey(t *testing.T) {
	var c resourceCounters
	libs := resourceModules(&c)
	libs["core"].Schema = &LibrarySchema{
		Resources: map[string]*TypeSchema{
			"thing": {
				Inputs:           map[string]typecheck.Type{"name": typecheck.TString(), "note": typecheck.TString()},
				Outputs:          map[string]typecheck.Type{"id": typecheck.TString()},
				SensitiveOutputs: []string{"secret-out"},
			},
		},
	}

	src := ubtest.ReadValidFixture(t, "testdata/ub/sensitivity", "untagged-leaf-dynamic-each-key")
	parsed, err := lang.ParseSource("factory.ub", []byte(src))
	require.NoError(t, err)
	sf, lowerErrs := syntax.LowerFile(parsed)
	require.NoError(t, lowerErrs.Err())
	dag := BuildSyntaxDAG(sf.Factory.Body, libs)

	sa := newSensitivityAnalyzerFromSource(nil, &sf.Factory.Body, libs, dag)
	assert.Contains(t, sa.stepSensitiveInputs(dag.Nodes["resource.a"]), "note")
	assert.Contains(t, sa.stepSensitiveInputs(dag.Nodes["resource.b"]), "note")
	assert.Contains(t, sa.stepSensitiveInputs(dag.Nodes["resource.c"]), "note")
	assert.Contains(t, sa.stepSensitiveInputs(dag.Nodes["resource.d"]), "note")
	assert.Contains(t, sa.stepSensitiveInputs(dag.Nodes["resource.e"]), "name")
}

func TestSensitivityPropagationCompositeCallSiteInput(t *testing.T) {
	var c resourceCounters
	leafLibs := resourceModules(&c)
	compSrc := ubtest.ReadValidFixture(t, "testdata/ub/sensitivity", "composite-call-site-box")
	compParsed, err := lang.ParseSource("box.ub", []byte(compSrc))
	require.NoError(t, err)
	compSF, lowerErrs := syntax.LowerFile(compParsed)
	require.NoError(t, lowerErrs.Err())
	compBody := compSF.Library.Exports[0].Body

	libs := map[string]*Library{
		"mod": LibraryWithPath(&Library{
			ResourceComposites: map[string]*CompositeType{
				"box": {SyntaxBody: &compBody, Libraries: leafLibs},
			},
		}, "example.com/mod"),
	}
	factorySrc := ubtest.ReadValidFixture(
		t, "testdata/ub/sensitivity", "composite-call-site-factory",
	)
	parsed, err := lang.ParseSource("factory.ub", []byte(factorySrc))
	require.NoError(t, err)
	sf, lowerErrs := syntax.LowerFile(parsed)
	require.NoError(t, lowerErrs.Err())
	dag := BuildSyntaxDAG(sf.Factory.Body, libs)

	sa := newSensitivityAnalyzerFromSource(nil, &sf.Factory.Body, libs, dag)
	assert.Contains(t, sa.stepSensitiveInputs(dag.Nodes["resource.wrap/resource.inner"]), "name")
	assert.Contains(t, sa.sensitiveOutputs(dag.Nodes["resource.wrap"]), "echoed")
}
