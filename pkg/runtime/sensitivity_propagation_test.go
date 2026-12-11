package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

	src := `factory: {
  imports: { core: 'example.com/core' }
  inputs: {
    secret: { type: string, @sensitive: true }
    secret-map: { type: map(string), @sensitive: true }
    k: { type: string }
  }
  resources: {
    a: core.thing { name: 'a', note: input.secret }
    b: core.thing { name: 'b', note: resource.a.note }
    c: core.thing { name: 'c', note: input[input.k] }
    d: core.thing { name: 'd', note: resource.a[input.k] }
    e: core.thing {
      @for-each: input.secret-map
      name: @each.key
    }
  }
}`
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
	compSrc := `box: resource {
  imports: { core: 'example.com/core' }
  inputs: {
    msg: { type: string }
  }
  resources: {
    inner: core.thing { name: input.msg }
  }
  outputs: {
    echoed: { value: input.msg }
  }
}`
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
	factorySrc := `factory: {
  imports: { mod: 'example.com/mod' }
  inputs: {
    secret: { type: string, @sensitive: true }
  }
  resources: {
    wrap: mod.box { msg: input.secret }
  }
  outputs: {
    leaked: { value: resource.wrap.echoed }
  }
}`
	parsed, err := lang.ParseSource("factory.ub", []byte(factorySrc))
	require.NoError(t, err)
	sf, lowerErrs := syntax.LowerFile(parsed)
	require.NoError(t, lowerErrs.Err())
	dag := BuildSyntaxDAG(sf.Factory.Body, libs)

	sa := newSensitivityAnalyzerFromSource(nil, &sf.Factory.Body, libs, dag)
	assert.Contains(t, sa.stepSensitiveInputs(dag.Nodes["resource.wrap/resource.inner"]), "name")
	assert.Contains(t, sa.sensitiveOutputs(dag.Nodes["resource.wrap"]), "echoed")
}
