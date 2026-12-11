package check

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func typeFixture(t testing.TB, name string) string {
	t.Helper()
	return ubtest.ReadValidFixture(t, "testdata/ub/types", name)
}

func invalidTypeFixture(t testing.TB, name string) string {
	t.Helper()
	return ubtest.ReadInvalidFixture(t, "testdata/ub/types", name)
}

// localFileModule mirrors the input and output fields of the real
// `local.file` resource, declared defaults included, so the tests
// don't pull the libraries package as a dependency.
func localFileLibrary() *runtime.Library {
	return &runtime.Library{
		Schema: &runtime.LibrarySchema{
			Resources: map[string]*runtime.TypeSchema{
				"file": {
					Inputs: map[string]typecheck.Type{
						"path":             typecheck.TString(),
						"content":          typecheck.TString(),
						"mode":             typecheck.TInteger(),
						"create-directory": typecheck.TBoolean(),
					},
					Outputs: map[string]typecheck.Type{
						"path":   typecheck.TString(),
						"sha256": typecheck.TString(),
						"size":   typecheck.TInteger(),
					},
					Defaults: []lang.DefaultSpec{
						{Field: "input.mode", Value: "420"},
						{Field: "input.create-directory", Optional: true},
					},
				},
			},
		},
	}
}

func libraryConfigSchemaLibrary(digest string) *runtime.Library {
	return libraryConfigSchemaLibraryWithIdentity("", digest)
}

func libraryConfigSchemaLibraryWithIdentity(identity, digest string) *runtime.Library {
	fields := []typecheck.ObjectField{{Name: "region", Type: typecheck.TString()}}
	if digest == "" {
		digest = cfg.DigestView(fields, nil, nil)
	}
	return &runtime.Library{Schema: &runtime.LibrarySchema{
		HasConfiguration:      true,
		ConfigurationFields:   fields,
		ConfigurationIdentity: identity,
		ConfigurationDigest:   digest,
		Configuration:         map[string]typecheck.Type{"region": typecheck.TString()},
	}}
}

func libraryConfigSchema(path, identity, digest string) runtime.LibraryConfigSchema {
	fields := []typecheck.ObjectField{{Name: "region", Type: typecheck.TString()}}
	if digest == "" {
		digest = cfg.DigestView(fields, nil, nil)
	}
	return runtime.LibraryConfigSchema{
		Path:     path,
		Identity: identity,
		Fields:   fields,
		Digest:   digest,
	}
}

func regularConfigResourceLibrary() *runtime.Library {
	fields := []typecheck.ObjectField{
		{Name: "region", Type: typecheck.TString()},
		{Name: "retries", Type: typecheck.TInteger(), Defaulted: true},
	}
	return &runtime.Library{Schema: &runtime.LibrarySchema{
		HasConfiguration:    true,
		ConfigurationFields: fields,
		ConfigurationDefaults: []lang.DefaultSpec{
			{Field: "input.retries", Value: "3"},
		},
		ConfigurationDigest: cfg.DigestView(fields, []lang.DefaultSpec{
			{Field: "input.retries", Value: "3"},
		}, nil),
		Configuration: map[string]typecheck.Type{
			"region":  typecheck.TString(),
			"retries": typecheck.TInteger(),
		},
		Resources: map[string]*runtime.TypeSchema{
			"bucket": {Inputs: map[string]typecheck.Type{
				"name":    typecheck.TString(),
				"retries": typecheck.TInteger(),
			}},
		},
	}}
}

func strictPresenceLibrary() *runtime.Library {
	return &runtime.Library{Schema: &runtime.LibrarySchema{
		Resources: map[string]*runtime.TypeSchema{
			"bucket": {Inputs: map[string]typecheck.Type{
				"name":        typecheck.TString(),
				"tags":        typecheck.TMap(typecheck.TString()),
				"items":       typecheck.TList(typecheck.TString()),
				"maybe-tags":  typecheck.TOptional(typecheck.TMap(typecheck.TString())),
				"maybe-items": typecheck.TOptional(typecheck.TList(typecheck.TString())),
			}},
		},
	}}
}

func strictDefaultedPresenceLibrary() *runtime.Library {
	lib := strictPresenceLibrary()
	lib.Schema.Resources["bucket"].Defaults = []lang.DefaultSpec{
		{Field: "input.tags", Value: "{}"},
		{Field: "input.items", Value: "[]"},
	}
	return lib
}

