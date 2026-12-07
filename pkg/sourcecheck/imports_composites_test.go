package sourcecheck

import (
	"go/parser"
	"go/token"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/codegen"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/program"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func TestImportVisitorBuildsCompositeArtifactsTogether(t *testing.T) {
	goSourcePath := writeImportAnalysisGoLibrary(t)
	schemas := NewSchemaCacheWithReader(
		func(sourcePath string) (*runtime.LibrarySchema, []string, error) {
			require.Equal(t, goSourcePath, sourcePath)
			return compositeArtifactSchema(), nil, nil
		},
	)
	visitor := newImportVisitor(ImportAnalysisOptions{}, schemas)
	nestedLib := &runtime.Library{Name: "leaf"}
	visitor.runtimeLibraries["local:/leaf"] = nestedLib

	lib := compositeArtifactLibrary(goSourcePath)
	composites, err := visitor.buildCompiledComposites(lib.CompositeEntries(), lib.BodyImports, nil)
	require.NoError(t, err)
	require.Len(t, composites, 2)

	byName := map[string]compiledComposite{}
	for _, composite := range composites {
		byName[composite.data.Export] = composite
	}

	archive := byName["archive"]
	require.Equal(t, "resource", archive.data.Category)
	require.Equal(t, "archive", archive.data.Export)
	require.Equal(t, lib.SyntaxBodies["resource"]["archive"], archive.data.Body)
	require.Same(t, nestedLib, archive.data.Libraries["leaf"])
	require.NotNil(t, archive.data.Libraries["std"].Schema)
	require.Equal(t, lib.BodyImports["resource"]["archive"], archive.data.Imports)
	require.Contains(t, archive.goSpecs["example.com/std"].Constraints, "resource.file")
	require.Contains(t, archive.goSpecs["example.com/std"].Defaults, "resource.file")
	require.Contains(t, archive.goSpecs["example.com/std"].Schema.Resources, "file")
	require.Equal(t, "example.com/std/config.Configuration",
		archive.goSpecs["example.com/std"].Schema.ConfigurationIdentity)
	require.Equal(t, []string{"region"},
		archive.goSpecs["example.com/std"].Schema.ConfigurationNonpersistentPaths)
	require.True(t, archive.goSpecs["example.com/std"].Schema.ConfigurationOpen)
	require.NotContains(t, archive.goSpecs["example.com/std"].Constraints, "resource.unused")
	require.NotContains(t, archive.goSpecs["example.com/std"].Defaults, "data-source.query")

	lookup := byName["lookup"]
	require.Equal(t, lib.BodyImports["data-source"]["lookup"], lookup.data.Imports)
	require.Contains(t, lookup.goSpecs["example.com/std"].Constraints, "data-source.query")
	require.Contains(t, lookup.goSpecs["example.com/std"].Defaults, "data-source.query")
	require.Contains(t, lookup.goSpecs["example.com/std"].Schema.DataSources, "query")
	require.NotContains(t, lookup.goSpecs["example.com/std"].Constraints, "resource.file")

	runtimeLib := runtimeLibraryForCompiledComposites("bundle", composites)
	require.Same(t, nestedLib,
		runtimeLib.Composite(runtime.NodeResource, "archive").Libraries["leaf"])
	require.NotNil(t,
		runtimeLib.Composite(runtime.NodeDataSource, "lookup").Libraries["std"].Schema)

	library := libraryForCompiledComposites("bundle", "local:/bundle", composites, nil)
	require.Equal(t, []program.Composite{archive.data, lookup.data}, library.Composites)
	goSpecs := library.Specs
	require.Contains(t, goSpecs["example.com/std"].Constraints, "resource.file")
	require.Contains(t, goSpecs["example.com/std"].Constraints, "data-source.query")
	require.Contains(t, goSpecs["example.com/std"].Defaults, "resource.file")
	require.Contains(t, goSpecs["example.com/std"].Defaults, "data-source.query")
	require.Contains(t, goSpecs["example.com/std"].Schema.Resources, "file")
	require.Contains(t, goSpecs["example.com/std"].Schema.DataSources, "query")
	require.NotContains(t, goSpecs["example.com/std"].Schema.Resources, "unused")

	generated, err := codegen.GenerateLibrary("bundle", library,
		map[string]string{"local:/leaf": "demo/internal/leaf"})
	require.NoError(t, err)
	_, err = parser.ParseFile(token.NewFileSet(), "bundle.go", generated, parser.AllErrors)
	require.NoError(t, err, "generated source should parse:\n%s", generated)
}

func compositeArtifactLibrary(goSourcePath string) *resolve.UBLibrary {
	resourceBody := syntax.FactoryBody{
		Imports: []syntax.ImportDecl{
			{Alias: syntax.Ident{Name: "std"}, Ref: &lang.StringLit{Value: "example.com/std"}},
			{Alias: syntax.Ident{Name: "leaf"}, Ref: &lang.StringLit{Value: "./leaf"}},
		},
		Resources: []syntax.NodeDecl{{
			Kind: syntax.NodeResource,
			Name: syntax.Ident{Name: "file"},
			Selector: syntax.NodeSelector{
				Alias:  syntax.Ident{Name: "std"},
				Export: syntax.Ident{Name: "file"},
			},
			Body: &lang.ObjectLit{},
		}},
	}
	dataBody := syntax.FactoryBody{
		Imports: []syntax.ImportDecl{
			{Alias: syntax.Ident{Name: "std"}, Ref: &lang.StringLit{Value: "example.com/std"}},
		},
		Data: []syntax.NodeDecl{{
			Kind: syntax.NodeDataSource,
			Name: syntax.Ident{Name: "query"},
			Selector: syntax.NodeSelector{
				Alias:  syntax.Ident{Name: "std"},
				Export: syntax.Ident{Name: "query"},
			},
			Body: &lang.ObjectLit{},
		}},
	}
	lib := &resolve.UBLibrary{
		SyntaxBodies: map[string]map[string]syntax.FactoryBody{
			"resource":    {"archive": resourceBody},
			"data-source": {"lookup": dataBody},
		},
		BodyImports: map[string]map[string][]resolve.Resolution{
			"resource": {
				"archive": {
					{
						Kind:       resolve.ResolutionGo,
						LocalAlias: "std",
						Path:       "example.com/std",
						SourcePath: goSourcePath,
					},
					{
						Kind:         resolve.ResolutionUB,
						LocalAlias:   "leaf",
						CanonicalKey: "local:/leaf",
					},
				},
			},
			"data-source": {
				"lookup": {{
					Kind:       resolve.ResolutionGo,
					LocalAlias: "std",
					Path:       "example.com/std",
					SourcePath: goSourcePath,
				}},
			},
		},
	}
	lib.Entries = []resolve.CompositeEntry{
		{Kind: "resource", Name: "archive", SyntaxBody: resourceBody},
		{Kind: "data-source", Name: "lookup", SyntaxBody: dataBody},
	}
	return lib
}

func compositeArtifactSchema() *runtime.LibrarySchema {
	return &runtime.LibrarySchema{
		HasConfiguration:  true,
		ConfigurationOpen: true,
		ConfigurationFields: []typecheck.ObjectField{
			{Name: "region", Type: typecheck.TString()},
		},
		ConfigurationNonpersistentPaths: []string{"region"},
		ConfigurationIdentity:           "example.com/std/config.Configuration",
		ConfigurationDigest:             "config-digest",
		Resources: map[string]*runtime.TypeSchema{
			"file": {
				SensitiveInputs: []string{"content"},
				Constraints: []lang.ConstraintSpec{{
					Kind:    "predicate",
					Require: "input.content != null",
					Message: "content is required",
				}},
				Defaults: []lang.DefaultSpec{{Field: "input.mode", Value: "420"}},
			},
			"unused": {
				Constraints: []lang.ConstraintSpec{{
					Kind:    "predicate",
					Require: "input.name != null",
					Message: "name is required",
				}},
			},
		},
		DataSources: map[string]*runtime.TypeSchema{
			"query": {
				SensitiveOutputs: []string{"value"},
				Constraints: []lang.ConstraintSpec{{
					Kind:    "predicate",
					Require: "input.name != null",
					Message: "name is required",
				}},
				Defaults: []lang.DefaultSpec{{Field: "input.region", Value: "'us-east-1'"}},
			},
		},
	}
}

func TestImportVisitorMergesGoSpecsAcrossAliases(t *testing.T) {
	goSourcePath := writeImportAnalysisGoLibrary(t)
	schemas := NewSchemaCacheWithReader(
		func(sourcePath string) (*runtime.LibrarySchema, []string, error) {
			require.Equal(t, goSourcePath, sourcePath)
			return compositeArtifactSchema(), nil, nil
		},
	)
	visitor := newImportVisitor(ImportAnalysisOptions{}, schemas)
	body := syntax.FactoryBody{
		Imports: []syntax.ImportDecl{
			{Alias: syntax.Ident{Name: "primary"}, Ref: &lang.StringLit{Value: "example.com/std"}},
			{Alias: syntax.Ident{Name: "secondary"}, Ref: &lang.StringLit{Value: "example.com/std"}},
		},
		Resources: []syntax.NodeDecl{{
			Kind: syntax.NodeResource,
			Name: syntax.Ident{Name: "file"},
			Selector: syntax.NodeSelector{
				Alias:  syntax.Ident{Name: "primary"},
				Export: syntax.Ident{Name: "file"},
			},
			Body: &lang.ObjectLit{},
		}},
		Data: []syntax.NodeDecl{{
			Kind: syntax.NodeDataSource,
			Name: syntax.Ident{Name: "query"},
			Selector: syntax.NodeSelector{
				Alias:  syntax.Ident{Name: "secondary"},
				Export: syntax.Ident{Name: "query"},
			},
			Body: &lang.ObjectLit{},
		}},
	}
	entries := []resolve.CompositeEntry{{Kind: "resource", Name: "dual", SyntaxBody: body}}
	bodyImports := map[string]map[string][]resolve.Resolution{
		"resource": {
			"dual": {
				{
					Kind:       resolve.ResolutionGo,
					LocalAlias: "primary",
					Path:       "example.com/std",
					SourcePath: goSourcePath,
				},
				{
					Kind:       resolve.ResolutionGo,
					LocalAlias: "secondary",
					Path:       "example.com/std",
					SourcePath: goSourcePath,
				},
			},
		},
	}

	composites, err := visitor.buildCompiledComposites(entries, bodyImports, nil)
	require.NoError(t, err)
	require.Len(t, composites, 1)

	spec := composites[0].goSpecs["example.com/std"]
	require.Contains(t, spec.Constraints, "resource.file")
	require.Contains(t, spec.Constraints, "data-source.query")
	require.Contains(t, spec.Defaults, "resource.file")
	require.Contains(t, spec.Defaults, "data-source.query")
	require.Contains(t, spec.Schema.Resources, "file")
	require.Contains(t, spec.Schema.DataSources, "query")
	require.True(t, spec.Schema.ConfigurationOpen)
}
