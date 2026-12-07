package typecheck

import (
	"os"
	"testing"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFromLangAtomics(t *testing.T) {
	tests := []struct {
		name string
		in   lang.TypeExpr
		want Type
	}{
		{"string", &lang.TypeAtomic{Name: "string"}, TString()},
		{"integer", &lang.TypeAtomic{Name: "integer"}, TInteger()},
		{"number", &lang.TypeAtomic{Name: "number"}, TNumber()},
		{"boolean", &lang.TypeAtomic{Name: "boolean"}, TBoolean()},
		{"null", &lang.TypeAtomic{Name: "null"}, TNull()},
		{"opaque", &lang.TypeAtomic{Name: "opaque"}, TOpaque()},
		{"unrecognized", &lang.TypeAtomic{Name: "bogus"}, TUnknown()},
		{"nil", nil, TUnknown()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FromLang(tt.in)
			assert.True(t, got.Equal(tt.want), "got %s want %s", got, tt.want)
		})
	}
}

func TestFromLangOpenObject(t *testing.T) {
	in := &lang.TypeObject{
		Open: true,
		Fields: []*lang.TypeObjectField{
			{Name: "a", Type: &lang.TypeAtomic{Name: "string"}},
		},
	}
	got := FromLang(in)
	want := TOpenObject([]ObjectField{{Name: "a", Type: TString()}})
	assert.True(t, got.Equal(want), "got %s want %s", got, want)
	assert.True(t, got.Open)
}

func TestInputsFromBlockNestedDefaults(t *testing.T) {
	f := parseInputFixture(t, "testdata/ub/from-lang/valid/nested-defaults.ub")
	inputs := InputsFromBlock(topLevelInputs(t, f))
	scope := &Scope{Inputs: inputs}
	errs := lang.NewErrorList(0)

	got := Infer(parseExpr(t, "input.spec.port"), TUnknown(), scope, errs)
	assert.True(t, got.Equal(TInteger()), "port reads defaulted, got %s", got)
	got = Infer(parseExpr(t, "input.spec.retries"), TUnknown(), scope, errs)
	assert.True(t, got.Equal(TOptional(TInteger())), "retries stays optional, got %s", got)
	got = Infer(parseExpr(t, "input.spec.note"), TUnknown(), scope, errs)
	assert.True(t, got.Equal(TOptional(TString())), "note stays optional, got %s", got)
	assert.Empty(t, errs.Errors())
}

func TestFromLangContainers(t *testing.T) {
	str := &lang.TypeAtomic{Name: "string"}
	intT := &lang.TypeAtomic{Name: "integer"}

	assert.True(t, FromLang(&lang.TypeList{Elem: str}).Equal(TList(TString())))
	assert.True(t, FromLang(&lang.TypeList{Elem: intT}).Equal(TList(TInteger())))
	assert.True(t, FromLang(&lang.TypeMap{Elem: str}).Equal(TMap(TString())))
	assert.True(
		t,
		FromLang(&lang.TypeOptional{Elem: str}).Equal(TOptional(TString())),
	)
	assert.True(
		t,
		FromLang(&lang.TypeTuple{Elements: []lang.TypeExpr{str, intT}}).Equal(
			TTuple([]Type{TString(), TInteger()}),
		),
	)
}

func TestFromLangObjectBareFields(t *testing.T) {
	in := &lang.TypeObject{Fields: []*lang.TypeObjectField{
		{Name: "id", Type: &lang.TypeAtomic{Name: "string"}},
		{Name: "tags", Type: &lang.TypeMap{Elem: &lang.TypeAtomic{Name: "string"}}},
	}}
	got := FromLang(in)
	want := TObject([]ObjectField{
		{Name: "id", Type: TString()},
		{Name: "tags", Type: TMap(TString())},
	})
	assert.True(t, got.Equal(want), "got %s want %s", got, want)
}

func TestInputsFromBlockHandlesOptional(t *testing.T) {
	f := parseInputFixture(t, "testdata/ub/from-lang/valid/optional.ub")
	inputs := topLevelInputs(t, f)
	got := InputsFromBlock(inputs)
	require.Len(t, got, 3)

	assert.Equal(t, "region", got[0].Name)
	assert.True(t, got[0].Type.Equal(TString()))
	assert.False(t, got[0].Optional)
	assert.False(t, got[0].Defaulted)

	assert.Equal(t, "count", got[1].Name)
	assert.True(t, got[1].Type.Equal(TInteger()))
	assert.True(t, got[1].Optional)
	assert.True(t, got[1].Defaulted)

	assert.Equal(t, "label", got[2].Name)
	assert.True(t, got[2].Type.Equal(TString()))
	assert.True(t, got[2].Optional)
	assert.False(t, got[2].Defaulted)
}

func TestFromLangWithResolvesNestedLibraryConfig(t *testing.T) {
	resolved := TLibraryConfig("example.com/aws", "example.com/aws.Config", "d1", []ObjectField{
		{Name: "region", Type: TString()},
	})
	libExpr := &lang.TypeLibraryConfig{Path: &lang.StringLit{Value: "example.com/aws"}}
	listExpr := &lang.TypeList{Elem: libExpr}
	got := FromLangWith(listExpr, func(lc *lang.TypeLibraryConfig) Type {
		require.Equal(t, "example.com/aws", lc.Path.Value)
		return resolved
	})
	assert.True(t, got.Equal(TList(resolved)), "got %s", got)
}

func parseInputFixture(t *testing.T, path string) *lang.File {
	t.Helper()
	src, err := os.ReadFile(path)
	require.NoError(t, err)
	f, err := lang.ParseSource("factory.ub", src)
	require.NoError(t, err)
	return f
}

func topLevelInputs(t *testing.T, f *lang.File) *lang.ObjectLit {
	t.Helper()
	require.NotNil(t, f.Body)
	for _, fld := range f.Body.Fields {
		if fld.Key.Kind == lang.FieldIdent && fld.Key.Name == "inputs" {
			result, ok := fld.Value.(*lang.ObjectLit)
			require.True(t, ok)
			errs := lang.ValidateInputDeclarations(result)
			require.Equal(t, 0, errs.Len(), errs.Error())
			return result
		}
	}
	t.Fatalf("inputs block not found")
	return nil
}