func nullableDefaultLibrary() *runtime.Library {
	return &runtime.Library{Schema: &runtime.LibrarySchema{
		Resources: map[string]*runtime.TypeSchema{
			"server": {
				Inputs: map[string]typecheck.Type{
					"name":    typecheck.TString(),
					"profile": typecheck.TOptional(typecheck.TString()),
				},
				Outputs: map[string]typecheck.Type{"id": typecheck.TString()},
				Defaults: []lang.DefaultSpec{
					{Field: "input.profile", Value: "'dev'"},
				},
			},
		},
	}}
}

func emptyConfigResourceLibrary() *runtime.Library {
	return &runtime.Library{Schema: &runtime.LibrarySchema{
		HasConfiguration:    true,
		ConfigurationFields: []typecheck.ObjectField{},
		ConfigurationDigest: cfg.DigestView(nil, nil, nil),
		ConfigurationEmpty:  true,
		Configuration:       map[string]typecheck.Type{},
		Resources: map[string]*runtime.TypeSchema{
			"bucket": {Inputs: map[string]typecheck.Type{}},
		},
	}}
}

func TestCheckTypesSchemaDependencyFixtures(t *testing.T) {
	root := "testdata/ub/schema-dependencies"
	ubtest.RequireInvalidFixtureGoldens(t, root)
	ubtest.Run(t, root, func(name string, src []byte) (string, []string) {
		file, err := syntax.ParseSource("factory.ub", src)
		require.NoError(t, err)
		require.NotNil(t, file.Factory)

		libs, schemas := schemaDependencyFixtureContext(t, name)
		errList := NewSyntaxWithLibraryConfigSchemas(
			file.Factory.Body,
			libs,
			schemas,
			nil,
			"",
		).References(nil)
		return "", errList.Messages()
	})
}

func schemaDependencyFixtureContext(
	t testing.TB,
	name string,
) (map[string]*runtime.Library, map[string]runtime.LibraryConfigSchema) {
	t.Helper()
	digest := cfg.DigestView(
		[]typecheck.ObjectField{{Name: "region", Type: typecheck.TString()}},
		nil,
		nil,
	)
	serviceIdentity := "example.com/aws.Configuration"
	configIdentity := serviceIdentity
	if name == "invalid/different-identity" {
		configIdentity = "example.com/other.Configuration"
	}
	schema := libraryConfigSchema("example.com/aws//config", configIdentity, digest)
	if name == "valid/composite-schema-without-import" {
		composite := parseSyntaxCompositeFixture(t, ubtest.ReadValidFixture(
			t,
			"testdata/ub/schema-dependency-support",
			"composite-schema-body",
		))
		body := composite.body
		return map[string]*runtime.Library{
			"bundle": {ResourceComposites: map[string]*runtime.CompositeType{
				"app": {
					Name:                 "app",
					SyntaxBody:           &body,
					LibraryConfigSchemas: map[string]runtime.LibraryConfigSchema{schema.Path: schema},
				},
			}},
		}, map[string]runtime.LibraryConfigSchema{schema.Path: schema}
	}
	libs := map[string]*runtime.Library{
		"service": libraryConfigSchemaLibraryWithIdentity(serviceIdentity, digest),
	}
	if name == "invalid/missing-schema" {
		return libs, map[string]runtime.LibraryConfigSchema{}
	}
	return libs, map[string]runtime.LibraryConfigSchema{schema.Path: schema}
}

func TestCheckTypesAcceptsStrictReferenceInputs(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "strict-reference-fields"),
		map[string]*runtime.Library{"ext": strictPresenceLibrary()})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesRejectsMissingReferenceInputs(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "missing-reference-inputs"),
		map[string]*runtime.Library{"ext": strictPresenceLibrary()})

	require.Equal(t, []string{
		`missing required input "items" on ext.bucket`,
		`missing required input "tags" on ext.bucket`,
	}, errs.Messages())
}

func TestCheckTypesRejectsNullMapInput(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "null-map-input"),
		map[string]*runtime.Library{"ext": strictPresenceLibrary()})

	require.Equal(t, []string{"type mismatch: expected map(string), got null"}, errs.Messages())
}

func TestCheckTypesRejectsNullListInput(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "null-list-input"),
		map[string]*runtime.Library{"ext": strictPresenceLibrary()})

	require.Equal(t, []string{"type mismatch: expected list(string), got null"}, errs.Messages())
}

func TestCheckTypesRejectsMissingRequiredScalarWithReferences(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "missing-reference-scalar"),
		map[string]*runtime.Library{"ext": strictPresenceLibrary()})

	require.Equal(t, []string{`missing required input "name" on ext.bucket`}, errs.Messages())
}

