package check

import (
	"testing"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func fuzzMockLibraries() map[string]*runtime.Library {
	return map[string]*runtime.Library{
		"demo": {
			Name: "demo",
			Schema: &runtime.LibrarySchema{
				Resources: map[string]*runtime.TypeSchema{
					"item": {
						Inputs: map[string]typecheck.Type{
							"name":   typecheck.TString(),
							"count":  typecheck.TOptional(typecheck.TInteger()),
							"tags":   typecheck.TOptional(typecheck.TMap(typecheck.TString())),
							"secret": typecheck.TOptional(typecheck.TString()),
						},
						Outputs: map[string]typecheck.Type{
							"id":  typecheck.TString(),
							"arn": typecheck.TString(),
						},
						SensitiveInputs: []string{"secret"},
						Defaults: []lang.DefaultSpec{
							{Field: "input.count", Value: "1"},
						},
						Constraints: []lang.ConstraintSpec{
							{
								Kind:    "check",
								Require: "input.count >= 0",
								Message: "count must be non-negative",
							},
						},
					},
				},
				DataSources: map[string]*runtime.TypeSchema{
					"lookup": {
						Inputs: map[string]typecheck.Type{
							"key": typecheck.TString(),
						},
						Outputs: map[string]typecheck.Type{
							"value": typecheck.TString(),
						},
					},
				},
				Actions: map[string]*runtime.TypeSchema{
					"notify": {
						Inputs: map[string]typecheck.Type{
							"message": typecheck.TString(),
						},
						Outputs: map[string]typecheck.Type{
							"ok": typecheck.TBoolean(),
						},
					},
				},
			},
		},
	}
}

func FuzzCheckPipeline(f *testing.F) {
	ubtest.SeedFuzz(f, 8<<10, "testdata/ub")
	f.Add([]byte("factory: {\n  inputs: { name: { type: string } }\n  resources: { a: demo.item { name: input.name } }\n  outputs: { id: resource.a.id }\n}\n"))

	libs := fuzzMockLibraries()

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 8<<10 {
			return
		}
		file, err := syntax.ParseSource("factory.ub", src)
		if err != nil || file.Factory == nil {
			return
		}
		if errs := syntax.ValidateFile(file); errs.Len() > 0 {
			return
		}

		c1 := NewSyntax(file.Factory.Body, libs, nil, "")
		e1 := c1.References(nil)
		lc1 := c1.LiteralConstraints()
		fe1 := c1.ForEachNesting()

		c2 := NewSyntax(file.Factory.Body, libs, nil, "")
		e2 := c2.References(nil)
		lc2 := c2.LiteralConstraints()
		fe2 := c2.ForEachNesting()

		if e1.Len() != e2.Len() || lc1.Len() != lc2.Len() || fe1.Len() != fe2.Len() {
			t.Fatalf(
				"checker nondeterministic: refs=%d/%d lit=%d/%d foreach=%d/%d",
				e1.Len(), e2.Len(), lc1.Len(), lc2.Len(), fe1.Len(), fe2.Len(),
			)
		}
	})
}
