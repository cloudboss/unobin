package goschema

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudboss/unobin/pkg/gopackage"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/runtime"
)

func FuzzGoSchemaInMemory(f *testing.F) {
	target, err := gopackage.CurrentContext()
	if err != nil {
		f.Fatalf("CurrentContext: %v", err)
	}

	_ = filepath.WalkDir("testdata", func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		if src, err := os.ReadFile(path); err == nil && len(src) <= 8<<10 {
			f.Add(src)
		}
		return nil
	})

	f.Add([]byte(`package sample

import (
	"github.com/cloudboss/unobin/pkg/constraint"
	"github.com/cloudboss/unobin/pkg/defaults"
	"github.com/cloudboss/unobin/pkg/runtime"
)

type Input struct {
	Name  string
	Count *int64
}

func (i Input) Defaults() []defaults.Default {
	return []defaults.Default{
		defaults.NullableValue(i.Count, int64(1)),
	}
}

func (i Input) Constraints() []constraint.Constraint {
	return []constraint.Constraint{
		constraint.Check(constraint.Compare(i.Name, constraint.NE, ""), "name required"),
	}
}

func Library() *runtime.Library {
	return &runtime.Library{
		Name: "sample",
		Resources: map[string]runtime.ResourceRegistration{
			"item": runtime.MakeResource[Input, *struct{ ID string }, any](runtime.ResourceDefinition[Input, *struct{ ID string }, any]{}),
		},
	}
}
`))

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 8<<10 {
			return
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "sample.go", src, parser.ParseComments)
		if err != nil {
			return
		}
		pkg := &indexedPackage{
			importPath: "example.com/fuzz",
			fset:       fset,
			files:      []*ast.File{file},
			imports:    buildImportMaps([]*ast.File{file}, target),
			target:     target,
		}
		ctx := &analysisContext{
			dir:                   "fuzz",
			root:                  pkg,
			packages:              map[string]*indexedPackage{"example.com/fuzz": pkg},
			configurationPackages: map[string]*indexedPackage{},
			importNames:           map[string]string{},
		}
		analysis, err := ctx.run(true)
		if err != nil || analysis == nil || analysis.Schema == nil {
			return
		}
		verifySchemaSpecs(t, analysis.Schema)
	})
}

func verifySchemaSpecs(t *testing.T, schema *runtime.LibrarySchema) {
	t.Helper()
	checkSpecs := func(specs []lang.ConstraintSpec, defs []lang.DefaultSpec) {
		if len(specs) > 0 {
			if _, errs := lang.ParseSpecs(specs); errs.Len() > 0 {
				t.Fatalf("goschema emitted unparseable ConstraintSpecs %+v: %v", specs, errs.Err())
			}
		}
		for _, def := range defs {
			if _, err := lang.ParseExpr("default.ub", []byte(def.Value)); err != nil {
				t.Fatalf("goschema emitted unparseable DefaultSpec %+v: %v", def, err)
			}
		}
	}
	checkSpecs(schema.ConfigurationConstraints, schema.ConfigurationDefaults)
	for _, group := range []map[string]*runtime.TypeSchema{
		schema.Resources, schema.DataSources, schema.Actions,
	} {
		for _, ts := range group {
			if ts != nil {
				checkSpecs(ts.Constraints, ts.Defaults)
			}
		}
	}
}