func TestCheckTypesAcceptsDefaultedReferenceInputs(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "defaulted-reference-inputs"),
		map[string]*runtime.Library{"ext": strictDefaultedPresenceLibrary()})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesAcceptsExplicitDefaultedReferenceInputs(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "strict-reference-fields"),
		map[string]*runtime.Library{"ext": strictDefaultedPresenceLibrary()})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesRejectsNullDefaultedMapInput(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "null-map-input"),
		map[string]*runtime.Library{"ext": strictDefaultedPresenceLibrary()})

	require.Equal(t, []string{"type mismatch: expected map(string), got null"}, errs.Messages())
}

func TestCheckTypesRejectsNullDefaultedListInput(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "null-list-input"),
		map[string]*runtime.Library{"ext": strictDefaultedPresenceLibrary()})

	require.Equal(t, []string{"type mismatch: expected list(string), got null"}, errs.Messages())
}

func TestCheckTypesRejectsNullDefaultedCompositeInput(t *testing.T) {
	composite := parseSyntaxCompositeFixture(t, typeFixture(t, "composite-defaulted-input-lib"))
	body := composite.body
	libs := map[string]*runtime.Library{
		"app": {
			ResourceComposites: map[string]*runtime.CompositeType{
				"svc": {SyntaxBody: &body},
			},
		},
	}

	errs := checkSyntaxReferences(t, typeFixture(t, "composite-null-defaulted-input"), libs)
	require.Equal(t, []string{"type mismatch: expected integer, got null"}, errs.Messages())

	okErrs := checkSyntaxReferences(t, typeFixture(t, "composite-omitted-defaulted-input"), libs)
	require.Empty(t, okErrs.Messages())
}

func TestCheckTypesTriggerAndChainedForEach(t *testing.T) {
	actionLib := map[string]*runtime.Library{
		"ext": {Schema: &runtime.LibrarySchema{
			Actions: map[string]*runtime.TypeSchema{
				"run": {Inputs: map[string]typecheck.Type{"name": typecheck.TString()}},
			},
		}},
	}
	errs := checkSyntaxReferences(t, typeFixture(t, "trigger-type-error"), actionLib)
	require.NotEmpty(t, errs.Messages())
	require.Contains(t, errs.Messages()[0], "string")

	errs = checkSyntaxReferences(t, typeFixture(t, "chained-foreach-noniterable"), nil)
	require.NotEmpty(t, errs.Messages())
	require.Contains(t, errs.Messages()[0], "@for-each")
}

func TestCheckTypesDeduplicatesReusedCompositeErrorsAndSortsAttrFields(t *testing.T) {
	composite := parseSyntaxCompositeFixture(t, typeFixture(t, "reused-composite-err-lib"))
	body := composite.body
	libs := map[string]*runtime.Library{
		"app": {
			ResourceComposites: map[string]*runtime.CompositeType{
				"bad": {SyntaxBody: &body},
			},
		},
	}
	errs := checkSyntaxReferences(t, typeFixture(t, "reused-composite-err-root"), libs)
	require.Len(t, errs.Messages(), 1)

	node := &runtime.Node{Kind: runtime.NodeResource, Alias: "ext", Type: "box"}
	rc := &referenceChecker{
		Checker: NewSyntax(syntax.FactoryBody{}, map[string]*runtime.Library{
			"ext": {Schema: &runtime.LibrarySchema{
				Resources: map[string]*runtime.TypeSchema{
					"box": {
						Inputs: map[string]typecheck.Type{
							"z": typecheck.TString(),
							"a": typecheck.TInteger(),
							"m": typecheck.TBoolean(),
						},
						Outputs: map[string]typecheck.Type{
							"y": typecheck.TString(),
							"b": typecheck.TInteger(),
						},
					},
				},
			}},
		}, nil, ""),
	}
	first := rc.nodeAttrType(node).String()
	for range 20 {
		require.Equal(t, first, rc.nodeAttrType(node).String())
	}
}

func TestCheckTypesAcceptsNullableDefaultInputs(t *testing.T) {
	for _, name := range []string{
		"nullable-default-omitted",
		"nullable-default-null",
		"nullable-default-value",
	} {
		t.Run(name, func(t *testing.T) {
			errs := checkSyntaxReferences(t, typeFixture(t, name),
				map[string]*runtime.Library{"ext": nullableDefaultLibrary()})

			require.Empty(t, errs.Messages())
		})
	}
}

func TestCheckTypesRejectsWrongNullableDefaultInputType(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "nullable-default-wrong-type"),
		map[string]*runtime.Library{"ext": nullableDefaultLibrary()})

	require.Equal(t,
		[]string{"type mismatch: expected optional(string), got integer"},
		errs.Messages())
}

func TestCheckTypesRejectsMissingNullableDefaultSibling(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "nullable-default-missing-required"),
		map[string]*runtime.Library{"ext": nullableDefaultLibrary()})

	require.Equal(t, []string{`missing required input "name" on ext.server`}, errs.Messages())
}

func TestCheckTypesRejectsNullableDefaultAsRequiredRead(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "nullable-default-read-required"),
		map[string]*runtime.Library{"ext": nullableDefaultLibrary()})

	require.Equal(t,
		[]string{"type mismatch: expected string, got optional(string); test it first, " +
			"like if x != null then x else <fallback>"},
		errs.Messages())
}

// TestCheckTypesSkipsUnknownTypedInput proves an input whose type the
// schema could not describe is not required, since its optionality is
// unknowable.
func TestCheckTypesSkipsUnknownTypedInput(t *testing.T) {
	lib := &runtime.Library{
		Schema: &runtime.LibrarySchema{
			Resources: map[string]*runtime.TypeSchema{
				"thing": {
					Inputs: map[string]typecheck.Type{
						"name":   typecheck.TString(),
						"opaque": typecheck.TUnknown(),
					},
				},
			},
		},
	}
	errs := checkSyntaxReferences(t, typeFixture(t, "skips-unknown-typed-input"),
		map[string]*runtime.Library{"ext": lib})

	require.Empty(t, errs.Messages())
}

// TestCheckTypesSkipsSchemalessLibrary proves a library without a
// schema blocks nothing, matching how the rest of the checker treats
// missing schemas.
func TestCheckTypesSkipsSchemalessLibrary(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "skips-schemaless-library"),
		map[string]*runtime.Library{"ext": {}})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesSkipsOpaqueLibraryConfig(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "opaque-library-config"),
		map[string]*runtime.Library{"ext": {}})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesSkipsUnreadableLibraryConfig(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "opaque-library-config"),
		map[string]*runtime.Library{"ext": {Schema: &runtime.LibrarySchema{
			HasConfiguration: true,
		}}})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesRequiresOneLibraryConfigSchema(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "one-library-config-schema"),
		map[string]*runtime.Library{
			"primary": libraryConfigSchemaLibrary("one"),
			"backup":  libraryConfigSchemaLibrary("two"),
		})

	require.Equal(t,
		[]string{`library-config "github.com/acme/aws": aliases disagree on config schema`},
		errs.Messages())
}

func TestCheckTypesAllowsEmptyConfigWithoutBinding(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "empty-config-without-binding"),
		map[string]*runtime.Library{"aws": emptyConfigResourceLibrary()})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesReadsRegularLibraryConfigFields(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "regular-library-config-fields"),
		map[string]*runtime.Library{"aws": regularConfigResourceLibrary()})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesAllowsDefaultedLibraryConfigBindingFields(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "defaulted-library-config-binding"),
		map[string]*runtime.Library{"aws": regularConfigResourceLibrary()})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesRejectsWrongLibraryConfigBindingType(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "wrong-library-config-binding-type"),
		map[string]*runtime.Library{"aws": regularConfigResourceLibrary()})

	require.Equal(t, []string{"type mismatch: expected string, got integer"}, errs.Messages())
}

func TestCheckTypesRejectsMissingLibraryConfigBindingField(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "missing-library-config-binding-field"),
		map[string]*runtime.Library{"aws": regularConfigResourceLibrary()})

	require.Equal(t,
		[]string{`missing required field "region" on library-config('github.com/acme/aws')`},
		errs.Messages())
}

func TestCheckTypesRejectsUnknownLibraryConfigBindingField(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "unknown-library-config-binding-field"),
		map[string]*runtime.Library{"aws": regularConfigResourceLibrary()})

	require.Equal(t,
		[]string{`unknown field "typo" on library-config('github.com/acme/aws')`},
		errs.Messages())
}

func TestCheckTypesChecksFieldsInOptionalLists(t *testing.T) {
	spec := typecheck.TObject([]typecheck.ObjectField{
		{Name: "validations", Optional: true, Type: typecheck.TList(
			typecheck.TObject([]typecheck.ObjectField{
				{Name: "expression", Type: typecheck.TString()},
			}),
		)},
	})
	libs := map[string]*runtime.Library{
		"example": {Schema: &runtime.LibrarySchema{Resources: map[string]*runtime.TypeSchema{
			"policy": {Inputs: map[string]typecheck.Type{"spec": typecheck.TOptional(spec)}},
		}}},
	}
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "unknown-optional-list-field"), libs)
	const unknown = `unknown field "reason" on object({ expression: string })`
	require.Equal(t, []string{unknown, unknown}, errs.Messages())

	errs = checkSyntaxReferences(t, typeFixture(t, "valid-optional-list-fields"), libs)
	require.Empty(t, errs.Messages())
}

func TestCheckTypesRejectsWrongNominalLibraryConfigBinding(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "wrong-nominal-library-config-binding"),
		map[string]*runtime.Library{
			"aws": regularConfigResourceLibrary(),
			"gcp": regularConfigResourceLibrary(),
		})

	require.Equal(t, []string{
		"type mismatch: expected library-config('github.com/acme/aws'), " +
			"got library-config('github.com/acme/gcp')",
	}, errs.Messages())
}

func TestCheckTypesAcceptsMergedLibraryConfigBinding(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "merged-library-config-binding"),
		map[string]*runtime.Library{"aws": regularConfigResourceLibrary()})

	require.Empty(t, errs.Messages())
}

func TestCheckTypesUsesCompositeSyntaxBody(t *testing.T) {
	composite := parseSyntaxCompositeFixture(t, invalidTypeFixture(t, "composite-syntax-body"))
	fixture := parseSyntaxFactoryFixture(t, invalidTypeFixture(t, "composite-syntax-root"))
	body := composite.body
	checker := NewSyntax(fixture.body, map[string]*runtime.Library{
		"outer": {
			ResourceComposites: map[string]*runtime.CompositeType{
				"greeting": {
					Name:       "greeting",
					SyntaxBody: &body,
				},
			},
		},
		"local": localFileLibrary(),
	}, nil, "")

	got := checker.References(nil).Messages()
	require.ElementsMatch(t, []string{
		`missing required input "path" on outer.greeting`,
		"type mismatch: expected string, got integer",
		"+: operands must both be numbers or both be strings, got string and integer",
	}, got)
}

func TestCheckTypesSkipsWhenInputsSchemaAbsent(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "skips-when-inputs-schema-absent"),
		map[string]*runtime.Library{
			"local": {Schema: &runtime.LibrarySchema{
				Resources: map[string]*runtime.TypeSchema{
					"file": {Outputs: map[string]typecheck.Type{"path": typecheck.TString()}},
				},
			}},
		})
	require.Empty(t, errs.Messages())
}

func TestNewSyntaxUsesRootInputsForTypeChecks(t *testing.T) {
	fixture := parseSyntaxFactoryFixture(t, invalidTypeFixture(t, "root-inputs"))

	errs := NewSyntax(
		fixture.body,
		map[string]*runtime.Library{"local": localFileLibrary()},
		nil,
		"",
	).References(nil)

	require.Equal(t,
		[]string{"type mismatch: expected string, got integer"},
		errs.Messages())
}

func TestNewSyntaxUsesRootLocalsForTypeChecks(t *testing.T) {
	fixture := parseSyntaxFactoryFixture(t, invalidTypeFixture(t, "root-locals"))

	errs := NewSyntax(
		fixture.body,
		map[string]*runtime.Library{"local": localFileLibrary()},
		nil,
		"",
	).References(nil)

	require.Equal(t,
		[]string{"type mismatch: expected string, got integer"},
		errs.Messages())
}

func TestNewSyntaxUsesRootConstraints(t *testing.T) {
	fixture := parseSyntaxFactoryFixture(t, invalidTypeFixture(t, "root-constraints"))

	errs := NewSyntax(fixture.body, nil, nil, "").References(nil)

	require.Equal(t,
		[]string{"a constraint may read inputs only, not local.ok"},
		errs.Messages())
}

// TestCheckTypesMergeInfersPreciseObject proves @core.merge of object
// literals reaches a typed field as the precise merged object through
// the full compile pipeline, not as an unknown that checks nothing.
func TestCheckTypesMergeInfersPreciseObject(t *testing.T) {
	errs := checkSyntaxReferences(t, invalidTypeFixture(t, "merge-precise-object"),
		map[string]*runtime.Library{"local": localFileLibrary()})
	require.Equal(t,
		[]string{"type mismatch: expected string, got object({ a: integer  b: string })"},
		errs.Messages())
}

// TestCheckTypesMergeOfMapChecksNothing proves a merge holding an
// argument whose keys the checker cannot know infers Unknown, so the
// call checks nothing instead of guessing.
func TestCheckTypesMergeOfMapChecksNothing(t *testing.T) {
	errs := checkSyntaxReferences(t, typeFixture(t, "merge-map-unknown"),
		map[string]*runtime.Library{"local": localFileLibrary()})
	require.Empty(t, errs.Messages())
}
